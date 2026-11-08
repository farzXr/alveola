package repo

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"alveola/internal/tenant/app/deviceusage"
)

// DeviceUsageRepo — deviceusage.Repository на tenants.device_usage
// (2079907_tenants_device_usage.sql).
type DeviceUsageRepo struct{}

var _ deviceusage.Repository = DeviceUsageRepo{}

// Apply — deviceusage.Repository. Изменение не старше записанного по паре
// (номер привязки, момент) строку не меняет.
func (DeviceUsageRepo) Apply(ctx context.Context, tx pgx.Tx, c deviceusage.Change) error {
	var site *uuid.UUID
	if c.SiteID != uuid.Nil {
		site = &c.SiteID
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO tenants.device_usage (tenant_id, device_id, site_id, bound, generation, changed_at)
		VALUES (NULLIF(current_setting('app.tenant_id', true), '')::uuid, $1, $2, $3, $4, $5)
		ON CONFLICT (tenant_id, device_id) DO UPDATE SET
			site_id = EXCLUDED.site_id, bound = EXCLUDED.bound,
			generation = EXCLUDED.generation, changed_at = EXCLUDED.changed_at
		WHERE (EXCLUDED.generation, EXCLUDED.changed_at) >=
		      (tenants.device_usage.generation, tenants.device_usage.changed_at)`,
		c.DeviceID, site, c.Bound, c.Generation, c.ChangedAt)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return deviceusage.ErrNoTenant
	}
	if err != nil {
		return fmt.Errorf("tenants.device_usage: запись: %w", err)
	}
	return nil
}

// Usage — deviceusage.Repository.
func (DeviceUsageRepo) Usage(ctx context.Context, tx pgx.Tx, sites []uuid.UUID) (int, map[uuid.UUID]int, error) {
	var bound int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM tenants.device_usage WHERE bound`).Scan(&bound); err != nil {
		return 0, nil, fmt.Errorf("tenants.device_usage: подсчёт: %w", err)
	}
	bySite := map[uuid.UUID]int{}
	if len(sites) == 0 {
		return bound, bySite, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT site_id, count(*) FROM tenants.device_usage
		WHERE bound AND site_id = ANY($1) GROUP BY site_id`, sites)
	if err != nil {
		return 0, nil, fmt.Errorf("tenants.device_usage: по площадкам: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id uuid.UUID
			n  int
		)
		if err := rows.Scan(&id, &n); err != nil {
			return 0, nil, fmt.Errorf("tenants.device_usage: по площадкам: %w", err)
		}
		bySite[id] = n
	}
	if err := rows.Err(); err != nil {
		return 0, nil, fmt.Errorf("tenants.device_usage: по площадкам: %w", err)
	}
	return bound, bySite, nil
}
