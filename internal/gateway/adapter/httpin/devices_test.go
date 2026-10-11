package httpin_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	runtimeport "alveola/internal/device/runtime/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
)

// US-302 (Gateway): привязка от владельца — 201, Location устройства,
// организация и пользователь (измерение ограничения попыток, R0.5.3) —
// из токена, серийный номер, код и помещение — из тела;
// устройство в форме Device контракта (нераспределено: siteId null).
func TestBindDevice_Created(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user, id := uuid.New(), uuid.New(), uuid.New()
	bound := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	e.devices.EXPECT().BindDevice(mock.Anything, deviceport.BindDeviceRequest{
		TenantID: tenant, SerialNumber: "ALV-0001", ClaimCode: "ABCDE-FGHJK", Room: "Кабинет 312", RequestedBy: user,
	}).Return(deviceport.BindDeviceResponse{Device: deviceport.Device{
		DeviceID: id, TenantID: tenant, SerialNumber: "ALV-0001", Room: "Кабинет 312", Status: deviceport.DeviceStatusBound,
		BindingGeneration: 1, RequestedTelemetryIntervalSec: 30, BoundAt: bound,
	}}, nil).Once()

	status, h, body := e.do(t, http.MethodPost, "/api/v1/organizations/"+tenant.String()+"/devices", e.idp.Token(t, user, tenant),
		`{"serialNumber":"ALV-0001","claimCode":"ABCDE-FGHJK","room":"Кабинет 312"}`)
	require.Equal(t, http.StatusCreated, status, string(body))
	assert.Equal(t, "/api/v1/organizations/"+tenant.String()+"/devices/"+id.String(), h.Get("Location"))
	assert.JSONEq(t, `{"deviceId":"`+id.String()+`","serialNumber":"ALV-0001","siteId":null,"room":"Кабинет 312",
		"status":"bound","requestedTelemetryIntervalSec":30,"bindingGeneration":1,"boundAt":"2026-10-03T09:00:00Z"}`, string(body))
}

// Отказ привязки (неверный код, несуществующее и чужое устройство —
// одна ошибка порта) неотличим и от несуществующей карточки устройства:
// тот же type, title, status и detail (FR-51).
func TestBindDevice_RejectedIsPlainNotFound(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user := uuid.New(), uuid.New()
	e.devices.EXPECT().BindDevice(mock.Anything, mock.Anything).
		Return(deviceport.BindDeviceResponse{}, apperr.Wrap(apperr.NotFound,
			errors.New("device: устройство с таким серийным номером и кодом привязки не найдено"))).Once()
	missing := uuid.New()
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(missing)).Return(authz.Placement{}, false, nil).Once()

	token := e.idp.Token(t, user, tenant)
	status, h, body := e.do(t, http.MethodPost, "/api/v1/organizations/"+tenant.String()+"/devices", token,
		`{"serialNumber":"ALV-0001","claimCode":"ABCDE-FGHJK"}`)
	require.Equal(t, http.StatusNotFound, status, string(body))
	assert.Empty(t, h.Get("Retry-After"), "у 404 нет признаков существования")
	nf, _, nbody := e.get(t, "/api/v1/organizations/"+tenant.String()+"/devices/"+missing.String(), token)
	require.Equal(t, http.StatusNotFound, nf)
	assert.Equal(t, problemOf(t, nbody), problemOf(t, body))
	assert.Equal(t, "https://api.alveola.ru/problems/not-found", problemOf(t, body)["type"])
}

