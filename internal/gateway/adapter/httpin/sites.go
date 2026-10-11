package httpin

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"alveola/api"
	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/gateway/app/tenantctx"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

// ListSites — GET /organizations/{orgId}/sites (FR-53; x-required-permission
// organization.view). Область действия — authz.AccessibleSites: роль
// уровня организации видит все площадки, роль площадки — только свои
// (FR-10a; роли на площадках — R1.3.6). Перечень — по имени.
func (s *Server) ListSites(ctx context.Context, req api.ListSitesRequestObject) (api.ListSitesResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermView)
	if err != nil {
		return nil, err
	}
	p, err := page(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	scope, err := s.authz.AccessibleSites(ctx, authz.Subject{TenantID: tc.TenantID, UserID: tc.UserID}, authz.PermView)
	if err != nil {
		return nil, err
	}
	in := tenantport.ListSitesRequest{TenantID: tc.TenantID, Page: p}
	if !scope.OrgWide {
		in.SiteIDs = append([]uuid.UUID{}, scope.SiteIDs...)
	}
	resp, err := s.tenants.ListSites(ctx, in)
	if err != nil {
		return nil, err
	}
	out := api.SiteList{Items: make([]api.Site, 0, len(resp.Sites)), NextCursor: nextCursor(resp.Page.NextCursor)}
	for _, site := range resp.Sites {
		out.Items = append(out.Items, siteOf(site))
	}
	return api.ListSites200JSONResponse(out), nil
}

// CreateSite — POST /organizations/{orgId}/sites (FR-53; US-206;
// x-required-permission organization.administer). Имя занято — 409;
// исчерпан предел площадок тарифа — 429 quota-exceeded с полем quota
// (FR-11a); имя пусто или длинно — 422.
func (s *Server) CreateSite(ctx context.Context, req api.CreateSiteRequestObject) (api.CreateSiteResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermAdminister)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	in := tenantport.CreateSiteRequest{TenantID: tc.TenantID, Name: req.Body.Name, CreatedByUserID: tc.UserID}
	if req.Body.Description != nil {
		in.Description = *req.Body.Description
	}
	resp, err := s.tenants.CreateSite(ctx, in)
	if err != nil {
		return nil, err
	}
	location := BaseURL + "/organizations/" + tc.TenantID.String() + "/sites/" + resp.Site.SiteID.String()
	return api.CreateSite201JSONResponse{Body: siteOf(resp.Site), Headers: api.CreateSite201ResponseHeaders{Location: &location}}, nil
}

// GetSite — GET /organizations/{orgId}/sites/{siteId} (x-required-permission
// site.view): версия — заголовок ETag (If-Match updateSite). Чужая,
// несуществующая и удаляемая площадка — один ответ 404 (FR-51).
func (s *Server) GetSite(ctx context.Context, req api.GetSiteRequestObject) (api.GetSiteResponseObject, error) {
	tc, id, err := s.authorizeSite(ctx, req.SiteId, authz.PermView)
	if err != nil {
		return nil, err
	}
	resp, err := s.tenants.GetSite(ctx, tenantport.GetSiteRequest{TenantID: tc.TenantID, SiteID: id})
	if err != nil {
		return nil, err
	}
	etag := resp.Site.ETag
	return api.GetSite200JSONResponse{Body: siteOf(resp.Site), Headers: api.GetSite200ResponseHeaders{ETag: &etag}}, nil
}

// UpdateSite — PATCH /organizations/{orgId}/sites/{siteId}: переименование
// и описание (FR-53; x-required-permission site.administer). If-Match
// обязателен: без него — 428 (разбор параметров, paramError), версия не
// совпала — 412; описание не задано — не меняется.
func (s *Server) UpdateSite(ctx context.Context, req api.UpdateSiteRequestObject) (api.UpdateSiteResponseObject, error) {
	tc, id, err := s.authorizeSite(ctx, req.SiteId, authz.PermAdminister)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	resp, err := s.tenants.RenameSite(ctx, tenantport.RenameSiteRequest{
		TenantID: tc.TenantID, SiteID: id, Name: req.Body.Name, Description: req.Body.Description,
		ChangedByUserID: tc.UserID, IfMatch: req.Params.IfMatch,
	})
	if err != nil {
		return nil, err
	}
	etag := resp.Site.ETag
	return api.UpdateSite200JSONResponse{Body: siteOf(resp.Site), Headers: api.UpdateSite200ResponseHeaders{ETag: &etag}}, nil
}

