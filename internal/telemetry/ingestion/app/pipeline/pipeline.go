// Package pipeline — конвейер приёма одного сообщения телеметрии (C4 L4
// 10b, README «Конвейер»): разбор → проверка принадлежности → индекс →
// сборка → публикация telemetry.validated; отказ на любом шаге —
// классификация и очередь неразобранных либо повтор.
//
// Запись показания в ClickHouse — НЕ шаг конвейера: её выполняет
// отдельный потребитель telemetry.validated (adapter/chsink) со своим
// учётом доставки (06-data-contracts.md, раздел 2.2; 10b/09).
package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
	"alveola/internal/telemetry/ingestion/app/enrich"
	"alveola/internal/telemetry/ingestion/app/validate"
	"alveola/internal/telemetry/ingestion/domain"
	"alveola/internal/telemetry/ingestion/domain/aqi"
	"alveola/internal/telemetry/ingestion/port"
)

// Имена в очереди неразобранных (06-data-contracts.md, раздел 3.8).
const (
	// SourceTopic — логический входной топик конвейера. На R0–R1 его
	// роль выполняет подписка MQTT (13a, раздел 13: Kafka Connect заменён
	// подписчиком внутри процесса), но очередь неразобранных называется по
	// входному топику целевой топологии: переигрывание на R2 выполняется
	// обратно в него.
	SourceTopic = "telemetry.raw.v1"
	// Consumer — потребитель входного потока (consumer_group).
	Consumer = "telemetry.ingestion"
)

// RawMessage — сообщение входного потока (10b/01-raw-consumer.puml):
// ключ — device_id, тело — как его прислало устройство.
type RawMessage struct {
	// Key — идентификатор устройства в текстовом виде.
	Key []byte
	// Value — тело сообщения.
	Value []byte
	// Headers — сведения транспорта (топик MQTT и т. п.); попадают в
	// очередь неразобранных как заголовки исходного сообщения.
	Headers map[string]string
	// ReceivedAt — время приёма — опорное время показания.
	ReceivedAt time.Time
}

// Decoder — разбор тела сообщения в показание (10b/02; на R0 — JSON,
// adapter/mqtt). Ошибка разбора обязана оборачивать
// domain.ErrSchemaInvalid.
type Decoder interface {
	Decode(m RawMessage) (domain.Reading, error)
}

// UnknownDevices — подавление повторов DEVICE_UNKNOWN в очереди
// неразобранных: «DLQ, но с подавлением повторов по device_id (одно
// сообщение в час)» (06-data-contracts.md, раздел 3.8). Неизвестное
// устройство — признак ошибки провижининга или постороннего клиента:
// сведения нужны, но не 120 раз в час на устройство. Реализация —
// adapter/cache (Redis, общий для реплик).
type UnknownDevices interface {
	// First сообщает, первое ли это сообщение устройства в окне
	// подавления (и открывает окно). Отказ хранилища — true: лишняя
	// запись в очереди безвредна, пропущенная — потеря сведений.
	First(ctx context.Context, deviceID uuid.UUID) bool
}

// Position — позиция конвейера во внутренней шине (NFR-REL-1, R0.6.4):
// продвигается на каждое сообщение, переданное дальше, — аналог
// смещения telemetry.raw.v1, с которым правило Prometheus сверяет число
// показаний, принятых брокером (AL-INGEST-LOSS). Реализация —
// adapter/cache (Redis, общая для реплик).
type Position interface {
	Advance(ctx context.Context)
}

// Pipeline — обработка одного сообщения.
type Pipeline struct {
	decoder   Decoder
	validator *validate.Validator
	pool      *pg.Pool
	events    msgbus.Publisher
	dlq       msgbus.DeadLetterSink
	unknown   UnknownDevices
	position  Position
	metrics   metrics
}

