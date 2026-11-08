package grpcclient

import (
	"context"

	v1 "alveola/gen/alveola/tenant/v1"
	"alveola/internal/platform/grpcx"
	"alveola/internal/tenant/adapter/grpcin"
	"alveola/internal/tenant/port"
)

func decSite(st *v1.Site) (port.SiteInfo, error) { return grpcin.DecSite(st) }

// CreateSite — порт.
func (c *Client) CreateSite(ctx context.Context, r port.CreateSiteRequest) (port.CreateSiteResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.CreateSiteRequest) *v1.CreateSiteRequest {
		return &v1.CreateSiteRequest{TenantId: grpcx.IDString(r.TenantID), Name: r.Name, Description: r.Description,
			CreatedByUserId: grpcx.IDString(r.CreatedByUserID)}
	}, c.rpc.CreateSite, func(in *v1.CreateSiteResponse) (port.CreateSiteResponse, error) {
		st, err := decSite(in.GetSite())
		return port.CreateSiteResponse{Site: st}, err
	})
}

// RenameSite — порт.
func (c *Client) RenameSite(ctx context.Context, r port.RenameSiteRequest) (port.RenameSiteResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.RenameSiteRequest) *v1.RenameSiteRequest {
		return &v1.RenameSiteRequest{TenantId: grpcx.IDString(r.TenantID), SiteId: grpcx.IDString(r.SiteID), Name: r.Name,
			Description: r.Description, ChangedByUserId: grpcx.IDString(r.ChangedByUserID), IfMatch: r.IfMatch}
	}, c.rpc.RenameSite, func(in *v1.RenameSiteResponse) (port.RenameSiteResponse, error) {
		st, err := decSite(in.GetSite())
		return port.RenameSiteResponse{Site: st}, err
	})
}

// ListSites — порт. SiteIDs = nil — все площадки (site_scope не задан);
// пустой перечень — пустая область, передаётся как есть.
func (c *Client) ListSites(ctx context.Context, r port.ListSitesRequest) (port.ListSitesResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.ListSitesRequest) *v1.ListSitesRequest {
		out := &v1.ListSitesRequest{TenantId: grpcx.IDString(r.TenantID), Cursor: r.Page.Cursor, Limit: r.Page.Limit}
		if r.SiteIDs != nil {
			out.SiteScope = &v1.SiteScope{SiteIds: grpcx.IDStrings(r.SiteIDs)}
		}
		return out
	}, c.rpc.ListSites, func(in *v1.ListSitesResponse) (port.ListSitesResponse, error) {
		res := in.GetResult()
		out := port.ListSitesResponse{Sites: make([]port.SiteInfo, 0, len(res.GetSites())),
			Page: port.PageResponse{NextCursor: res.GetNextCursor()}}
		for _, s := range res.GetSites() {
			st, err := decSite(s)
			if err != nil {
				return port.ListSitesResponse{}, err
			}
			out.Sites = append(out.Sites, st)
		}
		return out, nil
	})
}

// GetSite — порт.
func (c *Client) GetSite(ctx context.Context, r port.GetSiteRequest) (port.GetSiteResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetSiteRequest) *v1.GetSiteRequest {
		return &v1.GetSiteRequest{TenantId: grpcx.IDString(r.TenantID), SiteId: grpcx.IDString(r.SiteID)}
	}, c.rpc.GetSite, func(in *v1.GetSiteResponse) (port.GetSiteResponse, error) {
		st, err := decSite(in.GetSite())
		return port.GetSiteResponse{Site: st}, err
	})
}

// DeleteSite — порт. Удерживающие ресурсы отказа — в ошибке
// (apperr.ReferencesOf), как у вызова в процессе.
func (c *Client) DeleteSite(ctx context.Context, r port.DeleteSiteRequest) (port.DeleteSiteResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.DeleteSiteRequest) *v1.DeleteSiteRequest {
		return &v1.DeleteSiteRequest{TenantId: grpcx.IDString(r.TenantID), SiteId: grpcx.IDString(r.SiteID),
			DeletedByUserId: grpcx.IDString(r.DeletedByUserID)}
	}, c.rpc.DeleteSite, func(in *v1.DeleteSiteResponse) (port.DeleteSiteResponse, error) {
		return port.DeleteSiteResponse{Deleted: in.GetDeleted()}, nil
	})
}

// GrantSiteRole — порт.
func (c *Client) GrantSiteRole(ctx context.Context, r port.GrantSiteRoleRequest) (port.GrantSiteRoleResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GrantSiteRoleRequest) *v1.GrantSiteRoleRequest {
		return &v1.GrantSiteRoleRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID),
			SiteId: grpcx.IDString(r.SiteID), Role: grpcin.SiteRoles.Wire(r.Role),
			GrantedByUserId: grpcx.IDString(r.GrantedByUserID)}
	}, c.rpc.GrantSiteRole, func(in *v1.GrantSiteRoleResponse) (port.GrantSiteRoleResponse, error) {
		g, err := grpcin.DecGrant(in.GetGrant())
		return port.GrantSiteRoleResponse{Grant: g}, err
	})
}

// RevokeSiteRole — порт.
func (c *Client) RevokeSiteRole(ctx context.Context, r port.RevokeSiteRoleRequest) (port.RevokeSiteRoleResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.RevokeSiteRoleRequest) *v1.RevokeSiteRoleRequest {
		return &v1.RevokeSiteRoleRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID),
			SiteId: grpcx.IDString(r.SiteID), RevokedByUserId: grpcx.IDString(r.RevokedByUserID)}
	}, c.rpc.RevokeSiteRole, func(in *v1.RevokeSiteRoleResponse) (port.RevokeSiteRoleResponse, error) {
		return port.RevokeSiteRoleResponse{Revoked: in.GetRevoked()}, nil
	})
}

// ListSiteRoles — порт.
func (c *Client) ListSiteRoles(ctx context.Context, r port.ListSiteRolesRequest) (port.ListSiteRolesResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.ListSiteRolesRequest) *v1.ListSiteRolesRequest {
		return &v1.ListSiteRolesRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID),
			SiteId: grpcx.IDString(r.SiteID), Page: grpcin.EncPage(r.Page)}
	}, c.rpc.ListSiteRoles, func(in *v1.ListSiteRolesResponse) (port.ListSiteRolesResponse, error) {
		res := in.GetResult()
		out := port.ListSiteRolesResponse{Grants: make([]port.SiteRoleGrantInfo, 0, len(res.GetGrants())),
			Page: port.PageResponse{NextCursor: res.GetPage().GetNextCursor()}}
		for _, g := range res.GetGrants() {
			pg, err := grpcin.DecGrant(g)
			if err != nil {
				return port.ListSiteRolesResponse{}, err
			}
			out.Grants = append(out.Grants, pg)
		}
		return out, nil
	})
}
