// Package chsink — приёмник аналитического хранилища (C4 L4
// 10b/09-clickhouse-writer.puml): ОТДЕЛЬНЫЙ потребитель
// telemetry.validated со своим учётом доставки, а не шаг конвейера
// приёма (06-data-contracts.md, раздел 2.2 и раздел 4.4, «Восстановление и
// пересчёт»).
//
// Доставка подтверждается шине только после подтверждённой вставки:
// отказ ClickHouse — повтор события шиной (а по исчерпании попыток —
// очередь неразобранных с replayable = true), а не молчаливая потеря.
//
// На R0–R1 шина доставляет события по одному (msgbus/inproc), и вставка —
// построчная; при нагрузке тестового контура это единицы вставок в
// секунду. Пакетная вставка со сбросом по времени и объёму (10b/09,
// FlushPolicy) появится вместе с Kafka на R2, где потребитель читает
// пакеты партиции.
package chsink

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/telemetry/ingestion/port"
)

// Consumer — имя потребителя в шине (msgbus.Subscription.Consumer):
// своя группа, свой порядок, своя очередь неразобранных.
const Consumer = "ingestion.clickhouse-sink"

// StoreLatencyMetric — сквозная задержка записи показания
// (alveola_ingestion_store_latency_seconds): от приёма брокером
// (observed_at = received_at) до подтверждённой вставки в ClickHouse. Это
// измерение US-401 «записано … в течение целевой задержки»: обработка
// конвейером — P95 ≤ 1 с (07-slo-catalog.md, раздел 10), запись — P95 ≤
// 2 с (раздел 11), сквозная цель — 3 с.
const StoreLatencyMetric = "alveola_ingestion_store_latency"

// storeBuckets — границы корзин, с: плотнее всего вокруг цели 3 с.
var storeBuckets = []float64{0.1, 0.25, 0.5, 1, 1.5, 2, 2.5, 3, 4, 5, 7.5, 10, 30, 60}

// Sink записывает проверенные показания в таблицу readings.
type Sink struct {
	conn    driver.Conn
	clock   clock.Clock
	latency metric.Float64Histogram
}

// New возвращает приёмник поверх соединения с базой телеметрии. clk —
// часы точки фиксации задержки, mp — метрики (nil — глобальные).
func New(conn driver.Conn, clk clock.Clock, mp metric.MeterProvider) (*Sink, error) {
	if clk == nil {
		clk = clock.System{}
	}
	if mp == nil {
		mp = otelapi.GetMeterProvider()
	}
	latency, err := mp.Meter("alveola/internal/telemetry/ingestion").Float64Histogram(StoreLatencyMetric,
		metric.WithUnit("s"),
		metric.WithDescription("Задержка от приёма показания брокером до подтверждённой записи в ClickHouse"),
		metric.WithExplicitBucketBoundaries(storeBuckets...))
	if err != nil {
		return nil, err
	}
	return &Sink{conn: conn, clock: clk, latency: latency}, nil
}

// Subscription — подписка приёмника на telemetry.validated.
func (s *Sink) Subscription() msgbus.Subscription {
	return msgbus.Subscription{Topic: port.TopicTelemetryValidated, Consumer: Consumer, Handler: s.Handle}
}

// insertReading — вставка одной строки в распределённую таблицу (R2.1.3):
// строка уходит в шард своей организации (ключ шардирования — tenant_id),
// и повтор того же события попадает в тот же шард — дедупликация и
// схлопывание ReplacingMergeTree действуют в пределах шарда. Колонки — в
// порядке таблицы (migrations/clickhouse/0030401_telemetry_readings.sql).
const insertReading = `INSERT INTO readings_dist (tenant_id, device_id, site_id, room, observed_at, measured_at,
	co2_ppm, temperature_c, humidity_pct, aqi, aqi_dominant_metric, aqi_formula_version, retention_days, buffered)`

