package grpcin

import (
	"context"

	"github.com/google/uuid"

	v1 "alveola/gen/alveola/tenant/v1"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/grpcx"
	"alveola/internal/tenant/port"
)

// CreateSite — RPC.
func (s *Server) CreateSite(ctx context.Context, in *v1.CreateSiteRequest) (*v1.CreateSiteResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.CreateSiteRequest) (port.CreateSiteRequest, error) {
		out := port.CreateSiteRequest{Name: in.GetName(), Description: in.GetDescription()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetCreatedByUserId(), Into: &out.CreatedByUserID})
		return out, err
	}, func(r port.CreateSiteRequest) uuid.UUID { return r.TenantID }, s.tenants.CreateSite,
		func(r port.CreateSiteResponse) *v1.CreateSiteResponse {
			return &v1.CreateSiteResponse{Site: EncSite(&r.Site)}
		})
}

// RenameSite — RPC.
func (s *Server) RenameSite(ctx context.Context, in *v1.RenameSiteRequest) (*v1.RenameSiteResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.RenameSiteRequest) (port.RenameSiteRequest, error) {
		out := port.RenameSiteRequest{Name: in.GetName(), Description: in.Description, IfMatch: in.GetIfMatch()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetSiteId(), Into: &out.SiteID},
			grpcx.IDField{Value: in.GetChangedByUserId(), Into: &out.ChangedByUserID})
		return out, err
	}, func(r port.RenameSiteRequest) uuid.UUID { return r.TenantID }, s.tenants.RenameSite,
		func(r port.RenameSiteResponse) *v1.RenameSiteResponse {
			return &v1.RenameSiteResponse{Site: EncSite(&r.Site)}
		})
}

// ListSites — RPC. Область действия — перечнем площадок (site_scope):
// for_user_id модуль не разрешает (решение о доступе — у движка,
// NFR-SEC-7), и запрос с ним отвергается, а не расширяется до всех
// площадок организации.
func (s *Server) ListSites(ctx context.Context, in *v1.ListSitesRequest) (*v1.ListSitesResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.ListSitesRequest) (port.ListSitesRequest, error) {
		out := port.ListSitesRequest{Page: port.PageRequest{Cursor: in.GetCursor(), Limit: in.GetLimit()}}
		if in.GetForUserId() != "" {
			return out, apperr.New(apperr.BadRequest, "for_user_id не поддерживается: область действия передаётся site_scope")
		}
		if err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID}); err != nil {
			return out, err
		}
		if scope := in.GetSiteScope(); scope != nil {
			out.SiteIDs = make([]uuid.UUID, 0, len(scope.GetSiteIds()))
			for _, v := range scope.GetSiteIds() {
				id, err := grpcx.ParseID(v)
				if err != nil {
					return out, err
				}
				out.SiteIDs = append(out.SiteIDs, id)
			}
		}
		return out, nil
	}, func(r port.ListSitesRequest) uuid.UUID { return r.TenantID }, s.tenants.ListSites,
		func(r port.ListSitesResponse) *v1.ListSitesResponse {
			page := &v1.SitePage{Sites: make([]*v1.Site, 0, len(r.Sites)), NextCursor: r.Page.NextCursor}
			for i := range r.Sites {
				page.Sites = append(page.Sites, EncSite(&r.Sites[i]))
			}
			return &v1.ListSitesResponse{Result: page}
		})
}

// GetSite — RPC: проверка площадки при записи ссылки на неё (сервис
// devices, R2.5.5). Число устройств площадки — из проекции модуля, без
// обратного вызова Device Identity.
func (s *Server) GetSite(ctx context.Context, in *v1.GetSiteRequest) (*v1.GetSiteResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.GetSiteRequest) (port.GetSiteRequest, error) {
		var out port.GetSiteRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetSiteId(), Into: &out.SiteID})
		return out, err
	}, func(r port.GetSiteRequest) uuid.UUID { return r.TenantID }, s.tenants.GetSite,
		func(r port.GetSiteResponse) *v1.GetSiteResponse {
			return &v1.GetSiteResponse{Site: EncSite(&r.Site)}
		})
}

// DeleteSite — RPC. Удерживающие ресурсы при отказе — в ошибке
// (apperr.ReferencesOf переносит grpcx), а не в blocking_references
// ответа: ответа при отказе нет.
func (s *Server) DeleteSite(ctx context.Context, in *v1.DeleteSiteRequest) (*v1.DeleteSiteResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.DeleteSiteRequest) (port.DeleteSiteRequest, error) {
		var out port.DeleteSiteRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetSiteId(), Into: &out.SiteID},
			grpcx.IDField{Value: in.GetDeletedByUserId(), Into: &out.DeletedByUserID})
		return out, err
	}, func(r port.DeleteSiteRequest) uuid.UUID { return r.TenantID }, s.tenants.DeleteSite,
		func(r port.DeleteSiteResponse) *v1.DeleteSiteResponse {
			return &v1.DeleteSiteResponse{Deleted: r.Deleted}
		})
}