// DeleteSite — DELETE /organizations/{orgId}/sites/{siteId} (FR-59;
// US-206; x-required-permission organization.administer). На площадку
// ссылаются устройства или правила площадки — 409 site-not-empty с
// перечнем blockingReferences; каскадного удаления нет.
func (s *Server) DeleteSite(ctx context.Context, req api.DeleteSiteRequestObject) (api.DeleteSiteResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermAdminister)
	if err != nil {
		return nil, err
	}
	id, err := parseID(req.SiteId)
	if err != nil {
		return nil, err
	}
	if _, err := s.tenants.DeleteSite(ctx, tenantport.DeleteSiteRequest{TenantID: tc.TenantID, SiteID: id,
		DeletedByUserID: tc.UserID}); err != nil {
		return nil, err
	}
	return api.DeleteSite204Response{}, nil
}

// AssignDeviceToSite — PUT /organizations/{orgId}/devices/{deviceId}/site
// (FR-54; US-206; x-required-permission device.manage). Сверх права на
// устройство — право site.administer на ЦЕЛЕВУЮ площадку: иначе
// администратор площадки A переносил бы устройства на площадку B, где
// прав не имеет, и раздавал бы к ним доступ сотрудникам B. Площадки нет
// или она не видна — 422 /siteId (значение тела, а не ресурс пути).
func (s *Server) AssignDeviceToSite(ctx context.Context, req api.AssignDeviceToSiteRequestObject) (api.AssignDeviceToSiteResponseObject, error) {
	tc, deviceID, err := s.authorizeDevice(ctx, req.DeviceId, authz.PermManage)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	siteID, err := uuid.Parse(req.Body.SiteId)
	if err != nil {
		return nil, errSiteNotFound
	}
	err = authz.Require(ctx, s.authz, authz.Subject{TenantID: tc.TenantID, UserID: tc.UserID}, authz.PermAdminister,
		authz.Site(siteID))
	if apperr.Is(err, apperr.NotFound) {
		return nil, errSiteNotFound
	}
	if err != nil {
		return nil, err
	}
	resp, err := s.devices.AssignDeviceToSite(ctx, deviceport.AssignDeviceToSiteRequest{
		TenantID: tc.TenantID, DeviceID: deviceID, SiteID: siteID, ChangedByUserID: tc.UserID,
	})
	if err != nil {
		return nil, err
	}
	return api.AssignDeviceToSite200JSONResponse(device(resp.Device)), nil
}

// errSiteNotFound — площадка тела запроса не найдена или не видна
// пользователю: 422 с полем /siteId, как у привязки с площадкой.
var errSiteNotFound = &apperr.Error{Kind: apperr.Invalid, Err: errors.New("httpin: площадка не найдена"),
	Violations: []apperr.Violation{{Pointer: "/siteId", Detail: "площадка не найдена", Code: "not-found"}}}

// DetachDeviceFromSite — DELETE /organizations/{orgId}/devices/{deviceId}/site
// (FR-54; x-required-permission device.manage): нераспределённое
// устройство доступно только ролям уровня организации (FR-10a).
func (s *Server) DetachDeviceFromSite(ctx context.Context, req api.DetachDeviceFromSiteRequestObject) (api.DetachDeviceFromSiteResponseObject, error) {
	tc, deviceID, err := s.authorizeDevice(ctx, req.DeviceId, authz.PermManage)
	if err != nil {
		return nil, err
	}
	resp, err := s.devices.DetachDeviceFromSite(ctx, deviceport.DetachDeviceFromSiteRequest{
		TenantID: tc.TenantID, DeviceID: deviceID, ChangedByUserID: tc.UserID,
	})
	if err != nil {
		return nil, err
	}
	return api.DetachDeviceFromSite200JSONResponse(device(resp.Device)), nil
}

// authorizeSite — контекст организации и право p на площадку пути
// (x-required-permission site.*). Неразбираемый идентификатор — 404, как и
// чужая площадка (FR-51).
func (s *Server) authorizeSite(ctx context.Context, raw string, p authz.Permission) (tenantctx.Context, uuid.UUID, error) {
	tc, err := tenantctx.Require(ctx)
	if err != nil {
		return tenantctx.Context{}, uuid.Nil, err
	}
	id, err := parseID(raw)
	if err != nil {
		return tenantctx.Context{}, uuid.Nil, err
	}
	if err := authz.Require(ctx, s.authz, authz.Subject{TenantID: tc.TenantID, UserID: tc.UserID}, p, authz.Site(id)); err != nil {
		return tenantctx.Context{}, uuid.Nil, err
	}
	return tc, id, nil
}

// siteOf — площадка в типах контракта.
func siteOf(s tenantport.SiteInfo) api.Site {
	created := s.CreatedAt
	out := api.Site{SiteId: s.SiteID.String(), Name: s.Name, DeviceCount: int(s.DeviceCount), CreatedAt: &created}
	if s.Description != "" {
		d := s.Description
		out.Description = &d
	}
	return out
}
