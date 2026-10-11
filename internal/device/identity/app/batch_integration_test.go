//go:build integration

package app_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/identity/app/batch"
	"alveola/internal/device/identity/domain"
	"alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/crypto"
)

// Результат R0.5.1 «код невосстановим из базы» (FR-14b): устройства
// партии занесены непривязанными; в базе — только имитовставка кода с
// ключом crypto.hmac_key, совпадающая с вычисленной по коду из ответа;
// с другим ключом код не проверяется, а открытого кода нет ни в одной
// колонке ни устройства, ни кода привязки.
func TestImport_StoresOnlyKeyedMAC(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	preset := uuid.New()
	res, err := e.batch.Import(ctx, []batch.Item{
		{Line: 2, Serial: " ALV-B-0001 "},
		{Line: 3, Serial: "ALV-B-0002", DeviceID: preset},
		{Line: 4, Serial: "ALV-B-0003"},
	})
	require.NoError(t, err)
	require.Len(t, res, 3)
	assert.Equal(t, "ALV-B-0001", res[0].Serial, "серийный номер без пробелов по краям")
	assert.Equal(t, preset, res[1].DeviceID, "прошитый идентификатор сохраняется")
	assert.Equal(t, byte(7), byte(res[0].DeviceID.Version()), "новый идентификатор — UUIDv7")

	other, err := crypto.NewMAC([]byte("another-hmac-key-0123456789abcdef"))
	require.NoError(t, err)
	for _, r := range res {
		require.Len(t, string(r.Code), domain.ClaimCodeLength)
		var (
			tenant       *uuid.UUID
			status       string
			generation   int64
			hmac         []byte
			failed       int
			locked       *string
			deviceRow    string
			claimRow     string
			rotatedIsSet bool
		)
		require.NoError(t, e.admin.QueryRow(ctx, `
			SELECT d.tenant_id, d.status, d.binding_generation, c.claim_code_hmac, c.failed_attempts,
			       c.locked_until::text, row_to_json(d)::text, row_to_json(c)::text, c.rotated_at IS NOT NULL
			FROM devices.devices d JOIN devices.device_claims c USING (device_id)
			WHERE d.device_id = $1`, r.DeviceID).
			Scan(&tenant, &status, &generation, &hmac, &failed, &locked, &deviceRow, &claimRow, &rotatedIsSet))
		assert.Nil(t, tenant, "устройство партии не привязано")
		assert.Equal(t, "PROVISIONED", status)
		assert.Zero(t, generation, "привязок ещё не было")
		assert.Zero(t, failed)
		assert.Nil(t, locked)
		assert.True(t, rotatedIsSet)

		assert.Equal(t, e.mac.Sum(domain.ClaimMessage(r.DeviceID, r.Code)), hmac, "хранится имитовставка кода с ключом")
		assert.NotEqual(t, other.Sum(domain.ClaimMessage(r.DeviceID, r.Code)), hmac, "без ключа код не проверяется")
		for _, plain := range []string{string(r.Code), r.Code.Display(), strings.ToLower(string(r.Code))} {
			assert.NotContains(t, deviceRow, plain, "открытый код в строке устройства")
			assert.NotContains(t, claimRow, plain, "открытый код в строке кода привязки")
		}

		// Непривязанное устройство конвейер приёма не принимает.
		rr, err := e.devices.ResolveDevice(ctx, port.ResolveDeviceRequest{DeviceID: r.DeviceID})
		require.NoError(t, err)
		assert.Equal(t, port.FailureDeviceUnbound, rr.Failure)
	}

	// Загрузка партии — не смена привязки: событий нет.
	var events int
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT count(*) FROM devices.outbox`).Scan(&events))
	assert.Zero(t, events)
}

// Партия загружается целиком или не загружается: серийный номер,
// занятый в реестре (здесь — устройством фикстуры tenant-A), отклоняет
// всю партию; повтор номера внутри партии и неверный номер — отказ
// валидации с номером строки до обращения к базе.
func TestImport_AllOrNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	count := func() int {
		var n int
		require.NoError(t, e.admin.QueryRow(ctx, `SELECT count(*) FROM devices.devices WHERE tenant_id IS NULL`).Scan(&n))
		return n
	}

	_, err := e.batch.Import(ctx, []batch.Item{
		{Line: 2, Serial: "ALV-NEW-1"},
		{Line: 3, Serial: "tenant-A-device-1"},
	})
	require.ErrorIs(t, err, domain.ErrDuplicateSerial)
	assert.True(t, apperr.Is(err, apperr.Conflict))
	assert.Contains(t, err.Error(), "строка 3")
	assert.Zero(t, count(), "ни одно устройство партии не занесено")

	_, err = e.batch.Import(ctx, []batch.Item{{Line: 2, Serial: "ALV-X"}, {Line: 5, Serial: "ALV-X"}})
	require.ErrorIs(t, err, domain.ErrDuplicateSerial)
	assert.True(t, apperr.Is(err, apperr.Invalid))
	assert.Equal(t, "/5/serial_number", apperr.ViolationsOf(err)[0].Pointer)

	id := uuid.New()
	_, err = e.batch.Import(ctx, []batch.Item{{Line: 2, Serial: "ALV-Y", DeviceID: id}, {Line: 3, Serial: "ALV-Z", DeviceID: id}})
	require.ErrorIs(t, err, domain.ErrDuplicateDevice)

	_, err = e.batch.Import(ctx, []batch.Item{{Line: 7, Serial: "ALV 1"}})
	require.ErrorIs(t, err, domain.ErrInvalidSerial)
	assert.Contains(t, err.Error(), "строка 7")

	_, err = e.batch.Import(ctx, nil)
	assert.True(t, apperr.Is(err, apperr.Invalid), "пустая партия")
	assert.Zero(t, count())

	_, err = e.batch.Import(ctx, []batch.Item{{Line: 2, Serial: "ALV-OK"}})
	require.NoError(t, err)
	assert.Equal(t, 1, count())
}

// Код привязки недоступен рабочей роли вовсе: ни организации, ни
// приложению вне служебного доступа его имитовставка не нужна.
func TestImport_ClaimsHiddenFromAppRole(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	_, err := e.batch.Import(ctx, []batch.Item{{Line: 2, Serial: "ALV-H-1"}})
	require.NoError(t, err)
	err = e.pool.InTenantTx(ctx, e.tenants.A.ID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT claim_code_hmac FROM devices.device_claims`)
		return err
	})
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, "42501", pgErr.Code, "рабочей роли таблица кодов недоступна")
}
