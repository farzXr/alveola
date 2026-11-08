package grpcin

import (
	"context"

	"github.com/google/uuid"

	v1 "alveola/gen/alveola/tenant/v1"
	"alveola/internal/platform/grpcx"
	"alveola/internal/tenant/port"
)

// CreateTenant — RPC (без x-tenant-id: организации ещё нет).
func (s *Server) CreateTenant(ctx context.Context, in *v1.CreateTenantRequest) (*v1.CreateTenantResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(in *v1.CreateTenantRequest) (port.CreateTenantRequest, error) {
		out := port.CreateTenantRequest{Name: in.GetName(), Plan: Plans.Port(in.GetPlan()), OwnerEmail: in.GetOwnerEmail(),
			OwnerDisplayName: in.GetOwnerDisplayName()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetOwnerUserId(), Into: &out.OwnerUserID})
		return out, err
	}, s.tenants.CreateTenant, func(r port.CreateTenantResponse) *v1.CreateTenantResponse {
		return &v1.CreateTenantResponse{Tenant: EncTenant(&r.Tenant)}
	})
}

// ConfirmOwnerEmail — RPC.
func (s *Server) ConfirmOwnerEmail(ctx context.Context, in *v1.ConfirmOwnerEmailRequest) (*v1.ConfirmOwnerEmailResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.ConfirmOwnerEmailRequest) (port.ConfirmOwnerEmailRequest, error) {
		var out port.ConfirmOwnerEmailRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID})
		return out, err
	}, func(r port.ConfirmOwnerEmailRequest) uuid.UUID { return r.TenantID }, s.tenants.ConfirmOwnerEmail,
		func(r port.ConfirmOwnerEmailResponse) *v1.ConfirmOwnerEmailResponse {
			return &v1.ConfirmOwnerEmailResponse{Tenant: EncTenant(&r.Tenant), Confirmed: r.Confirmed}
		})
}

// GetEffectiveScope — RPC.
func (s *Server) GetEffectiveScope(ctx context.Context, in *v1.GetEffectiveScopeRequest) (*v1.GetEffectiveScopeResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.GetEffectiveScopeRequest) (port.GetEffectiveScopeRequest, error) {
		var out port.GetEffectiveScopeRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID})
		return out, err
	}, func(r port.GetEffectiveScopeRequest) uuid.UUID { return r.TenantID }, s.tenants.GetEffectiveScope,
		func(r port.GetEffectiveScopeResponse) *v1.GetEffectiveScopeResponse {
			sc := r.Scope
			out := &v1.EffectiveScope{TenantId: grpcx.IDString(sc.TenantID), UserId: grpcx.IDString(sc.UserID),
				OrgRole: Roles.Wire(sc.OrgRole), OrgWide: sc.OrgWide}
			for i := range sc.SiteGrants {
				out.SiteGrants = append(out.SiteGrants, EncGrant(&sc.SiteGrants[i]))
			}
			return &v1.GetEffectiveScopeResponse{Scope: out}
		})
}

// GetTenant — RPC.
func (s *Server) GetTenant(ctx context.Context, in *v1.GetTenantRequest) (*v1.GetTenantResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.GetTenantRequest) (port.GetTenantRequest, error) {
		var out port.GetTenantRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, func(r port.GetTenantRequest) uuid.UUID { return r.TenantID }, s.tenants.GetTenant,
		func(r port.GetTenantResponse) *v1.GetTenantResponse {
			return &v1.GetTenantResponse{Tenant: EncTenant(&r.Tenant)}
		})
}

// ListTenants — RPC (консоль поддержки, без x-tenant-id: перечень поперёк
// организаций; без оператора отвергает порт).
func (s *Server) ListTenants(ctx context.Context, in *v1.ListTenantsRequest) (*v1.ListTenantsResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(in *v1.ListTenantsRequest) (port.ListTenantsRequest, error) {
		return port.ListTenantsRequest{SupportOperatorID: in.GetSupportOperatorId(),
			Statuses: Statuses.PortAll(in.GetStatuses()), Query: in.GetQuery(), Cursor: in.GetCursor(),
			Limit: in.GetLimit()}, nil
	}, s.tenants.ListTenants, func(r port.ListTenantsResponse) *v1.ListTenantsResponse {
		page := &v1.TenantPage{Tenants: make([]*v1.Tenant, 0, len(r.Result.Tenants)), NextCursor: r.Result.NextCursor}
		for i := range r.Result.Tenants {
			page.Tenants = append(page.Tenants, EncTenant(&r.Result.Tenants[i]))
		}
		return &v1.ListTenantsResponse{Result: page}
	})
}

// BlockTenant — RPC. Организация блокировки — в теле и в заголовке:
// консоль поддержки вызывает от имени блокируемой организации.
func (s *Server) BlockTenant(ctx context.Context, in *v1.BlockTenantRequest) (*v1.BlockTenantResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.BlockTenantRequest) (port.BlockTenantRequest, error) {
		out := port.BlockTenantRequest{Reason: in.GetReason(), SupportOperatorID: in.GetSupportOperatorId()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, func(r port.BlockTenantRequest) uuid.UUID { return r.TenantID }, s.tenants.BlockTenant,
		func(r port.BlockTenantResponse) *v1.BlockTenantResponse {
			return &v1.BlockTenantResponse{Tenant: EncTenant(&r.Tenant)}
		})
}

