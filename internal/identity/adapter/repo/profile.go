// Package repo — исходящий адаптер модуля identity к PostgreSQL (схема
// profiles; C4 L4 10g/07-profile-repository.puml). Модели Bob в models/
// и dberrors/ порождает make gen-db.
package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"alveola/internal/identity/app/erasure"
	"alveola/internal/identity/app/profiles"
	"alveola/internal/identity/domain"
)

// ProfileRepo — профили в profiles.profiles. Работает в транзакции
// вызывающего (InTenantTx организации профиля).
type ProfileRepo struct{}

var (
	_ profiles.Repository = ProfileRepo{}
	_ erasure.Repository  = ProfileRepo{}
)

// NewProfileRepo возвращает репозиторий.
func NewProfileRepo() ProfileRepo { return ProfileRepo{} }

// Upsert — profiles.Repository. Один запрос INSERT … ON CONFLICT: два
// одновременных входа пользователя не создают двух профилей (10g/03,
// idempotencyRule). Профиль пользователя в другой организации под
// политикой не виден, и обновление его строки политика отвергает —
// domain.ErrProfileTenantMismatch.
//
// Обновляются только поля проекции (почта, её подтверждение, имя,
// отметка сверки): организация и статус профиля при входе не меняются, а
// обезличенный профиль (ANONYMIZED) из утверждений не восстанавливается.
// Почта — шифротекстом p.EmailCiphertext (FR-28c, R0.10.8); возвращается
// открытый адрес из p — проекция утверждений, которую сохранили.
func (ProfileRepo) Upsert(ctx context.Context, tx pgx.Tx, p domain.Profile) (domain.Profile, bool, error) {
	var (
		out      = p
		inserted bool
		name     sql.Null[string]
		status   string
	)
	err := tx.QueryRow(ctx, `
		INSERT INTO profiles.profiles (user_id, tenant_id, idp_subject_id, email_ciphertext, email_verified,
		                               display_name, status, created_at, synced_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)
		ON CONFLICT (user_id) DO UPDATE
		    SET email_ciphertext = EXCLUDED.email_ciphertext, email_verified = EXCLUDED.email_verified,
		        display_name = EXCLUDED.display_name, synced_at = EXCLUDED.synced_at
		    WHERE profiles.status <> 'ANONYMIZED'
		RETURNING display_name, email_verified, status, created_at, synced_at, (xmax = 0)`,
		p.UserID, p.TenantID, p.IdPSubjectID, nullBytes(p.EmailCiphertext), p.EmailVerified,
		nullString(p.DisplayName), string(p.Status), p.CreatedAt,
	).Scan(&name, &out.EmailVerified, &status, &out.CreatedAt, &out.SyncedAt, &inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		// Обезличенный профиль: обновление пропущено условием WHERE.
		return domain.Profile{}, false, fmt.Errorf("profiles.profiles: профиль обезличен")
	}
	if err != nil {
		if isRLSViolation(err) {
			return domain.Profile{}, false, domain.ErrProfileTenantMismatch
		}
		return domain.Profile{}, false, fmt.Errorf("profiles.profiles: сохранение: %w", err)
	}
	out.DisplayName, out.Status = name.V, domain.Status(status)
	out.CreatedAt, out.SyncedAt = out.CreatedAt.UTC(), out.SyncedAt.UTC()
	return out, inserted, nil
}

// Anonymize — profiles.Repository: почта и отображаемое имя затираются,
// профиль — ANONYMIZED с отметкой времени (ограничение
// profiles_anonymized_check). Уже обезличенный профиль не меняется:
// отметка остаётся первой.
func (ProfileRepo) Anonymize(ctx context.Context, tx pgx.Tx, userID uuid.UUID, at time.Time) error {
	if _, err := tx.Exec(ctx, `
		UPDATE profiles.profiles
		SET email_ciphertext = NULL, display_name = NULL, status = 'ANONYMIZED', anonymized_at = $2
		WHERE user_id = $1 AND status <> 'ANONYMIZED'`, userID, at.UTC()); err != nil {
		return fmt.Errorf("profiles.profiles: обезличивание: %w", err)
	}
	return nil
}

func nullString(s string) sql.Null[string] { return sql.Null[string]{V: s, Valid: s != ""} }

func nullBytes(b []byte) sql.Null[[]byte] { return sql.Null[[]byte]{V: b, Valid: len(b) > 0} }

// isRLSViolation — отказ политики RLS (insufficient_privilege): строка с
// тем же ключом принадлежит другой организации.
func isRLSViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42501"
}

// UserIDs — erasure.Repository: пользователи с профилем в организации
// контекста транзакции (политика RLS).
func (ProfileRepo) UserIDs(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `SELECT user_id FROM profiles.profiles ORDER BY user_id`)
	if err != nil {
		return nil, fmt.Errorf("profiles.profiles: пользователи организации: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// DeleteTenant — erasure.Repository: профили организации контекста
// транзакции и её настройки федерации profiles.sso_configs (R1.8.3) —
// обе таблицы схемы (роль alveola_data_eraser, политика eraser_delete).
// Возвращает число удалённых профилей.
func (ProfileRepo) DeleteTenant(ctx context.Context, tx pgx.Tx) (int64, error) {
	if _, err := tx.Exec(ctx, `
		DELETE FROM profiles.sso_configs WHERE tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid`); err != nil {
		return 0, fmt.Errorf("profiles.sso_configs: удаление настроек федерации организации: %w", err)
	}
	tag, err := tx.Exec(ctx, `
		DELETE FROM profiles.profiles WHERE tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid`)
	if err != nil {
		return 0, fmt.Errorf("profiles.profiles: удаление профилей организации: %w", err)
	}
	return tag.RowsAffected(), nil
}
