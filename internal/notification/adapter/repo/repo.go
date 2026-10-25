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
	"github.com/stephenafamo/bob/dialect/psql/sm"

	"alveola/internal/notification/adapter/repo/models"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/app/deliverylog"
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
	_ deliverylog.Reader  = Deliveries{}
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
// канал и снимок провайдера push, номер повтора) при обновлении не
// трогаются: запись журнала описывает одну доставку от начала до конца.
func (Deliveries) Record(ctx context.Context, tx pgx.Tx, d domain.Delivery) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO notifications.notification_deliveries (
			delivery_id, tenant_id, site_id, alert_id, user_id, channel_id, channel, status,
			suppression_reason, address_masked, provider_message_id, failure_reason, attempt,
			repeat_index, sent_at, delivered_at, push_provider)
		VALUES ($1, `+tenantFromContext+`, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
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
		nullTime(d.SentAt), nullTime(d.DeliveredAt), nullString(string(d.PushProvider)))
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

// AcceptSeq — SeqGuard (10d/01): событие тревоги alertID с номером seq
// принимается, если номер больше последнего обработанного, и тогда
// становится последним вместе с состоянием state. Событие с номером не
// больше записанного — повтор или переигранное старое: false. Проверка и
// запись — одним оператором, под блокировкой строки тревоги: два
// одновременных события одной тревоги упорядочены.
func (Deliveries) AcceptSeq(ctx context.Context, tx pgx.Tx, alertID uuid.UUID, seq int64, state domain.AlertState) (bool, error) {
	tag, err := tx.Exec(ctx, `
		INSERT INTO notifications.alert_progress (alert_id, tenant_id, last_seq, state)
		VALUES ($1, `+tenantFromContext+`, $2, $3)
		ON CONFLICT (alert_id) DO UPDATE SET last_seq = EXCLUDED.last_seq, state = EXCLUDED.state, updated_at = now()
		WHERE alert_progress.last_seq < EXCLUDED.last_seq`, alertID, seq, string(state))
	if err != nil {
		return false, fmt.Errorf("notifications.alert_progress: запись: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// SuppressQueued переводит ещё не отправленные записи тревоги alertID
// (QUEUED, любого номера повтора) в SUPPRESSED с причиной reason и
// возвращает их число. Отправленные и окончательные не трогаются.
func (Deliveries) SuppressQueued(ctx context.Context, tx pgx.Tx, alertID uuid.UUID, reason domain.SuppressionReason) (int, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE notifications.notification_deliveries
		SET status = 'SUPPRESSED', suppression_reason = $2, failure_reason = NULL
		WHERE alert_id = $1 AND status = 'QUEUED'`, alertID, string(reason))
	if err != nil {
		return 0, fmt.Errorf("notifications.notification_deliveries: подавление: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// Lock — запись журнала delivery_id под блокировкой строки до конца
// транзакции: отметка результата попытки и отмена доставок тревоги
// (SuppressQueued) выполняются по очереди. Нет такой —
// domain.ErrDeliveryNotFound.
func (Deliveries) Lock(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Delivery, error) {
	r, err := models.NotificationDeliveries.Query(
		models.SelectWhere.NotificationDeliveries.DeliveryID.EQ(id),
		sm.ForUpdate(),
	).One(ctx, pg.Bob(tx))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Delivery{}, domain.ErrDeliveryNotFound
	}
	if err != nil {
		return domain.Delivery{}, fmt.Errorf("notifications.notification_deliveries: чтение: %w", err)
	}
	return fromModel(r), nil
}

// List — страница журнала доставки организации контекста, новые первыми
// (10d/12, LogReader). Предикат по организации — и в запросе (второй
// барьер к политике RLS), фильтры площадок — как у журнала тревог.
func (Deliveries) List(ctx context.Context, tx pgx.Tx, f deliverylog.Filter) ([]domain.Delivery, error) {
	rows, err := tx.Query(ctx, `
		SELECT delivery_id FROM notifications.notification_deliveries
		WHERE tenant_id = `+tenantFromContext+`
		  AND ($1::uuid IS NULL OR delivery_id < $1)
		  AND ($2::uuid IS NULL OR alert_id = $2)
		  AND ($3::uuid IS NULL OR user_id = $3)
		  AND (coalesce(cardinality($4::uuid[]), 0) = 0 OR site_id = ANY($4) OR ($5 AND site_id IS NULL))
		ORDER BY delivery_id DESC
		LIMIT $6`, nullUUID(f.Before), nullUUID(f.AlertID), nullUUID(f.UserID), f.SiteIDs, f.IncludeUnassigned, f.Limit)
	if err != nil {
		return nil, fmt.Errorf("notifications.notification_deliveries: выборка: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("notifications.notification_deliveries: выборка: %w", err)
	}
	if len(ids) == 0 {
		return []domain.Delivery{}, nil
	}
	list, err := models.NotificationDeliveries.Query(
		models.SelectWhere.NotificationDeliveries.DeliveryID.In(ids...),
		sm.OrderBy(models.NotificationDeliveries.Columns.DeliveryID).Desc(),
	).All(ctx, pg.Bob(tx))
	if err != nil {
		return nil, fmt.Errorf("notifications.notification_deliveries: чтение: %w", err)
	}
	out := make([]domain.Delivery, 0, len(list))
	for _, r := range list {
		out = append(out, fromModel(r))
	}
	return out, nil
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
		PushProvider:      domain.PushProvider(r.PushProvider.V),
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

// PurgeTenant — deliverylog.Reader: строки организации контекста
// транзакции в схеме notifications; журнал доставки — до каналов (внешний
// ключ channel_id). Политика eraser_delete пропускает только строки
// контекста, условие — тот же контекст.
func (Deliveries) PurgeTenant(ctx context.Context, tx pgx.Tx) (deliveries, channels int64, err error) {
	const where = ` WHERE tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid`
	for _, table := range []string{"notifications.notification_deliveries", "notifications.alert_progress",
		"notifications.contact_channels", "notifications.notification_preferences", "notifications.push_policies"} {
		tag, err := tx.Exec(ctx, `DELETE FROM `+table+where)
		if err != nil {
			return 0, 0, fmt.Errorf("%s: удаление строк организации: %w", table, err)
		}
		switch table {
		case "notifications.notification_deliveries":
			deliveries = tag.RowsAffected()
		case "notifications.contact_channels":
			channels = tag.RowsAffected()
		}
	}
	return deliveries, channels, nil
}