// UnblockTenant — RPC (как BlockTenant).
func (s *Server) UnblockTenant(ctx context.Context, in *v1.UnblockTenantRequest) (*v1.UnblockTenantResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.UnblockTenantRequest) (port.UnblockTenantRequest, error) {
		out := port.UnblockTenantRequest{Reason: in.GetReason(), SupportOperatorID: in.GetSupportOperatorId()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, func(r port.UnblockTenantRequest) uuid.UUID { return r.TenantID }, s.tenants.UnblockTenant,
		func(r port.UnblockTenantResponse) *v1.UnblockTenantResponse {
			return &v1.UnblockTenantResponse{Tenant: EncTenant(&r.Tenant)}
		})
}

// GetPlanLimits — RPC.
func (s *Server) GetPlanLimits(ctx context.Context, in *v1.GetPlanLimitsRequest) (*v1.GetPlanLimitsResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.GetPlanLimitsRequest) (port.GetPlanLimitsRequest, error) {
		var out port.GetPlanLimitsRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, func(r port.GetPlanLimitsRequest) uuid.UUID { return r.TenantID }, s.tenants.GetPlanLimits,
		func(r port.GetPlanLimitsResponse) *v1.GetPlanLimitsResponse {
			return &v1.GetPlanLimitsResponse{Plan: Plans.Wire(r.Plan), DeviceLimit: r.DeviceLimit,
				RulesPerDeviceLimit: r.RulesPerDeviceLimit, UserLimit: r.UserLimit, SiteLimit: r.SiteLimit,
				HistoryRetentionDays: r.HistoryRetentionDays, AvailableChannels: Channels.WireAll(r.AvailableChannels),
				SmsQuotaPerMonth: r.SMSQuotaPerMonth, LimitsOverridden: r.LimitsOverridden,
				OverrideExpiresAt: grpcx.Timestamp(r.OverrideExpiresAt)}
		})
}

// InviteUser — RPC.
func (s *Server) InviteUser(ctx context.Context, in *v1.InviteUserRequest) (*v1.InviteUserResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.InviteUserRequest) (port.InviteUserRequest, error) {
		out := port.InviteUserRequest{Email: in.GetEmail(), Role: Roles.Port(in.GetRole())}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetInvitedByUserId(), Into: &out.InvitedByUserID})
		return out, err
	}, func(r port.InviteUserRequest) uuid.UUID { return r.TenantID }, s.tenants.InviteUser,
		func(r port.InviteUserResponse) *v1.InviteUserResponse {
			return &v1.InviteUserResponse{Invitation: EncInvitation(&r.Invitation)}
		})
}

// AcceptInvitation — RPC (без x-tenant-id: организацию определяет токен).
func (s *Server) AcceptInvitation(ctx context.Context, in *v1.AcceptInvitationRequest) (*v1.AcceptInvitationResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(in *v1.AcceptInvitationRequest) (port.AcceptInvitationRequest, error) {
		out := port.AcceptInvitationRequest{InvitationToken: in.GetInvitationToken(), IdpSubjectID: in.GetIdpSubjectId(),
			Email: in.GetEmail(), DisplayName: in.GetDisplayName()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetAccountTenantId(), Into: &out.AccountTenantID})
		return out, err
	}, s.tenants.AcceptInvitation, func(r port.AcceptInvitationResponse) *v1.AcceptInvitationResponse {
		return &v1.AcceptInvitationResponse{Membership: EncMembership(&r.Membership)}
	})
}

// RevokeInvitation — RPC.
func (s *Server) RevokeInvitation(ctx context.Context, in *v1.RevokeInvitationRequest) (*v1.RevokeInvitationResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.RevokeInvitationRequest) (port.RevokeInvitationRequest, error) {
		var out port.RevokeInvitationRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetInvitationId(), Into: &out.InvitationID},
			grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetRevokedByUserId(), Into: &out.RevokedByUserID})
		return out, err
	}, func(r port.RevokeInvitationRequest) uuid.UUID { return r.TenantID }, s.tenants.RevokeInvitation,
		func(r port.RevokeInvitationResponse) *v1.RevokeInvitationResponse {
			return &v1.RevokeInvitationResponse{Revoked: r.Revoked}
		})
}

// ListInvitations — RPC.
func (s *Server) ListInvitations(ctx context.Context, in *v1.ListInvitationsRequest) (*v1.ListInvitationsResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.ListInvitationsRequest) (port.ListInvitationsRequest, error) {
		out := port.ListInvitationsRequest{Statuses: InvitationStatuses.PortAll(in.GetStatuses()), Page: decPage(in.GetPage())}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, func(r port.ListInvitationsRequest) uuid.UUID { return r.TenantID }, s.tenants.ListInvitations,
		func(r port.ListInvitationsResponse) *v1.ListInvitationsResponse {
			out := &v1.ListInvitationsResponse{Invitations: make([]*v1.Invitation, 0, len(r.Invitations)),
				Page: encPageResponse(r.Page)}
			for i := range r.Invitations {
				out.Invitations = append(out.Invitations, EncInvitation(&r.Invitations[i]))
			}
			return out
		})
}

