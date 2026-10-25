package repo

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/admin/app/activity"
	"alveola/internal/admin/domain"
	"alveola/internal/platform/pg"
)

// Activity — журнал действий организации audit.activity_log (R2.7.1):
// рабочая роль в контексте организации записи (политика
// tenant_isolation). Служебных ролей здесь нет: очистку по сроку
// выполняет планировщик (роль И-15), удаление по заявке — сага удаления
// данных (И-13).
type Activity struct {
	pool *pg.Pool
}

var _ activity.Repository = (*Activity)(nil)

// NewActivity возвращает хранилище журнала организации.
func NewActivity(pool *pg.Pool) *Activity { return &Activity{pool: pool} }

const activityColumns = `activity_id, tenant_id, actor_type, actor_id, action, target_type, target_id, site_id,
	reason_code, occurred_at`

// Insert — activity.Repository. Повтор события — ON CONFLICT DO NOTHING:
// запись неизменна, второй не появляется.
func (r *Activity) Insert(ctx context.Context, a domain.Activity, expiresAt, recordedAt time.Time) (bool, error) {
	var inserted bool
	err := r.pool.InTenantTx(ctx, a.TenantID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO audit.activity_log (`+activityColumns+`, expires_at, recorded_at)
			VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8, NULLIF($9, ''), $10, $11, $12)
			ON CONFLICT (activity_id) DO NOTHING`,
			a.ID, a.TenantID, string(a.ActorType), a.ActorID, string(a.Action), string(a.TargetType), a.TargetID,
			nullableUUID(a.SiteID), a.ReasonCode, a.OccurredAt.UTC(), expiresAt.UTC(), recordedAt.UTC())
		inserted = err == nil && tag.RowsAffected() == 1
		return err
	})
	if err != nil {
		return false, fmt.Errorf("журнал организации: запись: %w", err)
	}
	return inserted, nil
}

// Page — activity.Repository.
func (r *Activity) Page(ctx context.Context, f activity.Filter) ([]domain.Activity, error) {
	var (
		actor         *string
		from, to      *time.Time
		afterAt       *time.Time
		afterID       *uuid.UUID
		actionsFilter = f.Actions
	)
	if f.ActorUserID != uuid.Nil {
		v := f.ActorUserID.String()
		actor = &v
	}
	if !f.From.IsZero() {
		v := f.From.UTC()
		from = &v
	}
	if !f.To.IsZero() {
		v := f.To.UTC()
		to = &v
	}
	if f.After != nil {
		at := f.After.OccurredAt.UTC()
		afterAt, afterID = &at, &f.After.ID
	}
	if actionsFilter == nil {
		actionsFilter = []string{}
	}
	var out []domain.Activity
	err := r.pool.InTenantTx(ctx, f.TenantID, func(tx pgx.Tx) error {
		// Предикат tenant_id — сверх политики RLS: индекс
		// activity_log_tenant_occurred_idx и защита в глубину.
		rows, err := tx.Query(ctx, `SELECT `+activityColumns+` FROM audit.activity_log
			WHERE tenant_id = $1
			  AND (cardinality($2::text[]) = 0 OR action = ANY ($2))
			  AND ($3::text IS NULL OR (actor_type = 'USER' AND actor_id = $3))
			  AND ($4::timestamptz IS NULL OR occurred_at >= $4)
			  AND ($5::timestamptz IS NULL OR occurred_at < $5)
			  AND ($6::timestamptz IS NULL OR (occurred_at, activity_id) < ($6, $7::uuid))
			ORDER BY occurred_at DESC, activity_id DESC
			LIMIT $8`, f.TenantID, actionsFilter, actor, from, to, afterAt, afterID, f.Limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanActivity)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("журнал организации: чтение: %w", err)
	}
	return out, nil
}

// SetRetention — activity.Repository: одна инструкция UPDATE по
// организации (журнал организации — сотни и тысячи записей, а не
// миллионы, как показания).
func (r *Activity) SetRetention(ctx context.Context, tenantID uuid.UUID, days int32) (int64, error) {
	var n int64
	err := r.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE audit.activity_log
			SET expires_at = occurred_at + make_interval(days => $2)
			WHERE tenant_id = $1 AND expires_at <> occurred_at + make_interval(days => $2)`,
			tenantID, max(days, 0))
		n = tag.RowsAffected()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("журнал организации: срок хранения: %w", err)
	}
	return n, nil
}

func scanActivity(row pgx.CollectableRow) (domain.Activity, error) {
	var (
		a                             domain.Activity
		actorType, action, targetType string
		targetID, reasonCode          *string
		siteID                        *uuid.UUID
	)
	if err := row.Scan(&a.ID, &a.TenantID, &actorType, &a.ActorID, &action, &targetType, &targetID, &siteID,
		&reasonCode, &a.OccurredAt); err != nil {
		return domain.Activity{}, err
	}
	a.ActorType, a.Action, a.TargetType = domain.ActivityActorType(actorType), domain.ActivityAction(action),
		domain.ActivityTarget(targetType)
	if targetID != nil {
		a.TargetID = *targetID
	}
	if reasonCode != nil {
		a.ReasonCode = *reasonCode
	}
	if siteID != nil {
		a.SiteID = *siteID
	}
	a.OccurredAt = a.OccurredAt.UTC()
	return a, nil
}

// nullableUUID — uuid.Nil означает NULL.
func nullableUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}
