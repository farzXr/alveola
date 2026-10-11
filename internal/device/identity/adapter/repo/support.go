package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/identity/app/diagnostics"
	"alveola/internal/device/identity/domain"
)

var _ diagnostics.Repository = DeviceRepo{}

// FindBySerial — diagnostics.Repository: функция devices.find_by_serial
// (И-2; транзакция под ролью alveola_platform_admin, которой выдано только
// выполнение функций): фиксированный перечень колонок — без помещения и
// без кода привязки.
func (DeviceRepo) FindBySerial(ctx context.Context, tx pgx.Tx, serial string) (diagnostics.Record, error) {
	var (
		r              diagnostics.Record
		tenant, site   *uuid.UUID
		status         string
		bound, unbound *time.Time
		lockedUntil    *time.Time
	)
	err := tx.QueryRow(ctx, `
		SELECT device_id, tenant_id, site_id, serial_number, status, binding_generation,
		       provisioned_at, bound_at, unbound_at, claim_locked_until
		FROM devices.find_by_serial($1)`, serial).
		Scan(&r.Device.ID, &tenant, &site, &r.Device.Serial, &status, &r.Device.BindingGeneration,
			&r.Device.ProvisionedAt, &bound, &unbound, &lockedUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return diagnostics.Record{}, domain.ErrDeviceNotFound
	}
	if err != nil {
		return diagnostics.Record{}, fmt.Errorf("devices.find_by_serial: %w", err)
	}
	r.Device.Status = domain.Status(status)
	r.Device.ProvisionedAt = r.Device.ProvisionedAt.UTC()
	if tenant != nil {
		r.Device.TenantID = *tenant
	}
	if site != nil {
		r.Device.SiteID = *site
	}
	if bound != nil {
		r.Device.BoundAt = bound.UTC()
	}
	if unbound != nil {
		r.Device.UnboundAt = unbound.UTC()
	}
	if lockedUntil != nil {
		r.ClaimLockedUntil = lockedUntil.UTC()
	}
	return r, nil
}
