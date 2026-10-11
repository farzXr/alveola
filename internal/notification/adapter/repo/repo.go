// Package repo — исходящий адаптер модуля notification к PostgreSQL
// (схема notifications; C4 L4 10d/12-delivery-log-writer.puml). Модели
// Bob в models/ и dberrors/ порождает make gen-db.
//
// Методы работают в транзакции вызывающего с контекстом организации
// (InTenantTx): организация аргументом не передаётся — колонка tenant_id
// новой строки заполняется current_setting('app.tenant_id'), и политика
// WITH CHECK сверяет её с тем же контекстом (10d/12, PGLogRepo).
package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/notification/adapter/repo/models"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/app/system"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/pg"
)

// tenantFromContext — организация транзакции в тексте запроса: тот же
// предикат, что у политики tenant_isolation.
const tenantFromContext = `NULLIF(current_setting('app.tenant_id', true), '')::uuid`

// Deliveries — журнал доставки notifications.notification_deliveries.
type Deliveries struct{}

var (
	_ delivery.Deliveries = Deliveries{}
	_ system.Deliveries   = Deliveries{}
)

// New возвращает репозиторий.
func New() Deliveries { return Deliveries{} }

// ForDispatch — записи журнала по паре (тревога, номер повтора); индекс
// notification_deliveries_alert_idx.
func (Deliveries) ForDispatch(ctx context.Context, tx pgx.Tx, key domain.DispatchKey) ([]domain.Delivery, error) {
	rows, err := models.NotificationDeliveries.Query(
		models.SelectWhere.NotificationDeliveries.AlertID.EQ(key.AlertID),
		models.SelectWhere.NotificationDeliveries.RepeatIndex.EQ(key.RepeatIndex),
	).All(ctx, pg.Bob(tx))
	if err != nil {
		return nil, fmt.Errorf("notifications.notification_deliveries: чтение: %w", err)
	}
	out := make([]domain.Delivery, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromModel(r))
	}
	return out, nil
}

// Record вставляет запись либо обновляет изменяемые колонки записи с тем
// же delivery_id. Неизменяемые колонки (организация, тревога, адресат,
// канал, номер повтора) при обновлении не трогаются: запись журнала
// описывает одну доставку от начала до конца.
func (Deliveries) Record(ctx context.Context, tx pgx.Tx, d domain.Delivery) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO notifications.notification_deliveries (
			delivery_id, tenant_id, site_id, alert_id, user_id, channel_id, channel, status,
			suppression_reason, address_masked, provider_message_id, failure_reason, attempt,
			repeat_index, sent_at, delivered_at)
		VALUES ($1, `+tenantFromContext+`, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		ON CONFLICT (delivery_id) DO UPDATE SET
			status = EXCLUDED.status,
			suppression_reason = EXCLUDED.suppression_reason,
			provider_message_id = EXCLUDED.provider_message_id,
			failure_reason = EXCLUDED.failure_reason,
			attempt = EXCLUDED.attempt,
			sent_at = EXCLUDED.sent_at,
			delivered_at = EXCLUDED.delivered_at`,
		d.ID, nullUUID(d.SiteID), nullUUID(d.AlertID), nullUUID(d.UserID), nullUUID(d.ChannelID),
		string(d.Channel), string(d.Status), nullString(string(d.SuppressionReason)), d.AddressMasked,
		nullString(d.ProviderMessageID), nullString(d.FailureReason), d.Attempt, d.RepeatIndex,
		nullTime(d.SentAt), nullTime(d.DeliveredAt))
	if err != nil {
		return fmt.Errorf("notifications.notification_deliveries: запись: %w", err)
	}
	return nil
}

// Get — запись журнала delivery_id организации контекста;
// domain.ErrDeliveryNotFound — её нет. Запись системного уведомления
// ищется по ключу идемпотентности запроса: delivery_id = request_id
// (R0.4.7).
func (Deliveries) Get(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Delivery, error) {
	r, err := models.NotificationDeliveries.Query(
		models.SelectWhere.NotificationDeliveries.DeliveryID.EQ(id),
	).One(ctx, pg.Bob(tx))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Delivery{}, domain.ErrDeliveryNotFound
	}
	if err != nil {
		return domain.Delivery{}, fmt.Errorf("notifications.notification_deliveries: чтение: %w", err)
	}
	return fromModel(r), nil
}

// fromModel — запись журнала из строки модели.
func fromModel(r *models.NotificationDelivery) domain.Delivery {
	return domain.Delivery{
		ID:                r.DeliveryID,
		TenantID:          r.TenantID,
		SiteID:            r.SiteID.V,
		AlertID:           r.AlertID.V,
		UserID:            r.UserID.V,
		ChannelID:         r.ChannelID.V,
		Channel:           domain.Channel(r.Channel),
		Status:            domain.Status(r.Status),
		SuppressionReason: domain.SuppressionReason(r.SuppressionReason.V),
		AddressMasked:     r.AddressMasked,
		ProviderMessageID: r.ProviderMessageID.V,
		FailureReason:     r.FailureReason.V,
		Attempt:           r.Attempt,
		RepeatIndex:       r.RepeatIndex,
		SentAt:            r.SentAt.V.UTC(),
		DeliveredAt:       r.DeliveredAt.V.UTC(),
	}
}

func nullUUID(id uuid.UUID) sql.Null[uuid.UUID] {
	return sql.Null[uuid.UUID]{V: id, Valid: id != uuid.Nil}
}

func nullString(s string) sql.Null[string] {
	return sql.Null[string]{V: s, Valid: s != ""}
}

func nullTime(t time.Time) sql.Null[time.Time] {
	return sql.Null[time.Time]{V: t.UTC(), Valid: !t.IsZero()}
}
