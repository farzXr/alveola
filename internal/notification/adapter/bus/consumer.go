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

// DispatchPort — доставка оповещения по тревоге (10d/01, DispatchPort):
// постановка по срабатыванию и напоминанию, отмена незавершённых
// доставок по смене состояния (R0.8.4).
type DispatchPort interface {
	DispatchAlert(ctx context.Context, a domain.AlertRef) error
	CancelPending(ctx context.Context, ref domain.AlertStateRef) error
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
// EventConsumer):
//
//   - AlertTriggered — срабатывание или напоминание: постановка
//     доставок (DispatchAlert);
//   - AlertStateChanged — подтверждение или закрытие: отмена
//     незавершённых доставок (CancelPending, R0.8.4). Уведомление о
//     возврате в норму по RESOLVED (10d/01, lifecyclePolicy) не
//     отправляется: шаблона для него нет в контракте (TemplateKind 10d/08)
//     — передано в R0.10.6;
//   - неизвестный вариант от более новой схемы — пропускается.
//
// Порядок событий одной тревоги охраняет SeqGuard в транзакции эффекта:
// событие с seq не больше обработанного отбрасывается (06, раздел 3.5).
func (c *Consumer) HandleAlertEvent(ctx context.Context, e msgbus.Event) error {
	switch e.Type {
	case monitoringport.EventTypeAlertTriggered:
		v, err := msgbus.Decode[monitoringport.AlertTriggeredEvent](e)
		if err != nil {
			return err
		}
		if err := check(e, v.TenantID, v.AlertID); err != nil {
			return err
		}
		return c.dispatch.DispatchAlert(ctx, AlertRef(v))
	case monitoringport.EventTypeAlertStateChanged:
		v, err := msgbus.Decode[monitoringport.AlertStateChangedEvent](e)
		if err != nil {
			return err
		}
		if err := check(e, v.TenantID, v.AlertID); err != nil {
			return err
		}
		return c.dispatch.CancelPending(ctx, domain.AlertStateRef{AlertID: v.AlertID, TenantID: v.TenantID, Seq: v.Seq,
			State: domain.AlertState(v.Payload.State)})
	default:
		return nil
	}
}

// check — дефекты, при которых событие нельзя обработать в контексте
// какой-либо организации.
func check(e msgbus.Event, tenantID, alertID uuid.UUID) error {
	if tenantID != e.TenantID {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errTenantMismatch)
	}
	if alertID == uuid.Nil {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errNoAlertID)
	}
	return nil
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
		Seq:         v.Seq,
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
	if p.OfflineReason != nil {
		a.OfflineReason = domain.OfflineReason(*p.OfflineReason)
	}
	return a
}
