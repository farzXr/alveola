package alerts

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	adminport "alveola/internal/admin/port"
	domainalerts "alveola/internal/monitoring/domain/alerts"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/msgbus"
)

// Запись событий тревоги в исходящую таблицу rules.outbox (C4 L4
// 10c/13-alert-producer, AlertOutboxWriter: Triggered, LifecycleChanged).
// Топик один — alerts.events, ключ — alert_id: все события одной тревоги
// попадают потребителю по порядку, а номер seq, присвоенный в той же
// транзакции, позволяет отбросить переигранное старое (06, раздел 3.5).

// publishTriggered записывает AlertTriggered тревоги a (срабатывание при
// RepeatIndex = 0, напоминание при RepeatIndex > 0) в транзакции tx.
func (s *Service) publishTriggered(ctx context.Context, tx pgx.Tx, a domainalerts.Alert) error {
	payload, err := json.Marshal(TriggeredEvent(a))
	if err != nil {
		return fmt.Errorf("monitoring: тело AlertTriggered: %w", err)
	}
	at := a.TriggeredAt
	if a.RepeatIndex > 0 {
		at = s.clock.Now()
	}
	return s.publish(ctx, tx, a, port.EventTypeAlertTriggered, payload, at)
}

// publishStateChanged записывает AlertStateChanged тревоги a после
// перехода, выполненного актором actor, и запись журнала действий
// организации о подтверждении или закрытии.
func (s *Service) publishStateChanged(ctx context.Context, tx pgx.Tx, a domainalerts.Alert, actor domainalerts.Actor) error {
	ev := StateChangedEvent(a, actor, s.clock.Now())
	payload, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("monitoring: тело AlertStateChanged: %w", err)
	}
	if err := s.publish(ctx, tx, a, port.EventTypeAlertStateChanged, payload, ev.OccurredAt.Time); err != nil {
		return err
	}
	activity, ok := AlertActivity(a, actor, ev.OccurredAt.Time)
	if !ok {
		return nil
	}
	return adminport.PublishActivity(ctx, tx, s.events, activity)
}

// ActivitySystemJob — имя процесса автоматики в журнале действий
// организации (Actor.system_job): закрытие тревог по восстановлению
// показаний, связи, удалению правила, отвязке устройства.
const ActivitySystemJob = "monitoring"

// AlertActivity — запись журнала действий организации (FR-35a, R2.7.1)
// о переходе тревоги a, выполненном актором actor в момент at:
// подтверждение и закрытие пользователем либо автоматикой. Переход,
// выполненный сотрудником платформы, в журнал организации не входит
// (US-705) — ok = false; другие переходы (срабатывание) — тоже.
func AlertActivity(a domainalerts.Alert, actor domainalerts.Actor, at time.Time) (adminport.ActivityRecorded, bool) {
	var action adminport.ActivityAction
	switch a.State {
	case domainalerts.StateAcknowledged:
		action = adminport.ActivityAlertAcknowledged
	case domainalerts.StateResolved:
		action = adminport.ActivityAlertResolved
	case domainalerts.StateFiring:
		return adminport.ActivityRecorded{}, false
	default:
		return adminport.ActivityRecorded{}, false
	}
	var out adminport.ActivityRecorded
	switch actor.Type {
	case domainalerts.ActorUser:
		out = adminport.UserActivity(a.TenantID, actor.ID, action, adminport.TargetAlert, a.ID.String(), a.SiteID, at)
	case domainalerts.ActorSystem:
		out = adminport.UserActivity(a.TenantID, uuid.Nil, action, adminport.TargetAlert, a.ID.String(), a.SiteID, at)
		out.ActorType, out.ActorID = adminport.ActivityActorSystem, ActivitySystemJob
	case domainalerts.ActorPlatformOperator:
		// Действие сотрудника платформы — в журнале операторов (US-705).
		return adminport.ActivityRecorded{}, false
	default:
		return adminport.ActivityRecorded{}, false
	}
	if a.State == domainalerts.StateResolved && a.Resolution != "" {
		out.ReasonCode = string(a.Resolution)
	}
	return out, true
}

func (s *Service) publish(ctx context.Context, tx pgx.Tx, a domainalerts.Alert, typ string, payload []byte, at time.Time) error {
	return s.events.Publish(ctx, tx, msgbus.Event{
		Topic:      port.TopicAlertEvents,
		Type:       typ,
		TenantID:   a.TenantID,
		Key:        a.ID.String(),
		Payload:    payload,
		OccurredAt: at,
	})
}

// TriggeredEvent — тело AlertTriggered для тревоги a (AlertEvent.avsc).
func TriggeredEvent(a domainalerts.Alert) port.AlertTriggeredEvent {
	payload := port.AlertTriggered{
		DeviceID:    a.DeviceID,
		Kind:        string(a.Kind),
		Severity:    string(a.Severity),
		DedupKey:    a.DedupKey,
		RepeatIndex: a.RepeatIndex,
	}
	if a.SiteID != uuid.Nil {
		site := a.SiteID
		payload.SiteID = &site
	}
	if a.RuleID != uuid.Nil {
		rule, metric, value, threshold := a.RuleID, string(a.Metric), a.Value, a.Threshold
		payload.RuleID, payload.Metric, payload.Value, payload.Threshold = &rule, &metric, &value, &threshold
	}
	if a.OfflineReason != "" {
		reason := string(a.OfflineReason)
		payload.OfflineReason = &reason
	}
	return port.AlertTriggeredEvent{
		AlertID:    a.ID,
		TenantID:   a.TenantID,
		Seq:        a.Seq,
		OccurredAt: msgbus.At(a.TriggeredAt),
		Payload:    payload,
	}
}

// StateChangedEvent — тело AlertStateChanged для тревоги a после
// перехода, выполненного актором actor в момент at. Основание — только у
// закрытой; идентификатор актора — только у человека (SYSTEM — без него).
func StateChangedEvent(a domainalerts.Alert, actor domainalerts.Actor, at time.Time) port.AlertStateChangedEvent {
	payload := port.AlertStateChanged{State: string(a.State), ActorType: string(actor.Type)}
	if a.State == domainalerts.StateResolved {
		r := string(a.Resolution)
		payload.Resolution = &r
	}
	if actor.Type != domainalerts.ActorSystem && actor.ID != uuid.Nil {
		id := actor.ID
		payload.ActorID = &id
	}
	return port.AlertStateChangedEvent{
		AlertID:    a.ID,
		TenantID:   a.TenantID,
		Seq:        a.Seq,
		OccurredAt: msgbus.At(at),
		Payload:    payload,
	}
}
