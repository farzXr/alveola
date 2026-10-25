package repo

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/domain"
)

// Policies — настройка push организации notifications.push_policies
// (2070301_notifications_push_providers.sql; R2.7.3, EN-R2.7c). Методы
// работают в транзакции вызывающего с контекстом организации.
type Policies struct{}

var _ channels.Policies = Policies{}

// NewPolicies возвращает репозиторий.
func NewPolicies() Policies { return Policies{} }

// Get — настройка организации контекста; found = false — строки нет.
func (Policies) Get(ctx context.Context, tx pgx.Tx) (domain.PushPolicy, bool, error) {
	var (
		p       domain.PushPolicy
		version *string
	)
	err := tx.QueryRow(ctx, `
		SELECT tenant_id, enabled, owner_notice_version, changed_by_user_id, changed_at
		FROM notifications.push_policies WHERE tenant_id = `+tenantFromContext).
		Scan(&p.TenantID, &p.Enabled, &version, &p.ChangedBy, &p.ChangedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PushPolicy{}, false, nil
	}
	if err != nil {
		return domain.PushPolicy{}, false, fmt.Errorf("notifications.push_policies: чтение: %w", err)
	}
	if version != nil {
		p.OwnerNoticeVersion = *version
	}
	p.ChangedAt = p.ChangedAt.UTC()
	return p, true, nil
}

// Upsert записывает настройку организации контекста.
func (Policies) Upsert(ctx context.Context, tx pgx.Tx, p domain.PushPolicy) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO notifications.push_policies (tenant_id, enabled, owner_notice_version, changed_by_user_id, changed_at)
		VALUES (`+tenantFromContext+`, $1, $2, $3, $4)
		ON CONFLICT (tenant_id) DO UPDATE
		SET enabled = EXCLUDED.enabled, owner_notice_version = EXCLUDED.owner_notice_version,
		    changed_by_user_id = EXCLUDED.changed_by_user_id, changed_at = EXCLUDED.changed_at`,
		p.Enabled, nullString(p.OwnerNoticeVersion), p.ChangedBy, p.ChangedAt.UTC())
	if err != nil {
		return fmt.Errorf("notifications.push_policies: запись: %w", err)
	}
	return nil
}

// Lock сериализует изменение настройки и добавление push-канала в
// организации tenantID до конца транзакции: изменение берёт блокировку
// исключительно, добавление — разделяемо (shared). Консультативная
// блокировка, а не FOR UPDATE: строки у организации, где владелец ещё не
// решал, нет, и FOR UPDATE ничего бы не заблокировал — канал,
// добавленный одновременно с выключением, пережил бы отзыв подписок.
func (Policies) Lock(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, shared bool) error {
	fn := "pg_advisory_xact_lock"
	if shared {
		fn = "pg_advisory_xact_lock_shared"
	}
	if _, err := tx.Exec(ctx, `SELECT `+fn+`(hashtextextended('push_policy:' || $1::text, 0))`, tenantID); err != nil {
		return fmt.Errorf("notifications.push_policies: блокировка: %w", err)
	}
	return nil
}