// TC-FR15-01 (Gateway): исчерпанный предел устройств — 429
// quota-exceeded с полем quota, а не 409.
func TestBindDevice_QuotaExceeded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user := uuid.New(), uuid.New()
	e.devices.EXPECT().BindDevice(mock.Anything, mock.Anything).Return(deviceport.BindDeviceResponse{},
		apperr.OverQuota(apperr.Quota{Resource: "devices", Current: 5, Limit: 5}, errors.New("x"),
			"Достигнут предел тарифа по числу устройств: занято 5 из 5.")).Once()
	status, h, body := e.do(t, http.MethodPost, "/api/v1/organizations/"+tenant.String()+"/devices", e.idp.Token(t, user, tenant),
		`{"serialNumber":"ALV-0006","claimCode":"ABCDE-FGHJK"}`)
	require.Equal(t, http.StatusTooManyRequests, status, string(body))
	assert.Empty(t, h.Get("Retry-After"), "ожидание не поможет — заголовка нет")
	p := problemOf(t, body)
	assert.Equal(t, "https://api.alveola.ru/problems/quota-exceeded", p["type"])
	assert.Equal(t, map[string]any{"resource": "devices", "current": float64(5), "limit": float64(5)}, p["quota"])
}

// Привязка — право organization.administer: наблюдатель получает 403, и
// порт не вызывается; без тела — 400.
func TestBindDevice_ForbiddenAndBadRequest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user := uuid.New(), uuid.New()
	token := e.idp.Token(t, user, tenant)
	status, _, body := e.do(t, http.MethodPost, "/api/v1/organizations/"+tenant.String()+"/devices", token,
		`{"serialNumber":"ALV-0001","claimCode":"ABCDE-FGHJK"}`)
	require.Equal(t, http.StatusForbidden, status, string(body))

	e2 := newEnv(t)
	e2.owner()
	status, _, body = e2.do(t, http.MethodPost, "/api/v1/organizations/"+tenant.String()+"/devices",
		e2.idp.Token(t, user, tenant), `{"serialNumber":`)
	assert.Equal(t, http.StatusBadRequest, status, string(body))
}

// Карточка: право device.view вычисляется по принадлежности устройства
// (источник — Device Identity). Устройство чужой организации,
// несуществующее и неразбираемый идентификатор — один ответ 404.
func TestGetDevice_ForeignIsNotFound(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user, own, foreign := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(own)).Return(authz.Placement{}, true, nil).Once()
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(foreign)).Return(authz.Placement{}, false, nil).Once()
	e.devices.EXPECT().GetDevice(mock.Anything, deviceport.GetDeviceRequest{DeviceID: own, TenantID: tenant}).
		Return(deviceport.GetDeviceResponse{Device: deviceport.Device{DeviceID: own, TenantID: tenant, SerialNumber: "ALV-1",
			Status: deviceport.DeviceStatusBound, BindingGeneration: 2, RequestedTelemetryIntervalSec: 30}}, nil).Once()
	// Состояние подключения карточки (R1.3.8, G4-17).
	e.runtime.EXPECT().BatchGetDeviceStatus(mock.Anything, runtimeport.BatchGetDeviceStatusRequest{TenantID: tenant,
		DeviceIDs: []uuid.UUID{own}}).Return(runtimeport.BatchGetDeviceStatusResponse{Items: []runtimeport.DeviceConnectivity{
		{DeviceID: own, TenantID: tenant, State: runtimeport.StateOnline}}}, nil).Once()

	token := e.idp.Token(t, user, tenant)
	status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/devices/"+own.String(), token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), `"bindingGeneration":2`)
	assert.Contains(t, string(body), `"connectivity":{"deviceId":"`+own.String()+`","status":"online"}`)

	f, _, fbody := e.get(t, "/api/v1/organizations/"+tenant.String()+"/devices/"+foreign.String(), token)
	g, _, gbody := e.get(t, "/api/v1/organizations/"+tenant.String()+"/devices/not-a-uuid", token)
	assert.Equal(t, http.StatusNotFound, f)
	assert.Equal(t, http.StatusNotFound, g)
	assert.Equal(t, problemOf(t, fbody), problemOf(t, gbody))
}

