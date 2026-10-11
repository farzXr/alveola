package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"alveola/internal/device/identity/adapter/repo/dberrors"
	"alveola/internal/device/identity/app/batch"
	"alveola/internal/device/identity/app/claim"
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

var _ claim.Store = DeviceRepo{}

// ReserveAttempt — claim.Store: попытка привязки непривязанного
// устройства с серийным номером serial учитывается ОДНИМ запросом —
// чтение прежнего состояния (с блокировкой строки) и запись нового в
// одном операторе, без «прочитать, увеличить, записать» в коде, которое
// при параллельных попытках отставало бы на их число (10f/07,
// reserveBeforeCheckRule). Истёкшая блокировка снимается, и счёт
// начинается заново; достигнут предел maxAttempts — блокировка до lockUntil;
// действующая блокировка не продлевается. Результат — было ли
// устройство заблокировано ДО этой попытки. Транзакция — под ролью
// alveola_binder (И-1), отдельная от транзакции привязки.
func (DeviceRepo) ReserveAttempt(ctx context.Context, tx pgx.Tx, serial string, now, lockUntil time.Time, maxAttempts int) (bool, error) {
	var locked bool
	err := tx.QueryRow(ctx, `
		WITH prev AS (
		    SELECT c.device_id, c.locked_until,
		           (c.locked_until IS NOT NULL AND c.locked_until > $2) AS locked,
		           CASE WHEN c.locked_until IS NOT NULL AND c.locked_until <= $2 THEN 1
		                ELSE c.failed_attempts + 1 END AS attempts
		    FROM devices.device_claims c
		    JOIN devices.devices d ON d.device_id = c.device_id
		    WHERE d.serial_number = $1 AND d.tenant_id IS NULL
		    FOR UPDATE OF c
		)
		UPDATE devices.device_claims c
		SET failed_attempts = p.attempts,
		    locked_until = CASE WHEN p.locked THEN p.locked_until
		                        WHEN p.attempts >= $4 THEN $3
		                        ELSE NULL END
		FROM prev p
		WHERE c.device_id = p.device_id
		RETURNING p.locked`, serial, now.UTC(), lockUntil.UTC(), maxAttempts).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("devices.device_claims: счёт попытки привязки: %w", err)
	}
	return locked, nil
}

// ResetAttempts — claim.Store: счётчик неуспешных попыток и блокировка
// устройства обнулены (код верен).
func (DeviceRepo) ResetAttempts(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `
		UPDATE devices.device_claims SET failed_attempts = 0, locked_until = NULL
		WHERE device_id = $1 AND (failed_attempts <> 0 OR locked_until IS NOT NULL)`, deviceID); err != nil {
		return fmt.Errorf("devices.device_claims: сброс счётчика попыток: %w", err)
	}
	return nil
}
