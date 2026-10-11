//go:build integration

package app_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/identity/domain"
	"alveola/internal/device/identity/port"
	provisioningport "alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/msgbus"
)

// US-704 (модуль): поиск по серийному номеру с корпуса — поперёк
// организаций (И-2): состояние устройства, организация, состояние
// сертификата, блокировка попыток привязки и последние отказы обработки
// показаний по классам (И-11: ключ сообщения — устройство либо
// «организация:устройство»); кода привязки и помещения в ответе нет;
// старые отказы и отказы других устройств не показываются; поиск — только
// сотруднику поддержки; неизвестный номер — 404.
func TestFindDeviceBySerial_US704(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	bound := e.tenants.A.DeviceIDs[0]
	var serial string
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT serial_number FROM devices.devices WHERE device_id = $1`, bound).Scan(&serial))
	_, err := e.admin.Exec(ctx, `UPDATE devices.devices SET room = 'Палата 4' WHERE device_id = $1`, bound)
	require.NoError(t, err)
	issued := e.clock.Now().Add(-24 * time.Hour)
	e.certs.m.Store(bound, provisioningport.GetCertificateStatusResponse{CertificateSerialHex: "0a1b", DeviceID: bound,
		State: "ACTIVE", IssuedAt: issued, ExpiresAt: issued.Add(90 * 24 * time.Hour)})
	for i, f := range []struct {
		key   string
		class msgbus.FailureClass
		at    time.Time
	}{
		{bound.String(), msgbus.FailureSchemaInvalid, e.clock.Now().Add(-time.Hour)},
		{bound.String(), msgbus.FailureSchemaInvalid, e.clock.Now().Add(-2 * time.Hour)},
		{msgbus.PartitionKey(e.tenants.A.ID, bound), msgbus.FailurePersistFailed, e.clock.Now().Add(-3 * time.Hour)},
		{bound.String(), msgbus.FailureDeviceBlocked, e.clock.Now().Add(-20 * 24 * time.Hour)},
		{uuid.NewString(), msgbus.FailureDeviceUnknown, e.clock.Now()},
	} {
		require.NoError(t, e.dlq.Put(ctx, msgbus.DeadLetter{OriginalTopic: "telemetry.raw.v1", OriginalOffset: int64(i),
			OriginalKey: []byte(f.key), OriginalPayload: []byte(`{"co2_ppm":900}`), FailureClass: f.class,
			FailureMessage: "отказ", ConsumerGroup: "telemetry.ingestion", FailedAt: f.at}))
	}

	resp, err := e.devices.FindDeviceBySerial(ctx, port.FindDeviceBySerialRequest{SerialNumber: "  " + serial + " ", SupportOperator: "op-1"})
	require.NoError(t, err)
	assert.Equal(t, bound, resp.Device.DeviceID)
	assert.Equal(t, e.tenants.A.ID, resp.Device.TenantID)
	assert.Equal(t, port.DeviceStatusBound, resp.Device.Status)
	assert.Empty(t, resp.Device.Room, "помещение — данные объекта клиента")
	require.NotNil(t, resp.Certificate)
	assert.Equal(t, "ACTIVE", resp.Certificate.State)
	assert.Equal(t, "0a1b", resp.Certificate.CertificateSerialHex)
	assert.True(t, resp.ClaimLockedUntil.IsZero())
	require.Len(t, resp.RecentFailures, 2, "старше 14 суток и чужие — не показываются")
	assert.Equal(t, string(msgbus.FailureSchemaInvalid), resp.RecentFailures[0].FailureClass)
	assert.Equal(t, int32(2), resp.RecentFailures[0].Count)
	assert.Equal(t, e.clock.Now().Add(-time.Hour), resp.RecentFailures[0].OccurredAt)
	assert.Equal(t, string(msgbus.FailurePersistFailed), resp.RecentFailures[1].FailureClass, "событие шины по ключу организации")

	locked := importOne(t, e, "ALV-704-LOCK")
	until := e.clock.Now().Add(10 * time.Minute)
	_, err = e.admin.Exec(ctx, `UPDATE devices.device_claims SET failed_attempts = 5, locked_until = $2 WHERE device_id = $1`,
		locked.DeviceID, until)
	require.NoError(t, err)
	unbound, err := e.devices.FindDeviceBySerial(ctx, port.FindDeviceBySerialRequest{SerialNumber: "ALV-704-LOCK", SupportOperator: "op-1"})
	require.NoError(t, err)
	assert.Equal(t, uuid.Nil, unbound.Device.TenantID)
	assert.Equal(t, until, unbound.ClaimLockedUntil)
	assert.Nil(t, unbound.Certificate, "сертификат не выпускался")
	assert.Empty(t, unbound.RecentFailures)

	_, err = e.devices.FindDeviceBySerial(ctx, port.FindDeviceBySerialRequest{SerialNumber: "ALV-NOPE", SupportOperator: "op-1"})
	assert.True(t, apperr.Is(err, apperr.NotFound))
	_, err = e.devices.FindDeviceBySerial(ctx, port.FindDeviceBySerialRequest{SerialNumber: serial})
	assert.True(t, apperr.Is(err, apperr.Invalid), "без сотрудника")
}

// Перевыпуск кода поддержкой (FR-14a, FR-14b): заблокированное после
// пяти неудач устройство и организация обратившегося снова привязывают
// — новым кодом; прежний код недействителен; привязанное устройство —
// 404.
func TestResetClaimCode_UnlocksDeviceAndTenant(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	dev := importOne(t, e, "ALV-704-RESET")
	tenant := e.tenants.B.ID
	for range 5 {
		err := bindAs(t, e, tenant, "ALV-704-RESET", "ZZZZZZZZZZ")
		require.True(t, apperr.Is(err, apperr.NotFound))
	}
	err := bindAs(t, e, tenant, "ALV-704-RESET", string(dev.Code))
	require.True(t, apperr.Is(err, apperr.NotFound), "попытки заблокированы — и верный код отвергается")

	resp, err := e.devices.ResetClaimCode(ctx, port.ResetClaimCodeRequest{DeviceID: dev.DeviceID, SupportOperator: "op-1", TenantID: tenant})
	require.NoError(t, err)
	assert.Equal(t, dev.DeviceID, resp.DeviceID)
	code, err := domain.ParseClaimCode(resp.NewClaimCode)
	require.NoError(t, err)
	assert.NotEqual(t, dev.Code, code)
	assert.True(t, apperr.Is(bindAs(t, e, tenant, "ALV-704-RESET", string(dev.Code)), apperr.NotFound), "прежний код недействителен")
	require.NoError(t, bindAs(t, e, tenant, "ALV-704-RESET", resp.NewClaimCode), "блокировка устройства и организации снята")

	_, err = e.devices.ResetClaimCode(ctx, port.ResetClaimCodeRequest{DeviceID: dev.DeviceID, SupportOperator: "op-1"})
	assert.True(t, apperr.Is(err, apperr.NotFound), "привязанное — сначала отвязать")
	_, err = e.devices.ResetClaimCode(ctx, port.ResetClaimCodeRequest{DeviceID: dev.DeviceID})
	assert.True(t, apperr.Is(err, apperr.Invalid), "без сотрудника")
}
