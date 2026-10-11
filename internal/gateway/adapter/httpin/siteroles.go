package httpin

import (
	"context"
	"errors"
	"strings"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"alveola/api"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

// ListSiteRoles — GET /organizations/{orgId}/sites/{siteId}/members: роли,
// выданные на площадку (FR-55; x-required-permission site.administer —
// Admin площадки видит, кому выданы роли на его площадке, но выдавать их
// не может, решение Р-5). Чужая и несуществующая площадка — 404.
func (s *Server) ListSiteRoles(ctx context.Context, req api.ListSiteRolesRequestObject) (api.ListSiteRolesResponseObject, error) {
	tc, siteID, err := s.authorizeSite(ctx, req.SiteId, authz.PermAdminister)
	if err != nil {
		return nil, err
	}
	p, err := page(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	resp, err := s.tenants.ListSiteRoles(ctx, tenantport.ListSiteRolesRequest{TenantID: tc.TenantID, SiteID: siteID, Page: p})
	if err != nil {
		return nil, err
	}
	out := api.SiteRoleGrantList{Items: make([]api.SiteRoleGrant, 0, len(resp.Grants)), NextCursor: nextCursor(resp.Page.NextCursor)}
	for _, g := range resp.Grants {
		out.Items = append(out.Items, siteRoleGrant(g))
	}
	return api.ListSiteRoles200JSONResponse(out), nil
}

// errOwnerOnSite — роль owner в теле выдачи роли на площадке: 400 с
// пояснением, как объявляет контракт (FR-60).
var errOwnerOnSite = errors.New("httpin: роль owner на площадку не назначается (FR-60)")

// GrantSiteRole — PUT /organizations/{orgId}/sites/{siteId}/members/{userId}:
// выдать участнику роль на площадке либо заменить прежнюю (FR-55, FR-56;
// US-207, US-208; x-required-permission organization.administer — только
// Owner и Admin организации, решение Р-5: роль площадки, включая Admin
// площадки, права выдавать роли не даёт). Роль owner — 400 (FR-60), иная
// неизвестная — 422; участника или площадки нет — 404.
func (s *Server) GrantSiteRole(ctx context.Context, req api.GrantSiteRoleRequestObject) (api.GrantSiteRoleResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermAdminister)
	if err != nil {
		return nil, err
	}
	siteID, err := parseID(req.SiteId)
	if err != nil {
		return nil, err
	}
	userID, err := parseID(req.UserId)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	if strings.EqualFold(string(req.Body.Role), string(api.RoleOwner)) {
		return nil, apperr.Explained(apperr.BadRequest, errOwnerOnSite,
			"Роль владельца назначается только на уровне организации.")
	}
	role, ok := parseSiteRole(req.Body.Role)
	if !ok {
		return nil, apperr.InvalidInput(apperr.Violation{Pointer: "/role", Detail: "неизвестная роль площадки", Code: "invalid-enum"})
	}
	resp, err := s.tenants.GrantSiteRole(ctx, tenantport.GrantSiteRoleRequest{
		TenantID: tc.TenantID, UserID: userID, SiteID: siteID, Role: role, GrantedByUserID: tc.UserID,
	})
	if err != nil {
		return nil, err
	}
	return api.GrantSiteRole200JSONResponse(siteRoleGrant(resp.Grant)), nil
}

// RevokeSiteRole — DELETE /organizations/{orgId}/sites/{siteId}/members/{userId}:
// отозвать роль участника на площадке (FR-55; x-required-permission
// organization.administer). Роли нет — 404.
func (s *Server) RevokeSiteRole(ctx context.Context, req api.RevokeSiteRoleRequestObject) (api.RevokeSiteRoleResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermAdminister)
	if err != nil {
		return nil, err
	}
	siteID, err := parseID(req.SiteId)
	if err != nil {
		return nil, err
	}
	userID, err := parseID(req.UserId)
	if err != nil {
		return nil, err
	}
	if _, err := s.tenants.RevokeSiteRole(ctx, tenantport.RevokeSiteRoleRequest{
		TenantID: tc.TenantID, UserID: userID, SiteID: siteID, RevokedByUserID: tc.UserID,
	}); err != nil {
		return nil, err
	}
	return api.RevokeSiteRole204Response{}, nil
}

// siteRole — роль площадки порта в перечне контракта (SiteRole).
var siteRole = map[tenantport.SiteRole]api.SiteRole{
	tenantport.SiteRoleAdmin:    api.SiteRoleAdmin,
	tenantport.SiteRoleOperator: api.SiteRoleOperator,
	tenantport.SiteRoleViewer:   api.SiteRoleViewer,
}

// parseSiteRole — роль площадки контракта в перечне порта.
func parseSiteRole(r api.SiteRole) (tenantport.SiteRole, bool) {
	for role, v := range siteRole {
		if v == r {
			return role, true
		}
	}
	return "", false
}

// siteRoleGrant — роль на площадке в типах контракта.
func siteRoleGrant(g tenantport.SiteRoleGrantInfo) api.SiteRoleGrant {
	site, by := g.SiteID.String(), g.GrantedByUserID.String()
	out := api.SiteRoleGrant{UserId: g.UserID.String(), SiteId: &site, Role: siteRole[g.Role], GrantedByUserId: &by,
		GrantedAt: g.GrantedAt}
	if g.Email != "" {
		email := openapi_types.Email(g.Email)
		out.Email = &email
	}
	return out
}