// New собирает конвейер. events — публикатор исходящей таблицы
// ingestion.outbox, dlq — очередь неразобранных (platform.failed_messages),
// unknown — подавление повторов DEVICE_UNKNOWN (nil — без подавления).
func New(decoder Decoder, validator *validate.Validator, pool *pg.Pool, events msgbus.Publisher,
	dlq msgbus.DeadLetterSink, unknown UnknownDevices, mp metric.MeterProvider) (*Pipeline, error) {
	// Противоречивая таблица точек перелома — отказ запуска (06, раздел
	// 5.3): молча считать индекс по ней хуже, чем не считать вовсе.
	if err := aqi.Check(); err != nil {
		return nil, err
	}
	if mp == nil {
		mp = otelapi.GetMeterProvider()
	}
	m, err := newMetrics(mp)
	if err != nil {
		return nil, err
	}
	return &Pipeline{decoder: decoder, validator: validator, pool: pool, events: events, dlq: dlq,
		unknown: unknown, metrics: m}, nil
}

// WithPosition подключает позицию в шине (R0.6.4) и возвращает конвейер.
func (p *Pipeline) WithPosition(pos Position) *Pipeline {
	p.position = pos
	return p
}

// Результаты обработки — значения метки result метрики сообщений.
const (
	resultValidated    = "validated"
	resultRejected     = "rejected"
	resultDeadLettered = "dead_lettered"
	// resultSuppressed — повтор DEVICE_UNKNOWN внутри окна подавления:
	// сообщение учтено метрикой, но в очередь не записано.
	resultSuppressed = "suppressed"
)

// Process обрабатывает сообщение m.
//
// nil — сообщение обработано, и его можно подтверждать источнику: оно
// опубликовано в telemetry.validated, отброшено как штатный отказ либо
// перемещено в очередь неразобранных (10b/01, OffsetPolicy: отправка в
// очередь — успешное завершение обработки). Ошибка — временный отказ
// (реестр устройств, база, очередь неразобранных недоступны): сообщение
// не подтверждается и обрабатывается повторно.
//
// Позиция в шине продвигается после того, как исход зафиксирован, и до
// подтверждения брокеру: сообщение, подтверждённое брокеру, всегда учтено.
func (p *Pipeline) Process(ctx context.Context, m RawMessage) error {
	start := time.Now()
	result, class, err := p.process(ctx, m)
	if err != nil {
		return err
	}
	if p.position != nil {
		p.position.Advance(ctx)
	}
	p.metrics.observe(ctx, result, class, time.Since(start))
	return nil
}

// Prefetch разрешает устройства выборки источника одним пакетным вызовом
// реестра до обработки сообщений по одному (validate.Validator.Prefetch).
// Сообщения, которые не разбираются, пропускаются: их исход определит
// Process.
func (p *Pipeline) Prefetch(ctx context.Context, batch []RawMessage) {
	ids := make([]uuid.UUID, 0, len(batch))
	for _, m := range batch {
		if r, err := p.decoder.Decode(m); err == nil {
			ids = append(ids, r.DeviceID)
		}
	}
	p.validator.Prefetch(ctx, ids)
}

func (p *Pipeline) process(ctx context.Context, m RawMessage) (string, msgbus.FailureClass, error) {
	reading, err := p.decoder.Decode(m)
	if err != nil {
		if !errors.Is(err, domain.ErrSchemaInvalid) {
			return "", "", err
		}
		return p.deadLetter(ctx, m, uuid.Nil, msgbus.FailureSchemaInvalid, err)
	}

	res, err := p.validator.Validate(ctx, reading.DeviceID)
	if err != nil {
		return "", "", err
	}
	if !res.Valid {
		// Неизвестное устройство — признак ошибки провижининга или
		// постороннего клиента: в очередь неразобранных, но не чаще
		// одного сообщения в час на устройство (06, раздел 3.8).
		// Непривязанное устройство и приостановленная организация —
		// штатные состояния, а не дефект: их отсекает брокер по ответу
		// adapter/brokerauthz (R0.6.1). Сюда они доходят только в окне
		// между сменой привязки и решением брокера либо при недоступности
		// приложения для брокера — и отбрасываются с учётом в метрике.
		if res.Failure == msgbus.FailureDeviceUnknown {
			if p.unknown != nil && !p.unknown.First(ctx, reading.DeviceID) {
				return resultSuppressed, res.Failure, nil
			}
			return p.deadLetter(ctx, m, uuid.Nil, res.Failure,
				fmt.Errorf("устройство %s не найдено в реестре", reading.DeviceID))
		}
		return resultRejected, res.Failure, nil
	}

	// Версия методики — по observed_at (время приёма), а не по времени
	// расчёта: переигранное показание получает тот же индекс (06, раздел
	// 5.2).
	idx := aqi.Calculate(reading.ReceivedAt, float64(reading.CO2PPM), float64(reading.TemperatureC),
		float64(reading.HumidityPct))
	payload, err := json.Marshal(enrich.Enrich(reading, res, idx))
	if err != nil {
		return "", "", fmt.Errorf("ingestion: тело telemetry.validated: %w", err)
	}
	// Публикация — запись в ingestion.outbox в транзакции с контекстом
	// организации (политика WITH CHECK исходящей таблицы): событие уходит
	// подписчикам после фиксации, повтор после сбоя — новым event_id с
	// тем же observed_at (схлопывается приёмником ClickHouse по ключу
	// сортировки, 10b/08).
	err = p.pool.InTenantTx(ctx, res.TenantID, func(tx pgx.Tx) error {
		return p.events.Publish(ctx, tx, msgbus.Event{
			Topic:      port.TopicTelemetryValidated,
			Type:       port.EventTypeTelemetryValidated,
			TenantID:   res.TenantID,
			Key:        msgbus.PartitionKey(res.TenantID, reading.DeviceID),
			Payload:    payload,
			OccurredAt: reading.ReceivedAt,
		})
	})
	if err != nil {
		return "", "", fmt.Errorf("ingestion: публикация telemetry.validated: %w", err)
	}
	return resultValidated, "", nil
}

