package grpcclient

import (
	"context"

	v1 "alveola/gen/alveola/tenant/v1"
	"alveola/internal/platform/grpcx"
	"alveola/internal/tenant/adapter/grpcin"
	"alveola/internal/tenant/port"
)

// CreateTenant — порт (без x-tenant-id).
func (c *Client) CreateTenant(ctx context.Context, r port.CreateTenantRequest) (port.CreateTenantResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.CreateTenantRequest) *v1.CreateTenantRequest {
		return &v1.CreateTenantRequest{Name: r.Name, Plan: grpcin.Plans.Wire(r.Plan), OwnerEmail: r.OwnerEmail,
			OwnerUserId: grpcx.IDString(r.OwnerUserID), OwnerDisplayName: r.OwnerDisplayName}
	}, c.rpc.CreateTenant, func(in *v1.CreateTenantResponse) (port.CreateTenantResponse, error) {
		t, err := grpcin.DecTenant(in.GetTenant())
		return port.CreateTenantResponse{Tenant: t}, err
	})
}

// ConfirmOwnerEmail — порт.
func (c *Client) ConfirmOwnerEmail(ctx context.Context, r port.ConfirmOwnerEmailRequest) (port.ConfirmOwnerEmailResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.ConfirmOwnerEmailRequest) *v1.ConfirmOwnerEmailRequest {
		return &v1.ConfirmOwnerEmailRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID)}
	}, c.rpc.ConfirmOwnerEmail, func(in *v1.ConfirmOwnerEmailResponse) (port.ConfirmOwnerEmailResponse, error) {
		t, err := grpcin.DecTenant(in.GetTenant())
		return port.ConfirmOwnerEmailResponse{Tenant: t, Confirmed: in.GetConfirmed()}, err
	})
}

// GetEffectiveScope — порт.
func (c *Client) GetEffectiveScope(ctx context.Context, r port.GetEffectiveScopeRequest) (port.GetEffectiveScopeResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetEffectiveScopeRequest) *v1.GetEffectiveScopeRequest {
		return &v1.GetEffectiveScopeRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID)}
	}, c.rpc.GetEffectiveScope, func(in *v1.GetEffectiveScopeResponse) (port.GetEffectiveScopeResponse, error) {
		sc := in.GetScope()
		out := port.EffectiveScope{OrgRole: grpcin.Roles.Port(sc.GetOrgRole()), OrgWide: sc.GetOrgWide()}
		if err := grpcin.RespIDs(grpcx.IDField{Value: sc.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: sc.GetUserId(), Into: &out.UserID}); err != nil {
			return port.GetEffectiveScopeResponse{}, err
		}
		for _, g := range sc.GetSiteGrants() {
			pg, err := grpcin.DecGrant(g)
			if err != nil {
				return port.GetEffectiveScopeResponse{}, err
			}
			out.SiteGrants = append(out.SiteGrants, pg)
		}
		return port.GetEffectiveScopeResponse{Scope: out}, nil
	})
}

// GetTenant — порт.
func (c *Client) GetTenant(ctx context.Context, r port.GetTenantRequest) (port.GetTenantResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetTenantRequest) *v1.GetTenantRequest {
		return &v1.GetTenantRequest{TenantId: grpcx.IDString(r.TenantID)}
	}, c.rpc.GetTenant, func(in *v1.GetTenantResponse) (port.GetTenantResponse, error) {
		t, err := grpcin.DecTenant(in.GetTenant())
		return port.GetTenantResponse{Tenant: t}, err
	})
}