// ListMembers — RPC.
func (s *Server) ListMembers(ctx context.Context, in *v1.ListMembersRequest) (*v1.ListMembersResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.ListMembersRequest) (port.ListMembersRequest, error) {
		out := port.ListMembersRequest{Cursor: in.GetCursor(), Limit: in.GetLimit()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, func(r port.ListMembersRequest) uuid.UUID { return r.TenantID }, s.tenants.ListMembers,
		func(r port.ListMembersResponse) *v1.ListMembersResponse {
			list := &v1.MembershipList{Members: make([]*v1.Membership, 0, len(r.Members)), NextCursor: r.NextCursor}
			for i := range r.Members {
				list.Members = append(list.Members, EncMembership(&r.Members[i]))
			}
			return &v1.ListMembersResponse{Result: list}
		})
}

// AssignRole — RPC.
func (s *Server) AssignRole(ctx context.Context, in *v1.AssignRoleRequest) (*v1.AssignRoleResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.AssignRoleRequest) (port.AssignRoleRequest, error) {
		out := port.AssignRoleRequest{Role: Roles.Port(in.GetRole())}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID},
			grpcx.IDField{Value: in.GetChangedByUserId(), Into: &out.ChangedByUserID})
		return out, err
	}, func(r port.AssignRoleRequest) uuid.UUID { return r.TenantID }, s.tenants.AssignRole,
		func(r port.AssignRoleResponse) *v1.AssignRoleResponse {
			return &v1.AssignRoleResponse{Membership: EncMembership(&r.Membership)}
		})
}

// RemoveMember — RPC.
func (s *Server) RemoveMember(ctx context.Context, in *v1.RemoveMemberRequest) (*v1.RemoveMemberResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.RemoveMemberRequest) (port.RemoveMemberRequest, error) {
		var out port.RemoveMemberRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetUserId(), Into: &out.UserID},
			grpcx.IDField{Value: in.GetRemovedByUserId(), Into: &out.RemovedByUserID})
		return out, err
	}, func(r port.RemoveMemberRequest) uuid.UUID { return r.TenantID }, s.tenants.RemoveMember,
		func(r port.RemoveMemberResponse) *v1.RemoveMemberResponse {
			return &v1.RemoveMemberResponse{Removed: r.Removed}
		})
}

// GetSubscription — RPC.
func (s *Server) GetSubscription(ctx context.Context, in *v1.GetSubscriptionRequest) (*v1.GetSubscriptionResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.GetSubscriptionRequest) (port.GetSubscriptionRequest, error) {
		var out port.GetSubscriptionRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, func(r port.GetSubscriptionRequest) uuid.UUID { return r.TenantID }, s.tenants.GetSubscription,
		func(r port.GetSubscriptionResponse) *v1.GetSubscriptionResponse {
			sub := r.Subscription
			return &v1.GetSubscriptionResponse{Subscription: &v1.Subscription{
				SubscriptionId: grpcx.IDString(sub.SubscriptionID), TenantId: grpcx.IDString(sub.TenantID),
				Plan: Plans.Wire(sub.Plan), Status: SubscriptionStatuses.Wire(sub.Status),
				PeriodStart: grpcx.Timestamp(sub.PeriodStart), PeriodEnd: grpcx.Timestamp(sub.PeriodEnd)}}
		})
}

// GetUsageReport — RPC.
func (s *Server) GetUsageReport(ctx context.Context, in *v1.GetUsageReportRequest) (*v1.GetUsageReportResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.GetUsageReportRequest) (port.GetUsageReportRequest, error) {
		var out port.GetUsageReportRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, func(r port.GetUsageReportRequest) uuid.UUID { return r.TenantID }, s.tenants.GetUsageReport,
		func(r port.GetUsageReportResponse) *v1.GetUsageReportResponse {
			u := r.Usage
			return &v1.GetUsageReportResponse{Usage: &v1.UsageReport{TenantId: grpcx.IDString(u.TenantID),
				Plan:        Plans.Wire(u.Plan),
				DeviceCount: u.Devices.Current, DeviceLimit: u.Devices.Limit, DeviceLimitOverridden: u.Devices.Overridden,
				UserCount: u.Users.Current, UserLimit: u.Users.Limit, UserLimitOverridden: u.Users.Overridden,
				SiteCount: u.Sites.Current, SiteLimit: u.Sites.Limit, SiteLimitOverridden: u.Sites.Overridden,
				PendingInvitationCount: u.PendingInvitations, RulesPerDeviceLimit: u.RulesPerDeviceLimit,
				MaxRulesOnSingleDevice: u.MaxRulesOnSingleDevice, TotalRuleCount: u.TotalRuleCount,
				HistoryRetentionDays: u.HistoryRetentionDays, LimitsOverridden: u.LimitsOverridden}}
		})
}
