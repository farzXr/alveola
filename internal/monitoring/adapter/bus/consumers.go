// Package bus — входящие события модуля monitoring (C4 L4
// 10c/05-reading-consumer.puml, 10c/06-status-consumer.puml).
package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/metric"

	deviceport "alveola/internal/device/identity/port"
	runtimeport "alveola/internal/device/runtime/port"
	"alveola/internal/monitoring/app/alerts"
	"alveola/internal/monitoring/domain"
	domainalerts "alveola/internal/monitoring/domain/alerts"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	ingestionport "alveola/internal/telemetry/ingestion/port"
)

// Имена потребителей в шине (msgbus.Subscription.Consumer).
const (
	// ReadingsConsumer — проверенные показания (telemetry.validated).
	ReadingsConsumer = "monitoring.readings"
	// StatusesConsumer — смена состояния связи (device.status.changed,
	// R0.7.7).
	StatusesConsumer = "monitoring.statuses"
	// BindingsConsumer — смена привязки и площадки устройства
	// (device.binding.changed, R1.3.7).
	BindingsConsumer = "monitoring.bindings"
)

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
// device.binding.changed (R1.3.7, сверка R0.10.6, G2-32) ведёт площадку
// устройства: проекцию для effectiveSiteId правил и площадку открытых
// тревог. Засева правил по привязке нет (R0.7.1): правила создаёт
// пользователь; закрытие тревог отвязанного устройства приходит событием
// Device Runtime (device.status.changed, DEVICE_UNBOUND — R0.7.7).
func (c *Consumers) Subscriptions() []msgbus.Subscription {
	return []msgbus.Subscription{
		{Topic: ingestionport.TopicTelemetryValidated, Consumer: ReadingsConsumer, Handler: c.HandleReading},
		{Topic: runtimeport.TopicDeviceStatusChanged, Consumer: StatusesConsumer, Handler: c.HandleStatus},
		{Topic: deviceport.TopicDeviceBindingChanged, Consumer: BindingsConsumer, Handler: c.HandleBinding},
	}
}

// errBindingTenant — организация конверта не совпадает ни с прежней, ни
// с текущей организацией тела события.
var errBindingTenant = errors.New("организация конверта не совпадает с организациями тела события")

// HandleBinding — смена привязки и площадки устройства
// (device.binding.changed; FR-57, R1.3.7):
//
//   - BOUND, SITE_ASSIGNED, SITE_CHANGED, SITE_DETACHED — площадка
//     устройства в текущей организации (current_site_id; нет —
//     нераспределено): проекция и площадка открытых тревог;
//   - UNBOUND — проекция в прежней организации удаляется;
//   - FORCE_REBOUND — удаление в прежней и запись в текущей;
//   - прочее (UNKNOWN, вид более новой схемы) — без изменений.
//
// Порядок — по changed_at события: старое не откатывает новое.
func (c *Consumers) HandleBinding(ctx context.Context, e msgbus.Event) error {
	v, err := msgbus.Decode[deviceport.DeviceBindingChanged](e)
	if err != nil {
		return err
	}
	if !matches(v.CurrentTenantID, e.TenantID) && !matches(v.PreviousTenantID, e.TenantID) {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errBindingTenant)
	}
	at := v.ChangedAt.Time
	if at.IsZero() {
		at = c.clock.Now()
	}
	site := uuid.Nil
	if v.CurrentSiteID != nil {
		site = *v.CurrentSiteID
	}
	switch v.ChangeKind {
	case deviceport.BindingBound, deviceport.BindingSiteAssigned, deviceport.BindingSiteChanged,
		deviceport.BindingSiteDetached:
		if v.CurrentTenantID == nil {
			return msgbus.Defect(msgbus.FailureSchemaInvalid, errBindingTenant)
		}
		_, err = c.alerts.OnDeviceSiteChanged(ctx, *v.CurrentTenantID, v.DeviceID, site, at)
	case deviceport.BindingUnbound, deviceport.BindingForceRebound:
		if v.PreviousTenantID != nil {
			if err := c.alerts.OnDeviceUnplaced(ctx, *v.PreviousTenantID, v.DeviceID); err != nil {
				return err
			}
		}
		if v.ChangeKind == deviceport.BindingForceRebound && v.CurrentTenantID != nil {
			_, err = c.alerts.OnDeviceSiteChanged(ctx, *v.CurrentTenantID, v.DeviceID, site, at)
		}
	case deviceport.BindingUnknown:
	}
	return err
}