// GrantSiteRole — RPC.
func (s *Server) GrantSiteRole(ctx context.Context, in *v1.GrantSiteRoleRequest) (*v1.GrantSiteRoleResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.GrantSiteRoleRequest) (port.GrantSiteRoleRequest, error) {
		out := port.GrantSiteRoleRequest{Role: SiteRoles.Port(in.GetRole())}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID},
			grpcx.IDField{Value: in.GetSiteId(), Into: &out.SiteID},
			grpcx.IDField{Value: in.GetGrantedByUserId(), Into: &out.GrantedByUserID})
		return out, err
	}, func(r port.GrantSiteRoleRequest) uuid.UUID { return r.TenantID }, s.tenants.GrantSiteRole,
		func(r port.GrantSiteRoleResponse) *v1.GrantSiteRoleResponse {
			return &v1.GrantSiteRoleResponse{Grant: EncGrant(&r.Grant)}
		})
}

// RevokeSiteRole — RPC.
func (s *Server) RevokeSiteRole(ctx context.Context, in *v1.RevokeSiteRoleRequest) (*v1.RevokeSiteRoleResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.RevokeSiteRoleRequest) (port.RevokeSiteRoleRequest, error) {
		var out port.RevokeSiteRoleRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID},
			grpcx.IDField{Value: in.GetSiteId(), Into: &out.SiteID},
			grpcx.IDField{Value: in.GetRevokedByUserId(), Into: &out.RevokedByUserID})
		return out, err
	}, func(r port.RevokeSiteRoleRequest) uuid.UUID { return r.TenantID }, s.tenants.RevokeSiteRole,
		func(r port.RevokeSiteRoleResponse) *v1.RevokeSiteRoleResponse {
			return &v1.RevokeSiteRoleResponse{Revoked: r.Revoked}
		})
}

// ListSiteRoles — RPC.
func (s *Server) ListSiteRoles(ctx context.Context, in *v1.ListSiteRolesRequest) (*v1.ListSiteRolesResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.ListSiteRolesRequest) (port.ListSiteRolesRequest, error) {
		out := port.ListSiteRolesRequest{Page: decPage(in.GetPage())}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID},
			grpcx.IDField{Value: in.GetSiteId(), Into: &out.SiteID})
		return out, err
	}, func(r port.ListSiteRolesRequest) uuid.UUID { return r.TenantID }, s.tenants.ListSiteRoles,
		func(r port.ListSiteRolesResponse) *v1.ListSiteRolesResponse {
			list := &v1.SiteRoleGrantList{Grants: make([]*v1.SiteRoleGrant, 0, len(r.Grants)), Page: encPageResponse(r.Page)}
			for i := range r.Grants {
				list.Grants = append(list.Grants, EncGrant(&r.Grants[i]))
			}
			return &v1.ListSiteRolesResponse{Result: list}
		})
}

// EncSite — площадка в контракте (общая с клиентом).
func EncSite(st *port.SiteInfo) *v1.Site {
	return &v1.Site{SiteId: grpcx.IDString(st.SiteID), TenantId: grpcx.IDString(st.TenantID), Name: st.Name,
		Description: st.Description, DeviceCount: st.DeviceCount, CreatedAt: grpcx.Timestamp(st.CreatedAt), Etag: st.ETag}
}

// DecSite — площадка в типах порта (общая с клиентом).
func DecSite(st *v1.Site) (port.SiteInfo, error) {
	out := port.SiteInfo{Name: st.GetName(), Description: st.GetDescription(), DeviceCount: st.GetDeviceCount(),
		CreatedAt: grpcx.Time(st.GetCreatedAt()), ETag: st.GetEtag()}
	err := RespIDs(grpcx.IDField{Value: st.GetSiteId(), Into: &out.SiteID},
		grpcx.IDField{Value: st.GetTenantId(), Into: &out.TenantID})
	return out, err
}

// EncGrant — роль на площадке в контракте (общая с клиентом).
func EncGrant(g *port.SiteRoleGrantInfo) *v1.SiteRoleGrant {
	return &v1.SiteRoleGrant{GrantId: grpcx.IDString(g.GrantID), TenantId: grpcx.IDString(g.TenantID),
		UserId: grpcx.IDString(g.UserID), SiteId: grpcx.IDString(g.SiteID), Role: SiteRoles.Wire(g.Role),
		GrantedByUserId: grpcx.IDString(g.GrantedByUserID), GrantedAt: grpcx.Timestamp(g.GrantedAt), Email: g.Email}
}

// DecGrant — роль на площадке в типах порта (общая с клиентом).
func DecGrant(g *v1.SiteRoleGrant) (port.SiteRoleGrantInfo, error) {
	out := port.SiteRoleGrantInfo{Role: SiteRoles.Port(g.GetRole()), GrantedAt: grpcx.Time(g.GetGrantedAt()),
		Email: g.GetEmail()}
	err := RespIDs(grpcx.IDField{Value: g.GetGrantId(), Into: &out.GrantID},
		grpcx.IDField{Value: g.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: g.GetUserId(), Into: &out.UserID},
		grpcx.IDField{Value: g.GetSiteId(), Into: &out.SiteID},
		grpcx.IDField{Value: g.GetGrantedByUserId(), Into: &out.GrantedByUserID})
	return out, err
}
