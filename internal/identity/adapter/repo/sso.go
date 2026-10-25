package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"alveola/internal/identity/app/sso"
	"alveola/internal/identity/domain"
)

// SSORepo — настройки федерации в profiles.sso_configs (R1.8.3). Работает
// в транзакции вызывающего (InTenantTx организации): строка одна на
// организацию, и все запросы выбирают её политикой RLS, а не условием по
// tenant_id.
type SSORepo struct{}

var _ sso.Repository = SSORepo{}

// NewSSORepo возвращает репозиторий.
func NewSSORepo() SSORepo { return SSORepo{} }

// Lock — sso.Repository: транзакционная консультативная блокировка
// организации контекста.
func (SSORepo) Lock(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `
		SELECT pg_advisory_xact_lock(hashtextextended('sso:' || current_setting('app.tenant_id', true), 0))`); err != nil {
		return fmt.Errorf("profiles.sso_configs: блокировка: %w", err)
	}
	return nil
}

// Get — sso.Repository.
func (SSORepo) Get(ctx context.Context, tx pgx.Tx) (domain.SSOConfig, error) {
	var (
		c                 domain.SSOConfig
		protocol, status  string
		clientID, lastErr sql.Null[string]
		verifiedAt        sql.Null[time.Time]
	)
	err := tx.QueryRow(ctx, `
		SELECT tenant_id, protocol, metadata_url, client_id, allowed_email_domains, enabled, status, last_error,
		       verified_at, created_at, updated_at
		FROM profiles.sso_configs`).Scan(&c.TenantID, &protocol, &c.MetadataURL, &clientID, &c.AllowedEmailDomains,
		&c.Enabled, &status, &lastErr, &verifiedAt, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.SSOConfig{}, domain.ErrSSONotConfigured
	}
	if err != nil {
		return domain.SSOConfig{}, fmt.Errorf("profiles.sso_configs: чтение: %w", err)
	}
	c.Protocol, c.Status, c.ClientID, c.LastError = domain.SSOProtocol(protocol), domain.SSOStatus(status), clientID.V, lastErr.V
	if verifiedAt.Valid {
		at := verifiedAt.V.UTC()
		c.VerifiedAt = &at
	}
	c.CreatedAt, c.UpdatedAt = c.CreatedAt.UTC(), c.UpdatedAt.UTC()
	return c, nil
}

// Save — sso.Repository: INSERT … ON CONFLICT по организации.
func (SSORepo) Save(ctx context.Context, tx pgx.Tx, c domain.SSOConfig) error {
	var verifiedAt sql.Null[time.Time]
	if c.VerifiedAt != nil {
		verifiedAt = sql.Null[time.Time]{V: c.VerifiedAt.UTC(), Valid: true}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO profiles.sso_configs (tenant_id, idp_alias, protocol, metadata_url, client_id, allowed_email_domains,
		                                  enabled, status, last_error, verified_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (tenant_id) DO UPDATE
		    SET protocol = EXCLUDED.protocol, metadata_url = EXCLUDED.metadata_url, client_id = EXCLUDED.client_id,
		        allowed_email_domains = EXCLUDED.allowed_email_domains, enabled = EXCLUDED.enabled,
		        status = EXCLUDED.status, last_error = EXCLUDED.last_error, verified_at = EXCLUDED.verified_at,
		        updated_at = EXCLUDED.updated_at`,
		c.TenantID, c.Alias(), string(c.Protocol), c.MetadataURL, nullString(c.ClientID), c.AllowedEmailDomains,
		c.Enabled, string(c.Status), nullString(c.LastError), verifiedAt, c.CreatedAt.UTC(), c.UpdatedAt.UTC()); err != nil {
		return fmt.Errorf("profiles.sso_configs: сохранение: %w", err)
	}
	return nil
}

// MarkVerified — sso.Repository.
func (SSORepo) MarkVerified(ctx context.Context, tx pgx.Tx, at time.Time) error {
	if _, err := tx.Exec(ctx, `
		UPDATE profiles.sso_configs SET status = 'ACTIVE', verified_at = $1, updated_at = $1
		WHERE status = 'PENDING_VERIFICATION'`, at.UTC()); err != nil {
		return fmt.Errorf("profiles.sso_configs: подтверждение федерации: %w", err)
	}
	return nil
}
