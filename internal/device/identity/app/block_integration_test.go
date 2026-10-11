//go:build integration

package app_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz/relation"
)

// R1.6.2 (T-18c): сертификат устройства отозван как скомпрометированный —
// устройство блокируется функцией devices.block: организация, площадка и
// помещение сняты, статус BLOCKED, номер привязки вырос; в той же
// транзакции — device.binding.changed (UNBOUND, certificate_revoked) от
// имени прежней организации и удаление отношений движка авторизации.
// Показания заблокированного не принимаются, привязать его нельзя ни
// прежним, ни каким-либо кодом. Повтор и блокировка от имени другой
// организации ничего не меняют.
func TestBlock_CompromisedDeviceLeavesOrganization(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	dev := importOne(t, e, "ALV-162-B")
	require.NoError(t, bindAs(t, e, e.tenants.A.ID, "ALV-162-B", string(dev.Code)))
	site := uuid.New()
	_, err := e.admin.Exec(ctx, `UPDATE devices.devices SET site_id = $1, room = 'Склад' WHERE device_id = $2`, site, dev.DeviceID)
	require.NoError(t, err)
	e.clock.Advance(1000)

	blocked, err := e.binding.Block(ctx, e.tenants.B.ID, dev.DeviceID, e.clock.Now())
	require.NoError(t, err)
	assert.False(t, blocked, "устройство другой организации не блокируется")

	blocked, err = e.binding.Block(ctx, e.tenants.A.ID, dev.DeviceID, e.clock.Now())
	require.NoError(t, err)
	assert.True(t, blocked)
	var (
		status     string
		tenant     *uuid.UUID
		room       *string
		generation int64
	)
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT status, tenant_id, room, binding_generation FROM devices.devices WHERE device_id = $1`, dev.DeviceID).
		Scan(&status, &tenant, &room, &generation))
	assert.Equal(t, "BLOCKED", status)
	assert.Nil(t, tenant, "заблокированное устройство без организации")
	assert.Nil(t, room)
	assert.Equal(t, int64(2), generation)

	var payload []byte
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT payload FROM devices.outbox WHERE payload->>'change_kind' = 'UNBOUND' AND payload->>'device_id' = $1`,
		dev.DeviceID.String()).Scan(&payload))
	var body map[string]any
	require.NoError(t, json.Unmarshal(payload, &body))
	assert.Equal(t, e.tenants.A.ID.String(), body["previous_tenant_id"])
	assert.Equal(t, site.String(), body["previous_site_id"])
	assert.Equal(t, true, body["certificate_revoked"])
	var ops []string
	rows, err := e.admin.Query(ctx, `SELECT op FROM devices.outbox WHERE kind = 'RELATION' AND relation_key = $1 ORDER BY seq`,
		relation.DeviceOrganizationKey(dev.DeviceID))
	require.NoError(t, err)
	for rows.Next() {
		var op string
		require.NoError(t, rows.Scan(&op))
		ops = append(ops, op)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{"WRITE", "DELETE"}, ops, "отношение организации удалено")

	r, err := e.devices.ResolveDevice(ctx, port.ResolveDeviceRequest{DeviceID: dev.DeviceID})
	require.NoError(t, err)
	assert.Equal(t, port.FailureDeviceBlocked, r.Failure, "показания заблокированного не принимаются")
	assert.True(t, apperr.Is(bindAs(t, e, e.tenants.A.ID, "ALV-162-B", string(dev.Code)), apperr.NotFound),
		"заблокированное не привязывается")

	blocked, err = e.binding.Block(ctx, e.tenants.A.ID, dev.DeviceID, e.clock.Now())
	require.NoError(t, err)
	assert.False(t, blocked, "повтор — без изменений")
	var events int
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT count(*) FROM devices.outbox WHERE payload->>'change_kind' = 'UNBOUND' AND payload->>'device_id' = $1`,
		dev.DeviceID.String()).Scan(&events))
	assert.Equal(t, 1, events, "повтор события не порождает")
}
