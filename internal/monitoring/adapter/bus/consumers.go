// Package bus — входящие события модуля monitoring (C4 L4
// 10c/05-reading-consumer.puml, 10c/06-status-consumer.puml).
package bus

import (
	"context"
	"errors"
	"fmt"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/monitoring/app/alerts"
	"alveola/internal/monitoring/app/rules"
	"alveola/internal/monitoring/domain"
	"alveola/internal/platform/msgbus"
	ingestionport "alveola/internal/telemetry/ingestion/port"
)

// Имена потребителей в шине (msgbus.Subscription.Consumer).
const (
	ReadingsConsumer = "monitoring.readings"
	BindingsConsumer = "monitoring.bindings"
)

// Consumers — подписки модуля.
type Consumers struct {
	alerts *alerts.Service
	rules  *rules.Service
}

// New возвращает подписки.
func New(a *alerts.Service, r *rules.Service) *Consumers {
	return &Consumers{alerts: a, rules: r}
}

// Subscriptions — подписки модуля для регистрации в шине до её запуска.
func (c *Consumers) Subscriptions() []msgbus.Subscription {
	return []msgbus.Subscription{
		{Topic: ingestionport.TopicTelemetryValidated, Consumer: ReadingsConsumer, Handler: c.HandleReading},
		{Topic: deviceport.TopicDeviceBindingChanged, Consumer: BindingsConsumer, Handler: c.HandleBinding},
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
		Values: map[domain.Metric]float64{
			domain.MetricCO2PPM:       float64(v.CO2PPM),
			domain.MetricTemperatureC: float64(v.TemperatureC),
			domain.MetricHumidityPct:  float64(v.HumidityPct),
			domain.MetricAQI:          float64(v.AQI),
		},
	}
	if v.SiteID != nil {
		r.SiteID = *v.SiteID
	}
	if _, err := c.alerts.Evaluate(ctx, r); err != nil {
		return err
	}
	return nil
}

// HandleBinding отрабатывает смену привязки устройства
// (device.binding.changed). На R0.3 — засев жёстко заданного правила
// привязанному устройству (app/rules); закрытие тревог отвязанного
// устройства и смена площадки открытых тревог — R0.7.
func (c *Consumers) HandleBinding(ctx context.Context, e msgbus.Event) error {
	v, err := msgbus.Decode[deviceport.DeviceBindingChanged](e)
	if err != nil {
		return err
	}
	switch v.ChangeKind {
	case deviceport.BindingBound, deviceport.BindingForceRebound:
	case deviceport.BindingUnbound, deviceport.BindingSiteAssigned, deviceport.BindingSiteDetached,
		deviceport.BindingSiteChanged, deviceport.BindingUnknown:
		// Закрытие тревог отвязанного устройства и смена площадки —
		// R0.7; неизвестный вид от более новой схемы не обрабатывается.
		return nil
	default:
		return nil
	}
	if v.CurrentTenantID == nil {
		return msgbus.Defect(msgbus.FailureSchemaInvalid,
			fmt.Errorf("событие %s без current_tenant_id", v.ChangeKind))
	}
	if *v.CurrentTenantID != e.TenantID {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errTenantMismatch)
	}
	_, err = c.rules.EnsureSkeletonRule(ctx, *v.CurrentTenantID, v.DeviceID)
	return err
}
