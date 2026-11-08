package repo

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"alveola/internal/tenant/app/ruleusage"
)

// RuleUsageRepo — ruleusage.Repository на tenants.rule_usage
// (2079904_tenants_rule_usage.sql).
type RuleUsageRepo struct{}

var _ ruleusage.Repository = RuleUsageRepo{}

// Apply — ruleusage.Repository. Отметка удаления не снимается, устройство
// без значения в событии не стирает записанное, момент — наибольший.
func (RuleUsageRepo) Apply(ctx context.Context, tx pgx.Tx, c ruleusage.Change) error {
	var device *uuid.UUID
	if c.DeviceID != uuid.Nil {
		device = &c.DeviceID
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO tenants.rule_usage (tenant_id, rule_id, device_id, deleted, changed_at)
		VALUES (NULLIF(current_setting('app.tenant_id', true), '')::uuid, $1, $2, $3, $4)
		ON CONFLICT (tenant_id, rule_id) DO UPDATE SET
			device_id  = coalesce(tenants.rule_usage.device_id, EXCLUDED.device_id),
			deleted    = tenants.rule_usage.deleted OR EXCLUDED.deleted,
			changed_at = greatest(tenants.rule_usage.changed_at, EXCLUDED.changed_at)`,
		c.RuleID, device, c.Deleted, c.ChangedAt)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return ruleusage.ErrNoTenant
	}
	if err != nil {
		return fmt.Errorf("tenants.rule_usage: запись: %w", err)
	}
	return nil
}

// Usage — ruleusage.Repository.
func (RuleUsageRepo) Usage(ctx context.Context, tx pgx.Tx) (total, maxPerDevice int, err error) {
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM tenants.rule_usage WHERE NOT deleted),
		       coalesce((SELECT max(n) FROM (
		           SELECT count(*) AS n FROM tenants.rule_usage
		           WHERE NOT deleted AND device_id IS NOT NULL
		           GROUP BY device_id) per_device), 0)`).
		Scan(&total, &maxPerDevice); err != nil {
		return 0, 0, fmt.Errorf("tenants.rule_usage: подсчёт: %w", err)
	}
	return total, maxPerDevice, nil
}
