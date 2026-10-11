//go:build integration

package app_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/identity/app/registry"
	"alveola/internal/device/identity/domain"
	"alveola/internal/device/identity/port"
	provisioningport "alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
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

// US-702 (модуль): принудительная перепривязка A → B в одной транзакции —
// организация B с копией её статуса, площадка и помещение прежнего
// владельца очищены, номер привязки + 1, новый код (прежний недействителен
// при будущей привязке); в devices.outbox — отношение организации
// устройства (B), удаление площадки и device.binding.changed
// (FORCE_REBOUND, прежняя A, текущая B, прежняя площадка,
// certificate_revoked = true). Неверная ожидаемая организация — 404 без
// изменений; та же организация — 422; целевая не принимает устройств —
// 409; предел устройств целевой исчерпан — 429.
func TestForceRebind_US702(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	device, a, b := e.tenants.A.DeviceIDs[0], e.tenants.A.ID, e.tenants.B.ID
	site := uuid.New()
	_, err := e.admin.Exec(ctx, `UPDATE devices.devices SET site_id = $2, room = 'Палата 4' WHERE device_id = $1`, device, site)
	require.NoError(t, err)

	_, err = e.devices.ForceRebindDevice(ctx, port.ForceRebindDeviceRequest{DeviceID: device, FromTenantID: b, ToTenantID: a,
		SupportOperator: "op-1"})
	assert.True(t, apperr.Is(err, apperr.NotFound), "ожидаемая организация не совпадает с текущей")
	_, err = e.devices.ForceRebindDevice(ctx, port.ForceRebindDeviceRequest{DeviceID: device, FromTenantID: a, ToTenantID: a,
		SupportOperator: "op-1"})
	assert.True(t, apperr.Is(err, apperr.Invalid))
	e.statuses.Store(b, tenantport.StatusPendingPayment)
	_, err = e.devices.ForceRebindDevice(ctx, port.ForceRebindDeviceRequest{DeviceID: device, FromTenantID: a, ToTenantID: b,
		SupportOperator: "op-1"})
	assert.True(t, apperr.Is(err, apperr.Conflict), "целевая организация не принимает устройств")
	e.statuses.Delete(b)

	resp, err := e.devices.ForceRebindDevice(ctx, port.ForceRebindDeviceRequest{DeviceID: device, FromTenantID: a, ToTenantID: b,
		SupportOperator: "op-1"})
	require.NoError(t, err)
	d := resp.Device
	assert.Equal(t, b, d.TenantID)
	assert.Equal(t, uuid.Nil, d.SiteID, "площадка прежнего владельца очищена")
	assert.Empty(t, d.Room)
	assert.Equal(t, int64(2), d.BindingGeneration)
	_, err = domain.ParseClaimCode(resp.NewClaimCode)
	require.NoError(t, err)
	var tenantStatus string
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT tenant_status FROM devices.devices WHERE device_id = $1`, device).Scan(&tenantStatus))
	assert.Equal(t, "TRIAL", tenantStatus, "копия статуса целевой организации")

	var payload []byte
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT payload FROM devices.outbox WHERE payload->>'change_kind' = 'FORCE_REBOUND' AND tenant_id = $1`, b).Scan(&payload))
	var ev port.DeviceBindingChanged
	require.NoError(t, json.Unmarshal(payload, &ev))
	assert.Equal(t, a, *ev.PreviousTenantID)
	assert.Equal(t, b, *ev.CurrentTenantID)
	assert.Equal(t, site, *ev.PreviousSiteID)
	assert.Nil(t, ev.CurrentSiteID)
	assert.True(t, ev.CertificateRevoked, "команда отзыва сертификатов прежней привязки (FR-17a)")
	assert.Equal(t, int64(2), ev.BindingGeneration)
	var orgSubject string
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT payload->'write'->'subject'->>'id' FROM devices.outbox
		WHERE kind = 'RELATION' AND relation_key = $1 ORDER BY seq DESC LIMIT 1`, relation.DeviceOrganizationKey(device)).Scan(&orgSubject))
	assert.Equal(t, b.String(), orgSubject, "отношение организации устройства — B")
	var siteOp string
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT op FROM devices.outbox
		WHERE kind = 'RELATION' AND relation_key = $1 ORDER BY seq DESC LIMIT 1`, relation.DeviceSiteKey(device)).Scan(&siteOp))
	assert.Equal(t, "DELETE", siteOp)

	// Предел устройств целевой организации (FR-15; предел пробного тарифа
	// мока — 5): у A остаётся одно свободное место — перепривязка обратно
	// проходит, следующая — 429.
	bound := func(tenant uuid.UUID) int {
		var n int
		require.NoError(t, e.admin.QueryRow(ctx, `SELECT count(*) FROM devices.devices WHERE tenant_id = $1 AND status = 'BOUND'`,
			tenant).Scan(&n))
		return n
	}
	for i := bound(a); i < 4; i++ {
		_, err := e.registry.Register(ctx, registry.RegisterRequest{TenantID: a, Serial: fmt.Sprintf("ALV-702-A-%d", i)})
		require.NoError(t, err)
	}
	_, err = e.devices.ForceRebindDevice(ctx, port.ForceRebindDeviceRequest{DeviceID: device, FromTenantID: b, ToTenantID: a,
		SupportOperator: "op-1"})
	require.NoError(t, err, "у A четыре устройства из пяти")
	extra, err := e.registry.Register(ctx, registry.RegisterRequest{TenantID: b, Serial: "ALV-702-B-X"})
	require.NoError(t, err)
	_, err = e.devices.ForceRebindDevice(ctx, port.ForceRebindDeviceRequest{DeviceID: extra.ID, FromTenantID: b, ToTenantID: a,
		SupportOperator: "op-1"})
	assert.True(t, apperr.Is(err, apperr.QuotaExceeded), "у A пять из пяти: %v", err)
}