// ListTenants — порт (консоль поддержки, без x-tenant-id).
func (c *Client) ListTenants(ctx context.Context, r port.ListTenantsRequest) (port.ListTenantsResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.ListTenantsRequest) *v1.ListTenantsRequest {
		return &v1.ListTenantsRequest{SupportOperatorId: r.SupportOperatorID, Statuses: grpcin.Statuses.WireAll(r.Statuses),
			Query: r.Query, Cursor: r.Cursor, Limit: r.Limit}
	}, c.rpc.ListTenants, func(in *v1.ListTenantsResponse) (port.ListTenantsResponse, error) {
		res := in.GetResult()
		page := port.TenantPage{Tenants: make([]port.TenantInfo, 0, len(res.GetTenants())), NextCursor: res.GetNextCursor()}
		for _, t := range res.GetTenants() {
			pt, err := grpcin.DecTenant(t)
			if err != nil {
				return port.ListTenantsResponse{}, err
			}
			page.Tenants = append(page.Tenants, pt)
		}
		return port.ListTenantsResponse{Result: page}, nil
	})
}

// BlockTenant — порт (от имени блокируемой организации).
func (c *Client) BlockTenant(ctx context.Context, r port.BlockTenantRequest) (port.BlockTenantResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.BlockTenantRequest) *v1.BlockTenantRequest {
		return &v1.BlockTenantRequest{TenantId: grpcx.IDString(r.TenantID), Reason: r.Reason,
			SupportOperatorId: r.SupportOperatorID}
	}, c.rpc.BlockTenant, func(in *v1.BlockTenantResponse) (port.BlockTenantResponse, error) {
		t, err := grpcin.DecTenant(in.GetTenant())
		return port.BlockTenantResponse{Tenant: t}, err
	})
}

// UnblockTenant — порт (как BlockTenant).
func (c *Client) UnblockTenant(ctx context.Context, r port.UnblockTenantRequest) (port.UnblockTenantResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.UnblockTenantRequest) *v1.UnblockTenantRequest {
		return &v1.UnblockTenantRequest{TenantId: grpcx.IDString(r.TenantID), Reason: r.Reason,
			SupportOperatorId: r.SupportOperatorID}
	}, c.rpc.UnblockTenant, func(in *v1.UnblockTenantResponse) (port.UnblockTenantResponse, error) {
		t, err := grpcin.DecTenant(in.GetTenant())
		return port.UnblockTenantResponse{Tenant: t}, err
	})
}

// GetPlanLimits — порт.
func (c *Client) GetPlanLimits(ctx context.Context, r port.GetPlanLimitsRequest) (port.GetPlanLimitsResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetPlanLimitsRequest) *v1.GetPlanLimitsRequest {
		return &v1.GetPlanLimitsRequest{TenantId: grpcx.IDString(r.TenantID)}
	}, c.rpc.GetPlanLimits, func(in *v1.GetPlanLimitsResponse) (port.GetPlanLimitsResponse, error) {
		return port.GetPlanLimitsResponse{Plan: grpcin.Plans.Port(in.GetPlan()), DeviceLimit: in.GetDeviceLimit(),
			RulesPerDeviceLimit: in.GetRulesPerDeviceLimit(), UserLimit: in.GetUserLimit(), SiteLimit: in.GetSiteLimit(),
			HistoryRetentionDays: in.GetHistoryRetentionDays(), AvailableChannels: grpcin.Channels.PortAll(in.GetAvailableChannels()),
			SMSQuotaPerMonth: in.GetSmsQuotaPerMonth(), LimitsOverridden: in.GetLimitsOverridden(),
			OverrideExpiresAt: grpcx.Time(in.GetOverrideExpiresAt())}, nil
	})
}

// InviteUser — порт.
func (c *Client) InviteUser(ctx context.Context, r port.InviteUserRequest) (port.InviteUserResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.InviteUserRequest) *v1.InviteUserRequest {
		return &v1.InviteUserRequest{TenantId: grpcx.IDString(r.TenantID), Email: r.Email, Role: grpcin.Roles.Wire(r.Role),
			InvitedByUserId: grpcx.IDString(r.InvitedByUserID)}
	}, c.rpc.InviteUser, func(in *v1.InviteUserResponse) (port.InviteUserResponse, error) {
		inv, err := grpcin.DecInvitation(in.GetInvitation())
		return port.InviteUserResponse{Invitation: inv}, err
	})
}

