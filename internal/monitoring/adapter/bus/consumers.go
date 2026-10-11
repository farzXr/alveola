// Package bus — входящие события модуля monitoring (C4 L4
// 10c/05-reading-consumer.puml, 10c/06-status-consumer.puml).
package bus

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/metric"

	"alveola/internal/monitoring/app/alerts"
	"alveola/internal/monitoring/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	ingestionport "alveola/internal/telemetry/ingestion/port"
)

// ReadingsConsumer — имя потребителя telemetry.validated в шине
// (msgbus.Subscription.Consumer).
const ReadingsConsumer = "monitoring.readings"

// Consumers — подписки модуля.
type Consumers struct {
	alerts  *alerts.Service
	clock   clock.Clock
	latency metric.Float64Histogram
}

// LatencyMetric — сквозная задержка «приём показания → фиксация тревоги»
// (NFR-PERF-1; 07-slo-catalog.md, раздел 13; 00-conventions.md, раздел
// 13). Экспортёр Prometheus добавляет к имени единицу: в /metrics —
// alveola_pipeline_alert_latency_seconds.
const LatencyMetric = "alveola_pipeline_alert_latency"

// latencyBuckets — границы корзин гистограммы, с. Плотнее всего — вокруг
// внутренней цели 4 с и внешнего обещания 5 с (P95, NFR-PERF-1):
// histogram_quantile интерполирует внутри корзины, и при широкой корзине
// [2, 10) оценка P95 «4,5 с» значила бы лишь «где-то между 2 и 10».
// Верхние корзины — чтобы деградация (повторы шины с отсрочкой) была
// видна величиной, а не только «больше 10 с».
var latencyBuckets = []float64{0.1, 0.25, 0.5, 1, 1.5, 2, 2.5, 3, 3.5, 4, 4.5, 5, 6, 7.5, 10, 15, 30, 60, 120}

// New возвращает подписки. clk — часы точки фиксации, mp — метрики.
func New(a *alerts.Service, clk clock.Clock, mp metric.MeterProvider) (*Consumers, error) {
	latency, err := mp.Meter("alveola/internal/monitoring").Float64Histogram(LatencyMetric,
		metric.WithUnit("s"),
		metric.WithDescription("Сквозная задержка от приёма показания (received_at) до фиксации транзакции создания тревоги"),
		metric.WithExplicitBucketBoundaries(latencyBuckets...))
	if err != nil {
		return nil, fmt.Errorf("monitoring: метрика задержки: %w", err)
	}
	return &Consumers{alerts: a, clock: clk, latency: latency}, nil
}

// Subscriptions — подписки модуля для регистрации в шине до её запуска.
//
// Подписки на device.binding.changed нет (R0.7.1): засев правила по
// привязке удалён — правила создаёт пользователь (CreateRule). Закрытие
// тревог отвязанного устройства приходит событием Device Runtime
// (device.status.changed, DEVICE_UNBOUND — R0.7.7), площадка открытых
// тревог при переносе устройства — с площадками (R1.3).
func (c *Consumers) Subscriptions() []msgbus.Subscription {
	return []msgbus.Subscription{
		{Topic: ingestionport.TopicTelemetryValidated, Consumer: ReadingsConsumer, Handler: c.HandleReading},
	}
}

// errTenantMismatch — организация тела события не совпадает с заголовком
// конверта: событие испорчено, и оценивать его в контексте любой из двух
// организаций нельзя.
var errTenantMismatch = errors.New("организация в теле события не совпадает с заголовком tenant_id")

// HandleReading оценивает проверенное показание (telemetry.validated).
// Подписка — ТОЛЬКО на проверенный поток: тревога по данным непривязанного
// устройства исключена архитектурно, а не проверкой (FR-22; 10c/05).
func (c *Consumers) HandleReading(ctx context.Context, e msgbus.Event) error {
	v, err := msgbus.Decode[ingestionport.TelemetryValidated](e)
	if err != nil {
		return err
	}
	if v.TenantID != e.TenantID {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errTenantMismatch)
	}
	r := alerts.Reading{
		TenantID:   v.TenantID,
		DeviceID:   v.DeviceID,
		ObservedAt: v.ObservedAt.Time,
		Buffered:   v.Buffered,
		// Значения float32 — десятичным числом устройства, а не
		// расширенным двоичным (domain.FromFloat32, R0.7.2): иначе порог
		// 22.4 сравнивался бы с 22.399999618530273.
		Values: map[domain.Metric]float64{
			domain.MetricCO2PPM:       domain.FromFloat32(v.CO2PPM),
			domain.MetricTemperatureC: domain.FromFloat32(v.TemperatureC),
			domain.MetricHumidityPct:  domain.FromFloat32(v.HumidityPct),
			domain.MetricAQI:          float64(v.AQI),
		},
	}
	if v.SiteID != nil {
		r.SiteID = *v.SiteID
	}
	created, err := c.alerts.Evaluate(ctx, r)
	if err != nil {
		return err
	}
	// Точка фиксации — после успешного Evaluate: транзакция с тревогой и
	// событием AlertTriggered зафиксирована. Отсчёт — observed_at, равный
	// received_at исходного сообщения (TelemetryValidated): сквозная
	// гистограмма, а не сумма стадий — перцентиль суммы не равен сумме
	// перцентилей (03-srs.md, NFR-PERF-1). Повторная доставка того же
	// показания тревоги не создаёт и наблюдения не даёт.
	if len(created) > 0 {
		d := c.clock.Now().Sub(v.ObservedAt.Time).Seconds()
		for range created {
			c.latency.Record(ctx, d)
		}
	}
	return nil
}
