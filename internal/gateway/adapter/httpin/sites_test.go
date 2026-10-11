package httpin_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

// patchWith — PATCH с телом и необязательным If-Match (пусто — без
// заголовка).
func (e *env) patchWith(t *testing.T, path, token, ifMatch, body string) (int, http.Header, []byte) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPatch, e.srv.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", uuid.NewString())
	if ifMatch != "" {
		r.Header.Set("If-Match", ifMatch)
	}
	resp, err := http.DefaultClient.Do(r)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	out, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, out
}

// siteFound — площадка (любая) принадлежит организации запроса.
func (e *env) siteFound() {
	e.located.EXPECT().Locate(mock.Anything, mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, _ uuid.UUID, r authz.Resource) (authz.Placement, bool, error) {
			return authz.Placement{SiteID: uuid.MustParse(r.ID)}, true, nil
		}).Maybe()
}

// US-206 (Gateway): создание — 201 с Location, карточка — версия в ETag,
// изменение с If-Match — 200 с новой версией; без If-Match — 428
// precondition-required (05-api-contracts-overview.md, раздел 2.10;
// G5-16), и порт не вызывается.
func TestSites_CreateGetUpdate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	e.siteFound()
	tenant, user, site := uuid.New(), uuid.New(), uuid.New()
	token := e.idp.Token(t, user, tenant)
	created := time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC)
	info := func(name string, etag string) tenantport.SiteInfo {
		return tenantport.SiteInfo{SiteID: site, TenantID: tenant, Name: name, DeviceCount: 2, CreatedAt: created, ETag: etag}
	}
	e.tenants.EXPECT().CreateSite(mock.Anything, tenantport.CreateSiteRequest{TenantID: tenant, Name: "Корпус А",
		Description: "Главный", CreatedByUserID: user}).Return(tenantport.CreateSiteResponse{Site: info("Корпус А", `"v1"`)}, nil).Once()
	e.tenants.EXPECT().GetSite(mock.Anything, tenantport.GetSiteRequest{TenantID: tenant, SiteID: site}).
		Return(tenantport.GetSiteResponse{Site: info("Корпус А", `"v1"`)}, nil).Once()
	e.tenants.EXPECT().RenameSite(mock.Anything, mock.MatchedBy(func(r tenantport.RenameSiteRequest) bool {
		return r.SiteID == site && r.Name == "Корпус Б" && r.IfMatch == `"v1"` && r.Description == nil && r.ChangedByUserID == user
	})).Return(tenantport.RenameSiteResponse{Site: info("Корпус Б", `"v2"`)}, nil).Once()

	base := "/api/v1/organizations/" + tenant.String() + "/sites"
	status, h, body := e.do(t, http.MethodPost, base, token, `{"name":"Корпус А","description":"Главный"}`)
	require.Equal(t, http.StatusCreated, status, string(body))
	assert.Equal(t, base+"/"+site.String(), h.Get("Location"))
	assert.JSONEq(t, `{"siteId":"`+site.String()+`","name":"Корпус А","deviceCount":2,"createdAt":"2026-10-04T09:00:00Z"}`, string(body))

	status, h, body = e.get(t, base+"/"+site.String(), token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Equal(t, `"v1"`, h.Get("ETag"))

	status, h, body = e.patchWith(t, base+"/"+site.String(), token, `"v1"`, `{"name":"Корпус Б"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Equal(t, `"v2"`, h.Get("ETag"))

	status, _, body = e.patchWith(t, base+"/"+site.String(), token, "", `{"name":"Корпус В"}`)
	require.Equal(t, http.StatusPreconditionRequired, status, string(body))
	assert.Equal(t, "https://api.alveola.ru/problems/precondition-required", problemOf(t, body)["type"])
}

// Изменение правила без If-Match — тоже 428 (общее отображение в Gateway).
func TestUpdateRule_WithoutIfMatchIs428(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant := uuid.New()
	status, _, body := e.patchWith(t, "/api/v1/organizations/"+tenant.String()+"/rules/"+uuid.NewString(),
		e.idp.Token(t, uuid.New(), tenant), "", `{"value":1}`)
	require.Equal(t, http.StatusPreconditionRequired, status, string(body))
}

// FR-59 (Gateway): удаление площадки со ссылками — 409 site-not-empty с
// перечнем blockingReferences; без ссылок — 204. Права: Operator
// организации площадку видит (403), удалять не может.
func TestDeleteSite_Conflict(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, site, dev := uuid.New(), uuid.New(), uuid.New()
	e.tenants.EXPECT().DeleteSite(mock.Anything, mock.MatchedBy(func(r tenantport.DeleteSiteRequest) bool { return r.SiteID == site })).
		Return(tenantport.DeleteSiteResponse{}, apperr.Blocked([]apperr.Reference{{Type: "device", ID: dev.String()}},
			errors.New("ссылки"), "На площадку ссылаются устройства или правила.")).Once()
	e.tenants.EXPECT().DeleteSite(mock.Anything, mock.Anything).Return(tenantport.DeleteSiteResponse{Deleted: true}, nil).Once()

	path := "/api/v1/organizations/" + tenant.String() + "/sites/" + site.String()
	token := e.idp.Token(t, uuid.New(), tenant)
	status, _, body := e.do(t, http.MethodDelete, path, token, "")
	require.Equal(t, http.StatusConflict, status, string(body))
	p := problemOf(t, body)
	assert.Equal(t, "https://api.alveola.ru/problems/site-not-empty", p["type"])
	assert.Equal(t, []any{map[string]any{"resourceType": "device", "resourceId": dev.String()}}, p["blockingReferences"])

	status, _, body = e.do(t, http.MethodDelete, path, token, "")
	assert.Equal(t, http.StatusNoContent, status, string(body))

	op := newEnv(t)
	op.role(authz.OrgOperator)
	status, _, _ = op.do(t, http.MethodDelete, path, op.idp.Token(t, uuid.New(), tenant), "")
	assert.Equal(t, http.StatusForbidden, status)
}

// FR-54 (Gateway): закрепление — право device.manage на устройство и
// site.administer на целевую площадку; площадки нет или она не видна —
// 422 /siteId; открепление — 200 с устройством без площадки.
func TestAssignDeviceToSite_Gateway(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, dev, site, missing := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Site(missing)).Return(authz.Placement{}, false, nil).Maybe()
	e.located.EXPECT().Locate(mock.Anything, tenant, mock.Anything).RunAndReturn(
		func(_ context.Context, _ uuid.UUID, r authz.Resource) (authz.Placement, bool, error) {
			if r.Type == authz.ResourceSite {
				return authz.Placement{SiteID: site}, true, nil
			}
			return authz.Placement{}, true, nil
		}).Maybe()
	e.devices.EXPECT().AssignDeviceToSite(mock.Anything, mock.MatchedBy(func(r deviceport.AssignDeviceToSiteRequest) bool {
		return r.DeviceID == dev && r.SiteID == site && r.TenantID == tenant
	})).Return(deviceport.AssignDeviceToSiteResponse{Device: deviceport.Device{DeviceID: dev, SiteID: site,
		Status: deviceport.DeviceStatusBound}}, nil).Once()
	e.devices.EXPECT().DetachDeviceFromSite(mock.Anything, mock.Anything).
		Return(deviceport.DetachDeviceFromSiteResponse{Device: deviceport.Device{DeviceID: dev, Status: deviceport.DeviceStatusBound}}, nil).Once()

	path := "/api/v1/organizations/" + tenant.String() + "/devices/" + dev.String() + "/site"
	token := e.idp.Token(t, uuid.New(), tenant)
	status, _, body := e.do(t, http.MethodPut, path, token, `{"siteId":"`+site.String()+`"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), `"siteId":"`+site.String()+`"`)

	for _, bad := range []string{missing.String(), "not-a-uuid"} {
		status, _, body = e.do(t, http.MethodPut, path, token, `{"siteId":"`+bad+`"}`)
		require.Equal(t, http.StatusUnprocessableEntity, status, string(body))
		assert.Contains(t, string(body), `"/siteId"`)
	}

	status, _, body = e.do(t, http.MethodDelete, path, token, "")
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), `"siteId":null`, "нераспределённое — площадки нет")
}