// AcceptInvitation — порт (без x-tenant-id: организацию определяет токен).
func (c *Client) AcceptInvitation(ctx context.Context, r port.AcceptInvitationRequest) (port.AcceptInvitationResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.AcceptInvitationRequest) *v1.AcceptInvitationRequest {
		return &v1.AcceptInvitationRequest{InvitationToken: r.InvitationToken, IdpSubjectId: r.IdpSubjectID,
			Email: r.Email, DisplayName: r.DisplayName, AccountTenantId: grpcx.IDString(r.AccountTenantID)}
	}, c.rpc.AcceptInvitation, func(in *v1.AcceptInvitationResponse) (port.AcceptInvitationResponse, error) {
		m, err := grpcin.DecMembership(in.GetMembership())
		return port.AcceptInvitationResponse{Membership: m}, err
	})
}

// RevokeInvitation — порт.
func (c *Client) RevokeInvitation(ctx context.Context, r port.RevokeInvitationRequest) (port.RevokeInvitationResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.RevokeInvitationRequest) *v1.RevokeInvitationRequest {
		return &v1.RevokeInvitationRequest{InvitationId: grpcx.IDString(r.InvitationID), TenantId: grpcx.IDString(r.TenantID),
			RevokedByUserId: grpcx.IDString(r.RevokedByUserID)}
	}, c.rpc.RevokeInvitation, func(in *v1.RevokeInvitationResponse) (port.RevokeInvitationResponse, error) {
		return port.RevokeInvitationResponse{Revoked: in.GetRevoked()}, nil
	})
}

// ListInvitations — порт.
func (c *Client) ListInvitations(ctx context.Context, r port.ListInvitationsRequest) (port.ListInvitationsResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.ListInvitationsRequest) *v1.ListInvitationsRequest {
		return &v1.ListInvitationsRequest{TenantId: grpcx.IDString(r.TenantID),
			Statuses: grpcin.InvitationStatuses.WireAll(r.Statuses), Page: grpcin.EncPage(r.Page)}
	}, c.rpc.ListInvitations, func(in *v1.ListInvitationsResponse) (port.ListInvitationsResponse, error) {
		out := port.ListInvitationsResponse{Invitations: make([]port.InvitationInfo, 0, len(in.GetInvitations())),
			Page: port.PageResponse{NextCursor: in.GetPage().GetNextCursor()}}
		for _, i := range in.GetInvitations() {
			inv, err := grpcin.DecInvitation(i)
			if err != nil {
				return port.ListInvitationsResponse{}, err
			}
			out.Invitations = append(out.Invitations, inv)
		}
		return out, nil
	})
}

// ListMembers — порт.
func (c *Client) ListMembers(ctx context.Context, r port.ListMembersRequest) (port.ListMembersResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.ListMembersRequest) *v1.ListMembersRequest {
		return &v1.ListMembersRequest{TenantId: grpcx.IDString(r.TenantID), Cursor: r.Cursor, Limit: r.Limit}
	}, c.rpc.ListMembers, func(in *v1.ListMembersResponse) (port.ListMembersResponse, error) {
		res := in.GetResult()
		out := port.ListMembersResponse{Members: make([]port.MembershipInfo, 0, len(res.GetMembers())),
			NextCursor: res.GetNextCursor()}
		for _, m := range res.GetMembers() {
			pm, err := grpcin.DecMembership(m)
			if err != nil {
				return port.ListMembersResponse{}, err
			}
			out.Members = append(out.Members, pm)
		}
		return out, nil
	})
}

// AssignRole — порт.
func (c *Client) AssignRole(ctx context.Context, r port.AssignRoleRequest) (port.AssignRoleResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.AssignRoleRequest) *v1.AssignRoleRequest {
		return &v1.AssignRoleRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID),
			Role: grpcin.Roles.Wire(r.Role), ChangedByUserId: grpcx.IDString(r.ChangedByUserID)}
	}, c.rpc.AssignRole, func(in *v1.AssignRoleResponse) (port.AssignRoleResponse, error) {
		m, err := grpcin.DecMembership(in.GetMembership())
		return port.AssignRoleResponse{Membership: m}, err
	})
}

