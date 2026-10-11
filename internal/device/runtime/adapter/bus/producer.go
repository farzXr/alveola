// Package bus — события модуля device/runtime: публикация
// device.status.changed (C4 L4 10h/06-status-change-producer.puml) и
// подписка на device.binding.changed (10h/02, bindingChangeRule).
package bus

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/runtime/app/liveness"
	"alveola/internal/device/runtime/domain"
	"alveola/internal/device/runtime/port"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
)

// StatusChangeProducer — liveness.Producer: событие пишется в исходящую
// таблицу runtime.outbox транзакцией с контекстом организации
// устройства. Своей схемы данных у модуля нет (состояние — в Redis), и
// исходящая таблица — единственная его таблица в PostgreSQL на R0–R1,
// как у конвейера приёма (00-conventions.md, раздел 2.1). Доменного
// изменения в этой транзакции нет: оно уже выполнено в Redis, а отказ
// записи события возвращает переход в хранилище (Store.Requeue).
type StatusChangeProducer struct {
	pool   *pg.Pool
	events msgbus.Publisher
}

var _ liveness.Producer = (*StatusChangeProducer)(nil)

// NewStatusChangeProducer возвращает публикатор. events — публикатор
// исходящей таблицы runtime.outbox.
func NewStatusChangeProducer(pool *pg.Pool, events msgbus.Publisher) *StatusChangeProducer {
	return &StatusChangeProducer{pool: pool, events: events}
}

// Publish — liveness.Producer.
func (p *StatusChangeProducer) Publish(ctx context.Context, t domain.Transition) error {
	// last_seen_at в схеме обязательно. Устройство, засеянное после утраты
	// хранилища и не приславшее ни одного признака, последним признаком
	// не располагает — честнее всего момент обнаружения, а не начало эпохи.
	lastSeen := t.LastSeenAt
	if lastSeen.IsZero() {
		lastSeen = t.ChangedAt
	}
	ev := port.DeviceStatusChanged{
		TenantID:   t.Ref.TenantID,
		DeviceID:   t.Ref.DeviceID,
		Status:     t.To,
		Reason:     t.Reason,
		LastSeenAt: msgbus.At(lastSeen),
		ChangedAt:  msgbus.At(t.ChangedAt),
	}
	if t.Ref.SiteID != uuid.Nil {
		site := t.Ref.SiteID
		ev.SiteID = &site
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("runtime: тело события: %w", err)
	}
	return p.pool.InTenantTx(ctx, t.Ref.TenantID, func(tx pgx.Tx) error {
		return p.events.Publish(ctx, tx, msgbus.Event{
			Topic:      port.TopicDeviceStatusChanged,
			Type:       port.EventTypeDeviceStatusChanged,
			TenantID:   t.Ref.TenantID,
			Key:        msgbus.PartitionKey(t.Ref.TenantID, t.Ref.DeviceID),
			Payload:    payload,
			OccurredAt: t.ChangedAt,
		})
	})
}