// deadLetter помещает сообщение в очередь неразобранных. Ошибка записи
// — временный отказ: сообщение не подтверждается и не теряется (10b/11,
// ErrDLQUnavailable).
func (p *Pipeline) deadLetter(ctx context.Context, m RawMessage, tenantID uuid.UUID, class msgbus.FailureClass, cause error) (string, msgbus.FailureClass, error) {
	headers := make(map[string]string, len(m.Headers)+1)
	for k, v := range m.Headers {
		headers[k] = v
	}
	headers["received_at"] = m.ReceivedAt.UTC().Format(time.RFC3339Nano)
	err := p.dlq.Put(ctx, msgbus.DeadLetter{
		TenantID:        tenantID,
		OriginalTopic:   SourceTopic,
		OriginalKey:     m.Key,
		OriginalPayload: m.Value,
		OriginalHeaders: headers,
		FailureClass:    class,
		// Текст ошибки разбора не содержит значений показаний: разбор
		// сообщает поле и причину, а не значение.
		FailureMessage: cause.Error(),
		Replayable:     class.Replayable(),
		ConsumerGroup:  Consumer,
		FailedAt:       m.ReceivedAt,
	})
	if err != nil {
		return "", "", fmt.Errorf("ingestion: очередь неразобранных: %w", err)
	}
	return resultDeadLettered, class, nil
}

// metrics — метрики конвейера (00-conventions.md, раздел 13; 07-slo-catalog.md:
// ingestion_process_seconds — задержка от входного сообщения до публикации
// telemetry.validated, P95 ≤ 1 с).
type metrics struct {
	messages metric.Int64Counter
	duration metric.Float64Histogram
}

func newMetrics(mp metric.MeterProvider) (metrics, error) {
	meter := mp.Meter("alveola/internal/telemetry/ingestion")
	messages, err := meter.Int64Counter("alveola_ingestion_messages",
		metric.WithDescription("Сообщения телеметрии по исходу обработки: validated, rejected, dead_lettered, suppressed"))
	if err != nil {
		return metrics{}, err
	}
	duration, err := meter.Float64Histogram("alveola_ingestion_process",
		metric.WithUnit("s"),
		metric.WithDescription("Обработка сообщения телеметрии: от приёма до публикации telemetry.validated"),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5))
	if err != nil {
		return metrics{}, err
	}
	return metrics{messages: messages, duration: duration}, nil
}

// observe учитывает обработанное сообщение. Метки — из закрытых перечней
// (исход и класс отказа); идентификаторов устройств и организаций в
// метках нет (00-conventions.md, раздел 13).
func (m metrics) observe(ctx context.Context, result string, class msgbus.FailureClass, d time.Duration) {
	m.messages.Add(ctx, 1, metric.WithAttributes(
		attribute.String("result", result),
		attribute.String("failure_class", string(class)),
	))
	m.duration.Record(ctx, d.Seconds(), metric.WithAttributes(attribute.String("result", result)))
}
