package repo

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"alveola/internal/device/identity/adapter/repo/dberrors"
	"alveola/internal/device/identity/app/batch"
	"alveola/internal/device/identity/domain"
)

var _ batch.Repository = DeviceRepo{}

// InsertProvisioned — batch.Repository: непривязанное устройство партии
// и имитовставка его кода. Транзакция — под ролью alveola_binder (И-1):
// ей выдана вставка только колонок device_id, serial_number, status и
// provisioned_at и только строк с tenant_id IS NULL и статусом
// PROVISIONED (политика binder_provision), поэтому — SQL-строкой с явным
// перечнем колонок, а не моделью Bob.
func (DeviceRepo) InsertProvisioned(ctx context.Context, tx pgx.Tx, d domain.Device, codeMAC []byte) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO devices.devices (device_id, serial_number, status, provisioned_at)
		VALUES ($1, $2, $3, $4)`, d.ID, d.Serial, string(d.Status), d.ProvisionedAt.UTC())
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr) && dberrors.DeviceErrors.ErrUniqueDevicesSerialNumberKey.Is(pgErr):
		return domain.ErrDuplicateSerial
	case errors.As(err, &pgErr) && dberrors.DeviceErrors.ErrUniqueDevicesPkey.Is(pgErr):
		return domain.ErrDuplicateDevice
	case err != nil:
		return fmt.Errorf("devices.devices: вставка устройства партии: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO devices.device_claims (device_id, claim_code_hmac, rotated_at)
		VALUES ($1, $2, $3)`, d.ID, codeMAC, d.ProvisionedAt.UTC()); err != nil {
		return fmt.Errorf("devices.device_claims: код привязки: %w", err)
	}
	return nil
}
