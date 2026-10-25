package port

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/msgbus"
)

// Топик и тип события «действие в организации» (06-data-contracts.md,
// раздел 3; решение реализации R2.7.1). Производители — модули-владельцы
// данных: Tenant Management (участники, роли, площадки, заявки на
// данные), Device Identity (привязка и площадка устройства), Device
// Provisioning (отзыв сертификата по запросу организации), Monitoring &
// Rules (правила и тревоги). Каждый пишет событие в свою исходящую
// таблицу в транзакции изменения; потребитель — admin (запись в
// audit.activity_log). Ключ — tenant_id: порядок записей организации
// сохраняется.
const (
	TopicActivityRecorded     = "activity.recorded.v1"
	EventTypeActivityRecorded = "alveola.admin.v1.ActivityRecorded"
)

// ActivityRecorded — тело события activity.recorded: поля
// ActivityLogEntry без activity_id (им служит event_id конверта).
type ActivityRecorded struct {
	TenantID   uuid.UUID         `json:"tenant_id"`
	ActorType  ActivityActorType `json:"actor_type"`
	ActorID    string            `json:"actor_id"`
	Action     ActivityAction    `json:"action"`
	TargetType ActivityTarget    `json:"target_type"`
	TargetID   string            `json:"target_id,omitempty"`
	// SiteID — площадка объекта; nil — вне площадок.
	SiteID     *uuid.UUID    `json:"site_id,omitempty"`
	ReasonCode string        `json:"reason_code,omitempty"`
	OccurredAt msgbus.Millis `json:"occurred_at"`
}

// UserActivity — тело события о действии пользователя userID над
// объектом targetType/targetID площадки siteID (uuid.Nil — вне
// площадок) в момент at.
func UserActivity(tenantID, userID uuid.UUID, action ActivityAction, targetType ActivityTarget, targetID string,
	siteID uuid.UUID, at time.Time) ActivityRecorded {
	a := ActivityRecorded{
		TenantID: tenantID, ActorType: ActivityActorUser, ActorID: userID.String(), Action: action,
		TargetType: targetType, TargetID: targetID, OccurredAt: msgbus.At(at),
	}
	if siteID != uuid.Nil {
		a.SiteID = &siteID
	}
	return a
}

// PublishActivity публикует событие activity.recorded в транзакции tx
// изменения модуля-источника (исходящая таблица источника, 00-conventions.md,
// раздел 11.2). Тело проверяется до публикации: дефект источника —
// ошибка его транзакции, а не неразобранное сообщение у потребителя.
//
// Действие пользователя без идентификатора (uuid.Nil: вызов служебного
// процесса через пользовательский метод порта) не записывается — у такой
// записи нет субъекта, а автоматика называет себя явно (ActivityActorSystem).
func PublishActivity(ctx context.Context, tx pgx.Tx, events msgbus.Publisher, a ActivityRecorded) error {
	if events == nil || (a.ActorType == ActivityActorUser && a.ActorID == uuid.Nil.String()) {
		return nil
	}
	if err := a.Entry(uuid.Max).Validate(); err != nil {
		return err
	}
	payload, err := json.Marshal(a)
	if err != nil {
		return fmt.Errorf("admin: тело события журнала организации: %w", err)
	}
	return events.Publish(ctx, tx, msgbus.Event{
		Topic: TopicActivityRecorded, Type: EventTypeActivityRecorded,
		TenantID: a.TenantID, Key: msgbus.PartitionKey(a.TenantID, uuid.Nil), Payload: payload,
		OccurredAt: a.OccurredAt.Time,
	})
}

// Entry — запись журнала по телу события eventID.
func (a ActivityRecorded) Entry(eventID uuid.UUID) ActivityLogEntry {
	e := ActivityLogEntry{
		ID: eventID, TenantID: a.TenantID, ActorType: a.ActorType, ActorID: a.ActorID, Action: a.Action,
		TargetType: a.TargetType, TargetID: a.TargetID, ReasonCode: a.ReasonCode, OccurredAt: a.OccurredAt.Time,
	}
	if a.SiteID != nil {
		e.SiteID = *a.SiteID
	}
	return e
}
