package httpin_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	runtimeport "alveola/internal/device/runtime/port"
	"alveola/internal/platform/authz"
)

// US-310, FR-16 (Gateway): состояние связи устройства — право
// device.view; ответ — схема DeviceStatus; устройство без сведений —
// unknown без lastSeenAt; чужое — 404, как несуществующее.
func TestGetDeviceStatus(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user, id, foreign := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	seen := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(id)).Return(authz.Placement{}, true, nil)
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(foreign)).Return(authz.Placement{}, false, nil)
	e.runtime.EXPECT().GetDeviceStatus(mock.Anything, runtimeport.GetDeviceStatusRequest{TenantID: tenant, DeviceID: id}).
		Return(runtimeport.GetDeviceStatusResponse{Connectivity: runtimeport.DeviceConnectivity{
			DeviceID: id, TenantID: tenant, State: runtimeport.StateOffline, Reason: runtimeport.ReasonHeartbeatTimeout,
			LastSeenAt: seen, ChangedAt: seen.Add(90 * time.Second), TimeoutSec: 85,
		}}, nil).Once()
	token := e.idp.Token(t, user, tenant)
	status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/devices/"+id.String()+"/status", token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"deviceId":"`+id.String()+`","status":"offline","reason":"heartbeatTimeout",
		"lastSeenAt":"2026-10-03T09:00:00Z"}`, string(body))

	f, _, fbody := e.get(t, "/api/v1/organizations/"+tenant.String()+"/devices/"+foreign.String()+"/status", token)
	m, _, mbody := e.get(t, "/api/v1/organizations/"+tenant.String()+"/devices/not-a-uuid/status", token)
	assert.Equal(t, http.StatusNotFound, f)
	assert.Equal(t, http.StatusNotFound, m)
	assert.Equal(t, problemOf(t, mbody), problemOf(t, fbody))
}

// Пакетное состояние (US-901): устройства — из реестра (все страницы),
// deviceIds сужает перечень, идентификатор не из организации в ответ не
// попадает; состояние — одним вызовом Device Runtime.
func TestGetDevicesStatus(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user := uuid.New(), uuid.New()
	d1, d2, d3, d4, stranger := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	e.devices.EXPECT().ListDevices(mock.Anything, deviceport.ListDevicesRequest{TenantID: tenant, Page: deviceport.PageRequest{Limit: 200}}).
		Return(deviceport.ListDevicesResponse{Devices: []deviceport.Device{{DeviceID: d1}, {DeviceID: d2}},
			Page: deviceport.PageResponse{NextCursor: "p2"}}, nil).Once()
	e.devices.EXPECT().ListDevices(mock.Anything, deviceport.ListDevicesRequest{TenantID: tenant,
		Page: deviceport.PageRequest{Cursor: "p2", Limit: 200}}).
		Return(deviceport.ListDevicesResponse{Devices: []deviceport.Device{{DeviceID: d3}, {DeviceID: d4}}}, nil).Once()
	e.runtime.EXPECT().BatchGetDeviceStatus(mock.Anything, runtimeport.BatchGetDeviceStatusRequest{TenantID: tenant,
		DeviceIDs: []uuid.UUID{d1, d3, d4}}).
		Return(runtimeport.BatchGetDeviceStatusResponse{Items: []runtimeport.DeviceConnectivity{
			{DeviceID: d1, TenantID: tenant, State: runtimeport.StateOnline, Reason: runtimeport.ReasonReconnect},
			{DeviceID: d3, TenantID: tenant, State: runtimeport.StateUnknown, Reason: runtimeport.ReasonUnknown},
			{DeviceID: d4, TenantID: tenant, State: runtimeport.StateOffline, Reason: runtimeport.ReasonNotReturnedAfterMaintenance},
		}}, nil).Once()
	status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/devices/status?deviceIds="+
		d1.String()+","+d3.String()+","+d4.String()+","+stranger.String(), e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"items":[{"deviceId":"`+d1.String()+`","status":"online","reason":"reconnect"},
		{"deviceId":"`+d3.String()+`","status":"unknown","reason":"unknown"},
		{"deviceId":"`+d4.String()+`","status":"offline","reason":"notReturnedAfterMaintenance"}]}`, string(body))
}

// Путь …/devices/status совпадает с шаблоном …/devices/{deviceId}:
// неподдерживаемый метод — 405 с методами самого пути, а не операция
// соседнего шаблона с deviceId «status».
func TestDevicesStatus_MethodNotAllowed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, user := uuid.New(), uuid.New()
	for _, m := range []string{http.MethodPatch, http.MethodDelete, http.MethodOptions} {
		status, h, _ := e.do(t, m, "/api/v1/organizations/"+tenant.String()+"/devices/status", e.idp.Token(t, user, tenant), "")
		assert.Equal(t, http.StatusMethodNotAllowed, status, m)
		assert.Equal(t, "GET, HEAD", h.Get("Allow"), m)
	}
}
