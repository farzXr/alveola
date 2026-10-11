//go:build integration

package app_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/identity/app/registry"
	"alveola/internal/device/identity/domain"
	"alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz/relation"
)

// bindAs привязывает устройство к организации tenant кодом code.
func bindAs(t *testing.T, e *env, tenant uuid.UUID, serial, code string) error {
	t.Helper()
	_, err := e.devices.BindDevice(t.Context(), port.BindDeviceRequest{TenantID: tenant, SerialNumber: serial, ClaimCode: code,
		RequestedBy: uuid.New()})
	return err
}

// US-306: «Given устройство отвязано, When операция завершена, Then
// прежний код недействителен, а новый возвращён в ответе». Отвязка
// снимает организацию, площадку и помещение, увеличивает номер привязки;
// в той же транзакции — device.binding.changed (UNBOUND) от имени
// прежней организации; конвейер приёма устройство больше не принимает.
// Новым кодом устройство привязывается заново — к любой организации.
func TestUS306_UnbindIssuesNewCode(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	dev := importOne(t, e, "ALV-306-1")
	_, err := e.devices.BindDevice(ctx, port.BindDeviceRequest{TenantID: e.tenants.A.ID, SerialNumber: "ALV-306-1",
		ClaimCode: string(dev.Code), Room: "Кабинет 1"})
	require.NoError(t, err)
	site := uuid.New()
	_, err = e.admin.Exec(ctx, `UPDATE devices.devices SET site_id = $1 WHERE device_id = $2`, site, dev.DeviceID)
	require.NoError(t, err)
	e.clock.Advance(1000)

	resp, err := e.devices.UnbindDevice(ctx, port.UnbindDeviceRequest{DeviceID: dev.DeviceID, TenantID: e.tenants.A.ID})
	require.NoError(t, err)
	got := resp.Device
	assert.Equal(t, port.DeviceStatusUnbound, got.Status)
	assert.Equal(t, uuid.Nil, got.TenantID)
	assert.Equal(t, uuid.Nil, got.SiteID, "площадка прежнего владельца очищена")
	assert.Empty(t, got.Room)
	assert.Equal(t, int64(2), got.BindingGeneration)
	assert.Equal(t, e.clock.Now(), got.UnboundAt)
	code, err := domain.ParseClaimCode(resp.NewClaimCode)
	require.NoError(t, err, "новый код — в ответе, в виде для показа")
	assert.NotEqual(t, dev.Code, code)

	var (
		status, prevTenant string
		room, tenantStatus *string
		retention          *int32
	)
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT status, room, tenant_status, retention_days FROM devices.devices WHERE device_id = $1`, dev.DeviceID).
		Scan(&status, &room, &tenantStatus, &retention))
	assert.Equal(t, "UNBOUND", status)
	assert.Nil(t, room)
	assert.Nil(t, tenantStatus)
	assert.Nil(t, retention)

	var payload []byte
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT payload FROM devices.outbox WHERE payload->>'change_kind' = 'UNBOUND'`).Scan(&payload))
	var body map[string]any
	require.NoError(t, json.Unmarshal(payload, &body))
	prevTenant, _ = body["previous_tenant_id"].(string) //nolint:errcheck // пустое значение уронит проверку
	assert.Equal(t, e.tenants.A.ID.String(), prevTenant)
	assert.Equal(t, site.String(), body["previous_site_id"])
	assert.Nil(t, body["current_tenant_id"])
	assert.Equal(t, float64(2), body["binding_generation"])
	assert.Equal(t, true, body["certificate_revoked"], "отвязка отзывает сертификаты (FR-17a, R1.1.5): событие — команда отзыва для device/provisioning")

	r, err := e.devices.ResolveDevice(ctx, port.ResolveDeviceRequest{DeviceID: dev.DeviceID})
	require.NoError(t, err)
	assert.Equal(t, port.FailureDeviceUnbound, r.Failure, "показания отвязанного устройства не принимаются")

	assert.True(t, apperr.Is(bindAs(t, e, e.tenants.A.ID, "ALV-306-1", string(dev.Code)), apperr.NotFound),
		"прежний код недействителен")
	require.NoError(t, bindAs(t, e, e.tenants.B.ID, "ALV-306-1", resp.NewClaimCode), "новым кодом — привязка к другой организации")
	card, err := e.devices.GetDevice(ctx, port.GetDeviceRequest{TenantID: e.tenants.B.ID, DeviceID: dev.DeviceID})
	require.NoError(t, err)
	assert.Equal(t, int64(3), card.Device.BindingGeneration)
	assert.Empty(t, card.Device.Room, "подпись прежнего владельца новому не видна")

	// Отношения движка (R1.3.2) по ключу организации устройства в порядке
	// seq: привязка к A, удаление при отвязке, привязка к B; площадка —
	// удаление своим ключом.
	rows, err := e.admin.Query(ctx, `
		SELECT op, payload->'write'->'subject'->>'id' FROM devices.outbox
		WHERE kind = 'RELATION' AND relation_key = $1 ORDER BY seq`, relation.DeviceOrganizationKey(dev.DeviceID))
	require.NoError(t, err)
	type rel struct {
		Op      string
		Subject *string
	}
	got3, err := pgx.CollectRows(rows, pgx.RowToStructByPos[rel])
	require.NoError(t, err)
	a, b := e.tenants.A.ID.String(), e.tenants.B.ID.String()
	assert.Equal(t, []rel{{"WRITE", &a}, {"DELETE", nil}, {"WRITE", &b}}, got3)
	var siteOp string
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT op FROM devices.outbox WHERE kind = 'RELATION' AND relation_key = $1`,
		relation.DeviceSiteKey(dev.DeviceID)).Scan(&siteOp))
	assert.Equal(t, "DELETE", siteOp)
}

// Отвязать можно только своё привязанное устройство: чужое,
// несуществующее и уже отвязанное — один ответ «не найдено», и строка не
// меняется.
func TestUnbind_NotFoundCases(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	foreign := e.tenants.A.DeviceIDs[0]
	_, err := e.devices.UnbindDevice(ctx, port.UnbindDeviceRequest{DeviceID: foreign, TenantID: e.tenants.B.ID})
	assert.True(t, apperr.Is(err, apperr.NotFound), "чужое: %v", err)
	var status string
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT status FROM devices.devices WHERE device_id = $1`, foreign).Scan(&status))
	assert.Equal(t, "BOUND", status, "строка чужого устройства не изменилась")

	_, err = e.devices.UnbindDevice(ctx, port.UnbindDeviceRequest{DeviceID: uuid.New(), TenantID: e.tenants.A.ID})
	assert.True(t, apperr.Is(err, apperr.NotFound), "несуществующее")
	dev := importOne(t, e, "ALV-306-U")
	_, err = e.devices.UnbindDevice(ctx, port.UnbindDeviceRequest{DeviceID: dev.DeviceID, TenantID: e.tenants.A.ID})
	assert.True(t, apperr.Is(err, apperr.NotFound), "не привязанное")
}