// RemoveMember — порт.
func (c *Client) RemoveMember(ctx context.Context, r port.RemoveMemberRequest) (port.RemoveMemberResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.RemoveMemberRequest) *v1.RemoveMemberRequest {
		return &v1.RemoveMemberRequest{TenantId: grpcx.IDString(r.TenantID), UserId: grpcx.IDString(r.UserID),
			RemovedByUserId: grpcx.IDString(r.RemovedByUserID)}
	}, c.rpc.RemoveMember, func(in *v1.RemoveMemberResponse) (port.RemoveMemberResponse, error) {
		return port.RemoveMemberResponse{Removed: in.GetRemoved()}, nil
	})
}

// GetSubscription — порт.
func (c *Client) GetSubscription(ctx context.Context, r port.GetSubscriptionRequest) (port.GetSubscriptionResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetSubscriptionRequest) *v1.GetSubscriptionRequest {
		return &v1.GetSubscriptionRequest{TenantId: grpcx.IDString(r.TenantID)}
	}, c.rpc.GetSubscription, func(in *v1.GetSubscriptionResponse) (port.GetSubscriptionResponse, error) {
		sub := in.GetSubscription()
		out := port.SubscriptionInfo{Plan: grpcin.Plans.Port(sub.GetPlan()),
			Status:      grpcin.SubscriptionStatuses.Port(sub.GetStatus()),
			PeriodStart: grpcx.Time(sub.GetPeriodStart()), PeriodEnd: grpcx.Time(sub.GetPeriodEnd())}
		err := grpcin.RespIDs(grpcx.IDField{Value: sub.GetSubscriptionId(), Into: &out.SubscriptionID},
			grpcx.IDField{Value: sub.GetTenantId(), Into: &out.TenantID})
		return port.GetSubscriptionResponse{Subscription: out}, err
	})
}

// GetUsageReport — порт. Ресурс каждой пары «занято — предел» задан
// полем контракта (device_*, user_*, site_*).
func (c *Client) GetUsageReport(ctx context.Context, r port.GetUsageReportRequest) (port.GetUsageReportResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetUsageReportRequest) *v1.GetUsageReportRequest {
		return &v1.GetUsageReportRequest{TenantId: grpcx.IDString(r.TenantID)}
	}, c.rpc.GetUsageReport, func(in *v1.GetUsageReportResponse) (port.GetUsageReportResponse, error) {
		u := in.GetUsage()
		out := port.UsageReport{Plan: grpcin.Plans.Port(u.GetPlan()),
			Devices: port.Usage{Resource: port.QuotaDevices, Current: u.GetDeviceCount(), Limit: u.GetDeviceLimit(),
				Overridden: u.GetDeviceLimitOverridden()},
			Users: port.Usage{Resource: port.QuotaUsers, Current: u.GetUserCount(), Limit: u.GetUserLimit(),
				Overridden: u.GetUserLimitOverridden()},
			Sites: port.Usage{Resource: port.QuotaSites, Current: u.GetSiteCount(), Limit: u.GetSiteLimit(),
				Overridden: u.GetSiteLimitOverridden()},
			PendingInvitations: u.GetPendingInvitationCount(), RulesPerDeviceLimit: u.GetRulesPerDeviceLimit(),
			MaxRulesOnSingleDevice: u.GetMaxRulesOnSingleDevice(), TotalRuleCount: u.GetTotalRuleCount(),
			HistoryRetentionDays: u.GetHistoryRetentionDays(), LimitsOverridden: u.GetLimitsOverridden()}
		err := grpcin.RespIDs(grpcx.IDField{Value: u.GetTenantId(), Into: &out.TenantID})
		return port.GetUsageReportResponse{Usage: out}, err
	})
}