// Handle записывает показание события e.
//
// Идемпотентность (10b/09, idempotencyRule): повтор доставки того же
// события отсекается ДО вставки токеном дедупликации, равным event_id
// (06-data-contracts.md, раздел 3.0); повтор того же показания с другим
// event_id (повторная обработка входного сообщения) схлопывается движком
// ReplacingMergeTree по ключу сортировки при слиянии.
func (s *Sink) Handle(ctx context.Context, e msgbus.Event) error {
	v, err := msgbus.Decode[port.TelemetryValidated](e)
	if err != nil {
		return err
	}
	var measured any
	if v.MeasuredAt != nil {
		measured = v.MeasuredAt.Time
	}
	var buffered uint8
	if v.Buffered {
		buffered = 1
	}
	aqi, errAQI := toUint16("aqi", v.AQI)
	version, errVersion := toUint8("aqi_formula_version", v.AQIFormulaVersion)
	retention, errRetention := toUint16("retention_days", v.RetentionDays)
	if err := errors.Join(errAQI, errVersion, errRetention); err != nil {
		// Значение не укладывается в тип колонки — дефект события, повтор
		// не поможет. Проверка — до PrepareBatch: подготовленный пакет
		// держит соединение пула до Send или Abort.
		return msgbus.Defect(msgbus.FailureSchemaInvalid, err)
	}

	// distributed_foreground_insert — вставка возвращается после записи в
	// шард, а не после постановки в очередь распределённой таблицы на
	// узле, принявшем запрос: доставка подтверждается шине только после
	// записи. deduplicate_blocks_in_dependent_materialized_views — повтор,
	// отсечённый токеном в readings, отсекается и в агрегатах: без неё
	// представления складывали повторную вставку с состоянием, и samples
	// часа удваивался (06-data-contracts.md, раздел 4.4). Действует на
	// реплицируемых таблицах агрегатов (с R2.1.3).
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"insert_deduplication_token":                         e.ID.String(),
		"distributed_foreground_insert":                      1,
		"deduplicate_blocks_in_dependent_materialized_views": 1,
	}))
	batch, err := s.conn.PrepareBatch(ctx, insertReading)
	if err != nil {
		return unavailable(err)
	}
	if err := batch.Append(v.TenantID, v.DeviceID, v.SiteID, v.Room, v.ObservedAt.Time, measured,
		v.CO2PPM, v.TemperatureC, v.HumidityPct, aqi, v.AQIDominantMetric,
		version, retention, buffered); err != nil {
		// Пакет не отправлен: Abort возвращает соединение в пул, иначе оно
		// занято навсегда, и после исчерпания пула запись встаёт.
		return errors.Join(msgbus.Defect(msgbus.FailureSchemaInvalid, fmt.Errorf("строка readings: %w", err)),
			batch.Abort())
	}
	if err := batch.Send(); err != nil {
		return unavailable(err)
	}
	// Показание из буфера устройства (buffered) пришло с задержкой по
	// построению — его задержка характеризует потерю связи, а не
	// конвейер, и в измерение не входит. Запись после повтора (ClickHouse
	// был недоступен) входит: это и есть задержка, которую видит клиент.
	if !v.Buffered {
		s.latency.Record(ctx, s.clock.Now().Sub(v.ObservedAt.Time).Seconds())
	}
	return nil
}

// toUint16 и toUint8 — значение события в беззнаковый тип колонки.
// Выход за диапазон — дефект события (индекс ограничен 0..500, срок
// хранения — сутками тарифа), и запись не должна молча усекать его.
func toUint16(field string, v int32) (uint16, error) {
	if v < 0 || v > math.MaxUint16 {
		return 0, fmt.Errorf("%s вне диапазона UInt16", field)
	}
	return uint16(v), nil
}

func toUint8(field string, v int32) (uint8, error) {
	if v < 0 || v > math.MaxUint8 {
		return 0, fmt.Errorf("%s вне диапазона UInt8", field)
	}
	return uint8(v), nil
}

// unavailable — отказ записи: временный (повтор с отсрочкой), класс
// DOWNSTREAM_UNAVAILABLE при исчерпании попыток.
func unavailable(err error) error {
	return apperr.Wrap(apperr.Unavailable, fmt.Errorf("ClickHouse: запись показания: %w", err))
}