// Устройство, занесённое служебной регистрацией (R0.3.2), кода не имело:
// отвязка выдаёт ему первый код, и им устройство привязывается.
func TestUnbind_RegisteredDeviceGetsCode(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	d, err := e.registry.Register(ctx, registry.RegisterRequest{TenantID: e.tenants.A.ID, Serial: "ALV-306-REG"})
	require.NoError(t, err)
	resp, err := e.devices.UnbindDevice(ctx, port.UnbindDeviceRequest{DeviceID: d.ID, TenantID: e.tenants.A.ID})
	require.NoError(t, err)
	require.NoError(t, bindAs(t, e, e.tenants.A.ID, "ALV-306-REG", resp.NewClaimCode))
}

// ResetClaimCode: перевыпуск кода непривязанного устройства снимает
// блокировку попыток по устройству (ручное снятие, 10f/07) — прежний код
// недействителен, новым устройство привязывается сразу; привязанному
// устройству код не перевыпускается.
func TestResetClaimCode(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	dev := importOne(t, e, "ALV-RST-1")
	for range 5 {
		require.Error(t, bindAs(t, e, e.tenants.B.ID, "ALV-RST-1", wrongCode(dev)))
	}
	_, locked := claimState(t, e, dev.DeviceID)
	require.True(t, locked)

	code, err := e.binding.ResetClaimCode(ctx, dev.DeviceID)
	require.NoError(t, err)
	failed, locked := claimState(t, e, dev.DeviceID)
	assert.Zero(t, failed)
	assert.False(t, locked, "блокировка снята")
	assert.True(t, apperr.Is(bindAs(t, e, e.tenants.A.ID, "ALV-RST-1", string(dev.Code)), apperr.NotFound), "прежний код недействителен")
	require.NoError(t, bindAs(t, e, e.tenants.A.ID, "ALV-RST-1", string(code)))

	_, err = e.binding.ResetClaimCode(ctx, dev.DeviceID)
	assert.True(t, apperr.Is(err, apperr.NotFound), "привязанному — нет: %v", err)
	_, err = e.binding.ResetClaimCode(ctx, uuid.New())
	assert.True(t, apperr.Is(err, apperr.NotFound))
}