// Перечень: страница и фильтр площадок передаются порту, курсор
// следующей страницы — в nextCursor; limit вне 1…200 — 400. Состояние
// подключения — одним пакетным вызовом на страницу (R1.3.8): устройство,
// о котором Device Runtime не сообщил, — unknown.
func TestListDevices_Page(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user, site, id := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	e.devices.EXPECT().ListDevices(mock.Anything, deviceport.ListDevicesRequest{
		TenantID: tenant, SiteFilter: deviceport.SiteFilter{SiteIDs: []uuid.UUID{site}, IncludeUnassigned: true},
		Page: deviceport.PageRequest{Cursor: "c1", Limit: 10},
	}).Return(deviceport.ListDevicesResponse{
		Devices: []deviceport.Device{{DeviceID: id, TenantID: tenant, SiteID: site, SerialNumber: "ALV-2",
			Status: deviceport.DeviceStatusBound, BindingGeneration: 1, RequestedTelemetryIntervalSec: 30}},
		Page: deviceport.PageResponse{NextCursor: "c2"},
	}, nil).Once()
	e.runtime.EXPECT().BatchGetDeviceStatus(mock.Anything, runtimeport.BatchGetDeviceStatusRequest{TenantID: tenant,
		DeviceIDs: []uuid.UUID{id}}).Return(runtimeport.BatchGetDeviceStatusResponse{}, nil).Once()
	token := e.idp.Token(t, user, tenant)
	status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/devices?cursor=c1&limit=10&includeUnassigned=true&siteIds="+
		site.String(), token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"items":[{"deviceId":"`+id.String()+`","serialNumber":"ALV-2","siteId":"`+site.String()+`",
		"status":"bound","requestedTelemetryIntervalSec":30,"bindingGeneration":1,
		"connectivity":{"deviceId":"`+id.String()+`","status":"unknown"}}],"nextCursor":"c2"}`, string(body))

	status, _, _ = e.get(t, "/api/v1/organizations/"+tenant.String()+"/devices?limit=500", token)
	assert.Equal(t, http.StatusBadRequest, status)
}

// US-306 (Gateway): отвязка — право device.manage на устройство; ответ
// 200 — устройство после отвязки и новый код привязки. Наблюдатель — 403,
// чужое устройство — 404, как несуществующее.
func TestUnbindDevice(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user, id, foreign := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(id)).Return(authz.Placement{}, true, nil).Once()
	// Чужое: право manage не вычислено — Require проверяет и view (403 или
	// 404), поэтому источник спрашивают дважды.
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(foreign)).Return(authz.Placement{}, false, nil).Twice()
	e.devices.EXPECT().UnbindDevice(mock.Anything, deviceport.UnbindDeviceRequest{DeviceID: id, TenantID: tenant, RequestedBy: user}).
		Return(deviceport.UnbindDeviceResponse{Device: deviceport.Device{DeviceID: id, SerialNumber: "ALV-1",
			Status: deviceport.DeviceStatusUnbound, BindingGeneration: 2, RequestedTelemetryIntervalSec: 30},
			NewClaimCode: "ABCDE-FGHJK"}, nil).Once()
	token := e.idp.Token(t, user, tenant)
	status, _, body := e.do(t, http.MethodDelete, "/api/v1/organizations/"+tenant.String()+"/devices/"+id.String(), token, "")
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"claimCode":"ABCDE-FGHJK","device":{"deviceId":"`+id.String()+`","serialNumber":"ALV-1",
		"siteId":null,"status":"unbound","requestedTelemetryIntervalSec":30,"bindingGeneration":2}}`, string(body))

	f, _, fbody := e.do(t, http.MethodDelete, "/api/v1/organizations/"+tenant.String()+"/devices/"+foreign.String(), token, "")
	g, _, gbody := e.do(t, http.MethodDelete, "/api/v1/organizations/"+tenant.String()+"/devices/x", token, "")
	assert.Equal(t, http.StatusNotFound, f)
	assert.Equal(t, http.StatusNotFound, g)
	assert.Equal(t, problemOf(t, gbody), problemOf(t, fbody))

	v := newEnv(t)
	v.role(authz.OrgViewer)
	v.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(id)).Return(authz.Placement{}, true, nil)
	status, _, _ = v.do(t, http.MethodDelete, "/api/v1/organizations/"+tenant.String()+"/devices/"+id.String(), v.idp.Token(t, user, tenant), "")
	assert.Equal(t, http.StatusForbidden, status, "наблюдатель отвязывать не может")
}
