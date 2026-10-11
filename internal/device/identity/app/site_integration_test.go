//go:build integration

package app_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz/relation"
)

// siteEvents — события device.binding.changed устройства с видами смены
// площадки по порядку.
func siteEvents(t *testing.T, e *env, device uuid.UUID) []port.DeviceBindingChanged {
	t.Helper()
	rows, err := e.admin.Query(t.Context(), `
		SELECT payload FROM devices.outbox
		WHERE kind = 'DOMAIN_EVENT' AND payload->>'device_id' = $1 AND payload->>'change_kind' LIKE 'SITE_%'
		ORDER BY seq`, device.String())
	require.NoError(t, err)
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	require.NoError(t, err)
	out := make([]port.DeviceBindingChanged, 0, len(payloads))
	for _, p := range payloads {
		var ev port.DeviceBindingChanged
		require.NoError(t, json.Unmarshal(p, &ev))
		out = append(out, ev)
	}
	return out
}

// siteRelations — записи RELATION ключа площадки устройства: операция и
// площадка записи по порядку.
func siteRelations(t *testing.T, e *env, device uuid.UUID) []string {
	t.Helper()
	rows, err := e.admin.Query(t.Context(), `
		SELECT op || ':' || COALESCE(payload->'write'->'subject'->>'id', '-') FROM devices.outbox
		WHERE kind = 'RELATION' AND relation_key = $1 ORDER BY seq`, relation.DeviceSiteKey(device))
	require.NoError(t, err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return out
}

// FR-54, US-206 (уровень модуля): устройство закрепляется не более чем за
// одной площадкой — перенос заменяет прежнюю; в той же транзакции —
// отношение device:D#site вместо прежнего (одна запись с удалением и
// записью) и device.binding.changed SITE_ASSIGNED, затем SITE_CHANGED;
// та же площадка — без события; открепление — SITE_DETACHED и удаление
// отношения. Число закреплённых по площадкам — CountDevices.
func TestAssignDeviceToSite_FR54(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a := e.tenants.A
	device := a.DeviceIDs[0]
	s1, s2 := uuid.New(), uuid.New()
	e.sites.Store(s1, a.ID)
	e.sites.Store(s2, a.ID)

	resp, err := e.devices.AssignDeviceToSite(ctx, port.AssignDeviceToSiteRequest{TenantID: a.ID, DeviceID: device, SiteID: s1})
	require.NoError(t, err)
	assert.Equal(t, s1, resp.Device.SiteID)
	_, err = e.devices.AssignDeviceToSite(ctx, port.AssignDeviceToSiteRequest{TenantID: a.ID, DeviceID: device, SiteID: s1})
	require.NoError(t, err, "та же площадка — без изменений")
	_, err = e.devices.AssignDeviceToSite(ctx, port.AssignDeviceToSiteRequest{TenantID: a.ID, DeviceID: device, SiteID: s2})
	require.NoError(t, err)

	counts, err := e.devices.CountDevices(ctx, port.CountDevicesRequest{TenantID: a.ID, SiteIDs: []uuid.UUID{s1, s2}})
	require.NoError(t, err)
	assert.Equal(t, map[uuid.UUID]int32{s1: 0, s2: 1}, counts.SiteCounts, "не больше одной площадки")

	detached, err := e.devices.DetachDeviceFromSite(ctx, port.DetachDeviceFromSiteRequest{TenantID: a.ID, DeviceID: device})
	require.NoError(t, err)
	assert.Equal(t, uuid.Nil, detached.Device.SiteID)
	_, err = e.devices.DetachDeviceFromSite(ctx, port.DetachDeviceFromSiteRequest{TenantID: a.ID, DeviceID: device})
	require.NoError(t, err, "нераспределённое — без изменений")

	evs := siteEvents(t, e, device)
	require.Len(t, evs, 3)
	assert.Equal(t, port.BindingSiteAssigned, evs[0].ChangeKind)
	assert.Nil(t, evs[0].PreviousSiteID)
	assert.Equal(t, s1, *evs[0].CurrentSiteID)
	assert.Equal(t, port.BindingSiteChanged, evs[1].ChangeKind)
	assert.Equal(t, s1, *evs[1].PreviousSiteID)
	assert.Equal(t, s2, *evs[1].CurrentSiteID)
	assert.Equal(t, port.BindingSiteDetached, evs[2].ChangeKind)
	assert.Equal(t, s2, *evs[2].PreviousSiteID)
	assert.Nil(t, evs[2].CurrentSiteID)
	assert.Equal(t, a.ID, *evs[2].CurrentTenantID)
	assert.Equal(t, []string{"WRITE:" + s1.String(), "WRITE:" + s2.String(), "DELETE:-"}, siteRelations(t, e, device))
}

// Площадка проверяется у Tenant Management (GetSite): чужая,
// несуществующая и удаляемая — 422 /siteId; устройство чужой организации —
// 404 (FR-51), и ничего не меняется.
func TestAssignDeviceToSite_Rejections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a, b := e.tenants.A, e.tenants.B
	foreignSite := uuid.New()
	e.sites.Store(foreignSite, b.ID)

	_, err := e.devices.AssignDeviceToSite(ctx, port.AssignDeviceToSiteRequest{TenantID: a.ID, DeviceID: a.DeviceIDs[0],
		SiteID: foreignSite})
	require.True(t, apperr.Is(err, apperr.Invalid), "%v", err)
	assert.Equal(t, "/siteId", apperr.ViolationsOf(err)[0].Pointer)

	own := uuid.New()
	e.sites.Store(own, a.ID)
	_, err = e.devices.AssignDeviceToSite(ctx, port.AssignDeviceToSiteRequest{TenantID: a.ID, DeviceID: b.DeviceIDs[0], SiteID: own})
	assert.True(t, apperr.Is(err, apperr.NotFound), "устройство чужой организации: %v", err)
	_, err = e.devices.DetachDeviceFromSite(ctx, port.DetachDeviceFromSiteRequest{TenantID: a.ID, DeviceID: uuid.New()})
	assert.True(t, apperr.Is(err, apperr.NotFound))

	var site *uuid.UUID
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT site_id FROM devices.devices WHERE device_id = $1`, b.DeviceIDs[0]).Scan(&site))
	assert.Nil(t, site, "устройство tenant-B не закреплено")
}

// Привязка с площадкой (FR-54: закрепление сразу при привязке): площадка
// проверяется до попытки, устройство получает её в той же транзакции, в
// событии BOUND — current_site_id, отношения — организация и площадка.
func TestBindDevice_WithSite(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a := e.tenants.A
	site := uuid.New()
	e.sites.Store(site, a.ID)
	dev := importOne(t, e, "ALV-SITE-1")

	_, err := e.devices.BindDevice(ctx, port.BindDeviceRequest{TenantID: a.ID, SerialNumber: "ALV-SITE-1",
		ClaimCode: string(dev.Code), SiteID: uuid.New(), RequestedBy: uuid.New()})
	require.True(t, apperr.Is(err, apperr.Invalid), "неизвестная площадка — 422, а не попытка подбора кода: %v", err)

	resp, err := e.devices.BindDevice(ctx, port.BindDeviceRequest{TenantID: a.ID, SerialNumber: "ALV-SITE-1",
		ClaimCode: string(dev.Code), SiteID: site, RequestedBy: uuid.New()})
	require.NoError(t, err)
	assert.Equal(t, site, resp.Device.SiteID)

	var payload []byte
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT payload FROM devices.outbox WHERE kind = 'DOMAIN_EVENT' AND payload->>'device_id' = $1`,
		dev.DeviceID.String()).Scan(&payload))
	var ev port.DeviceBindingChanged
	require.NoError(t, json.Unmarshal(payload, &ev))
	assert.Equal(t, port.BindingBound, ev.ChangeKind)
	require.NotNil(t, ev.CurrentSiteID)
	assert.Equal(t, site, *ev.CurrentSiteID)
	assert.Equal(t, []string{"WRITE:" + site.String()}, siteRelations(t, e, dev.DeviceID))
}
