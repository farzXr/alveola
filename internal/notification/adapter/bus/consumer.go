// Package bus — входящие события модуля notification (C4 L4
// 10d/01-alert-consumer.puml): топик alerts.events с ключом alert_id и
// запросы системных уведомлений notifications.requested (system.go,
// R0.4.7).
package bus

import (
	"context"
	"errors"

	"github.com/google/uuid"

	monitoringport "alveola/internal/monitoring/port"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/msgbus"
)

// AlertsConsumer — имя потребителя alerts.events в шине.
const AlertsConsumer = "notification.alerts"

// DispatchPort — доставка оповещения по тревоге (10d/01, DispatchPort).
// Отмена незавершённых доставок (CancelPending) — с событием смены
// состояния тревоги (R0.8.4).
type DispatchPort interface {
	DispatchAlert(ctx context.Context, a domain.AlertRef) error
}

// Consumer — подписчик alerts.events.
type Consumer struct {
	dispatch DispatchPort
}

// New возвращает подписчика.
func New(dispatch DispatchPort) *Consumer { return &Consumer{dispatch: dispatch} }

// Subscription — подписка для регистрации в шине до её запуска.
func (c *Consumer) Subscription() msgbus.Subscription {
	return msgbus.Subscription{
		Topic:    monitoringport.TopicAlertEvents,
		Consumer: AlertsConsumer,
		Handler:  c.HandleAlertEvent,
	}
}

// Дефекты события: обработать его в контексте какой-либо организации
// нельзя.
var (
	errTenantMismatch = errors.New("организация в теле события не совпадает с заголовком tenant_id")
	errNoAlertID      = errors.New("событие тревоги без alert_id")
)

// HandleAlertEvent обрабатывает событие alerts.events. Вариант тела
// определяется заголовком event_type без разбора тела (10d/01,
// EventConsumer). Объём R0.3.6 — срабатывание и напоминание
// (AlertTriggered); вариант смены состояния (отмена незавершённых
// доставок по подтверждению, уведомление о возврате в норму) — R0.8.4,
// а событие неизвестного варианта от более новой схемы пропускается.
//
// Проверка порядкового номера (SeqGuard 10d/01) нужна событию смены
// состояния: переигранное «сработала» после «подтверждена» дало бы
// оповещение по подтверждённой тревоге. Для одного AlertTriggered её
// заменяет идемпотентность по (alert_id, repeat_index); проверку вводит
// R0.8.4 вместе с обработкой смены состояния.
func (c *Consumer) HandleAlertEvent(ctx context.Context, e msgbus.Event) error {
	if e.Type != monitoringport.EventTypeAlertTriggered {
		return nil
	}
	v, err := msgbus.Decode[monitoringport.AlertTriggeredEvent](e)
	if err != nil {
		return err
	}
	if v.TenantID != e.TenantID {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errTenantMismatch)
	}
	if v.AlertID == uuid.Nil {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errNoAlertID)
	}
	return c.dispatch.DispatchAlert(ctx, AlertRef(v))
}

// AlertRef — тревога из тела события.
func AlertRef(v monitoringport.AlertTriggeredEvent) domain.AlertRef {
	p := v.Payload
	a := domain.AlertRef{
		AlertID:     v.AlertID,
		TenantID:    v.TenantID,
		DeviceID:    p.DeviceID,
		Kind:        domain.AlertKind(p.Kind),
		Severity:    domain.Severity(p.Severity),
		TriggeredAt: v.OccurredAt.Time,
		RepeatIndex: p.RepeatIndex,
	}
	if p.SiteID != nil {
		a.SiteID = *p.SiteID
	}
	if p.Metric != nil {
		a.Metric = domain.Metric(*p.Metric)
	}
	if p.Value != nil {
		a.Value = *p.Value
	}
	if p.Threshold != nil {
		a.Threshold = *p.Threshold
	}
	return a
}
