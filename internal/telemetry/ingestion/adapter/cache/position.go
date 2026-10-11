package cache

import (
	"context"
	"errors"
	"log/slog"

	"github.com/redis/go-redis/v9"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/telemetry/ingestion/app/pipeline"
)

// positionKey — позиция конвейера приёма во внутренней шине: число
// сообщений, принятых мостом MQTT → шина и переданных дальше (R0.6.4).
const positionKey = "ingestion:position"

// PositionMetric — позиция в шине для сверки с брокером
// (alveola_ingestion_bus_position_total; deploy/monitoring/prometheus/
// ingestion.rules.yaml, оповещение AL-INGEST-LOSS).
const PositionMetric = "alveola_ingestion_bus_position"

// Position — позиция конвейера во внутренней шине (реализует
// pipeline.Position): аналог смещения telemetry.raw.v1 на R0–R1, где
// топика ещё нет (NFR-REL-1, US-403).
//
// Почему счётчик в Redis, а не в памяти процесса. Сверка с брокером
// сравнивает приросты за 5 минут с порогом 0,01 %. Счётчик процесса
// теряет приращения между последним опросом Prometheus и остановкой:
// каждый выкат (перезапуск реплик) выглядел бы потерей показаний, а
// подавить оповещение на время выката значит не увидеть потерю именно
// тогда, когда она вероятнее всего. Счётчик в Redis общий для реплик и
// переживает перезапуск; его утрата вместе с данными Redis даёт одно
// ложное срабатывание — одновременно с оповещением о самом Redis.
//
// Каждый экземпляр отдаёт одно и то же значение (позиция кластера):
// правило берёт max по экземплярам, а не сумму.
type Position struct {
	rdb    redis.UniversalClient
	logger *slog.Logger
}

var _ pipeline.Position = (*Position)(nil)

// NewPosition возвращает позицию и регистрирует её метрику: значение
// читается из Redis при каждом опросе.
func NewPosition(rdb redis.UniversalClient, mp metric.MeterProvider, logger *slog.Logger) (*Position, error) {
	if mp == nil {
		mp = otelapi.GetMeterProvider()
	}
	if logger == nil {
		logger = slog.Default()
	}
	p := &Position{rdb: rdb, logger: logger}
	meter := mp.Meter("alveola/internal/telemetry/ingestion")
	counter, err := meter.Int64ObservableCounter(PositionMetric,
		metric.WithDescription("Позиция конвейера приёма во внутренней шине: сообщения, переданные мостом MQTT → шина"))
	if err != nil {
		return nil, err
	}
	_, err = meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		v, err := p.Value(ctx)
		if err != nil {
			// Нет значения — нет точки: пропуск опроса Prometheus
			// переносит без ложного сброса счётчика.
			p.logger.WarnContext(ctx, "приём телеметрии: позиция в шине недоступна", "err", err)
			return nil
		}
		o.ObserveInt64(counter, v)
		return nil
	}, counter)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// Advance продвигает позицию на одно сообщение. Отказ Redis — запись в
// журнал: приём не останавливается, а недосчитанная позиция даёт
// оповещение о потере вместе с оповещением о Redis — консервативно.
func (p *Position) Advance(ctx context.Context) {
	if err := p.rdb.Incr(ctx, positionKey).Err(); err != nil {
		p.logger.WarnContext(ctx, "приём телеметрии: позиция в шине не продвинута", "err", err)
	}
}

// Value — текущая позиция; ключа нет — ноль.
func (p *Position) Value(ctx context.Context) (int64, error) {
	v, err := p.rdb.Get(ctx, positionKey).Int64()
	if errors.Is(err, redis.Nil) {
		return 0, nil
	}
	return v, err
}