// matches — организация тела id совпадает с организацией конверта.
func matches(id *uuid.UUID, tenant uuid.UUID) bool { return id != nil && *id == tenant }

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

// HandleStatus отрабатывает смену состояния связи устройства
// (device.status.changed; C4 L4 10c/06-status-consumer.puml, reasonPolicy)
// в объёме событий, которые Device Runtime публикует на R0 (R0.5.5):
//
//   - OFFLINE, HEARTBEAT_TIMEOUT — тревога о потере связи (FR-23, US-505);
//   - OFFLINE, NOT_RETURNED_AFTER_MAINTENANCE — та же тревога с этой
//     причиной: устройство отключилось штатно (обновление прошивки) и не
//     вернулось к сроку (R1.2.5); OFFLINE, CLEAN_DISCONNECT — без тревоги,
//     открытая не закрывается (10c/06, reasonPolicy);
//   - ONLINE, RECONNECT — закрытие тревоги о потере связи (DEVICE_ONLINE);
//   - OFFLINE, DEVICE_UNBOUND — закрытие всех открытых тревог устройства
//     (DEVICE_UNBOUND) и сброс состояния оценки его правил;
//   - OFFLINE, CERTIFICATE_REVOKED — сертификат отозван без отвязки
//     (R1.6.2; FR-22e, US-507): то же, основание DEVICE_UNBOUND (10c/06,
//     reasonPolicy) — устройство с отозванным сертификатом не вернётся в
//     сеть, и ни тревога о потере связи, ни тревога по правилу иначе не
//     закрылись бы никогда;
//   - прочее (UNKNOWN, неизвестная причина от более новой схемы) — не
//     создаёт и не закрывает.
//
// TENANT_SUSPENDED (06, раздел 3.4) Device Runtime на R1 не публикует.
// Повтор события идемпотентен: вторая тревога о потере связи не создаётся
// (ключ подавления), закрывать уже закрытое нечего.
func (c *Consumers) HandleStatus(ctx context.Context, e msgbus.Event) error {
	v, err := msgbus.Decode[runtimeport.DeviceStatusChanged](e)
	if err != nil {
		return err
	}
	if v.TenantID != e.TenantID {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errTenantMismatch)
	}
	switch {
	case v.Status == runtimeport.StateOffline && (v.Reason == runtimeport.ReasonHeartbeatTimeout ||
		v.Reason == runtimeport.ReasonNotReturnedAfterMaintenance):
		site := uuid.Nil
		if v.SiteID != nil {
			site = *v.SiteID
		}
		at := v.ChangedAt.Time
		if at.IsZero() {
			at = c.clock.Now()
		}
		_, _, err = c.alerts.OnDeviceOfflineReason(ctx, v.TenantID, v.DeviceID, site, at, domainalerts.OfflineReason(v.Reason))
	case v.Status == runtimeport.StateOnline && v.Reason == runtimeport.ReasonReconnect:
		_, err = c.alerts.OnDeviceOnline(ctx, v.TenantID, v.DeviceID)
	case v.Reason == runtimeport.ReasonDeviceUnbound || v.Reason == runtimeport.ReasonCertificateRevoked:
		_, err = c.alerts.OnDeviceUnbound(ctx, v.TenantID, v.DeviceID)
	}
	return err
}
