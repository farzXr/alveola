// Package grpcin — сервер alveola.tenant.v1.TenantService поверх порта
// модуля (R2.5.1). Только то, что нужно уже выделенным сервисам: перечень
// участников и карточка организации, пределы тарифа (сервис агрегации,
// R2.5.3); остальные методы — UNIMPLEMENTED до
// выделения Tenant (R2.5.6). Контракт от этого не сужается: неизвестный
// вызывающий об этом узнает сразу, а не получит заглушку.
package grpcin

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/grpc"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/tenant/v1"
	"alveola/internal/platform/grpcx"
	"alveola/internal/tenant/port"
)

// Tenants — используемая часть порта.
type Tenants interface {
	ListMembers(ctx context.Context, req port.ListMembersRequest) (port.ListMembersResponse, error)
	GetTenant(ctx context.Context, req port.GetTenantRequest) (port.GetTenantResponse, error)
	GetPlanLimits(ctx context.Context, req port.GetPlanLimitsRequest) (port.GetPlanLimitsResponse, error)
	GetSite(ctx context.Context, req port.GetSiteRequest) (port.GetSiteResponse, error)
}

// Server — реализация контракта поверх порта.
type Server struct {
	v1.UnimplementedTenantServiceServer

	tenants Tenants
}

// New собирает сервер.
func New(tenants Tenants) *Server { return &Server{tenants: tenants} }

// Register регистрирует сервер в общем gRPC-сервере процесса.
func (s *Server) Register(r grpc.ServiceRegistrar) { v1.RegisterTenantServiceServer(r, s) }

// ListMembers — RPC.
func (s *Server) ListMembers(ctx context.Context, in *v1.ListMembersRequest) (*v1.ListMembersResponse, error) {
	return grpcx.Handle(ctx, in, decListMembers, func(r port.ListMembersRequest) uuid.UUID { return r.TenantID },
		s.tenants.ListMembers, encListMembers)
}

// GetTenant — RPC.
func (s *Server) GetTenant(ctx context.Context, in *v1.GetTenantRequest) (*v1.GetTenantResponse, error) {
	return grpcx.Handle(ctx, in, decGetTenant, func(r port.GetTenantRequest) uuid.UUID { return r.TenantID },
		s.tenants.GetTenant, encGetTenant)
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
			st := r.Site
			return &v1.GetSiteResponse{Site: &v1.Site{SiteId: grpcx.IDString(st.SiteID), TenantId: grpcx.IDString(st.TenantID),
				Name: st.Name, Description: st.Description, DeviceCount: st.DeviceCount,
				CreatedAt: grpcx.Timestamp(st.CreatedAt), Etag: st.ETag}}
		})
}

func decListMembers(in *v1.ListMembersRequest) (port.ListMembersRequest, error) {
	out := port.ListMembersRequest{Cursor: in.GetCursor(), Limit: in.GetLimit()}
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
	return out, err
}

func encListMembers(r port.ListMembersResponse) *v1.ListMembersResponse {
	list := &v1.MembershipList{NextCursor: r.NextCursor}
	for i := range r.Members {
		m := &r.Members[i]
		list.Members = append(list.Members, &v1.Membership{TenantId: grpcx.IDString(m.TenantID),
			UserId: grpcx.IDString(m.UserID), Email: m.Email, DisplayName: m.DisplayName,
			Role: Roles.Wire(m.Role), Status: MemberStatuses.Wire(m.Status), JoinedAt: grpcx.Timestamp(m.JoinedAt)})
	}
	return &v1.ListMembersResponse{Result: list}
}

func decGetTenant(in *v1.GetTenantRequest) (port.GetTenantRequest, error) {
	var out port.GetTenantRequest
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
	return out, err
}

func encGetTenant(r port.GetTenantResponse) *v1.GetTenantResponse {
	t := r.Tenant
	return &v1.GetTenantResponse{Tenant: &v1.Tenant{TenantId: grpcx.IDString(t.TenantID), Name: t.Name,
		Plan: Plans.Wire(t.Plan), Status: Statuses.Wire(t.Status), CreatedAt: grpcx.Timestamp(t.CreatedAt),
		TrialEndsAt: grpcx.Timestamp(t.TrialEndsAt), DeletionScheduledAt: grpcx.Timestamp(t.DeletionScheduledAt),
		StatusReason: t.StatusReason}}
}

// Перечисления контракта, общие с клиентом (grpcclient).
var (
	Plans = grpcx.NewEnum(map[port.Plan]commonv1.Plan{
		port.PlanTrial: commonv1.Plan_PLAN_TRIAL, port.PlanBasic: commonv1.Plan_PLAN_BASIC,
		port.PlanPro: commonv1.Plan_PLAN_PRO, port.PlanEnterprise: commonv1.Plan_PLAN_ENTERPRISE,
	})
	Statuses = grpcx.NewEnum(map[port.Status]v1.TenantStatus{
		port.StatusPendingVerification: v1.TenantStatus_TENANT_STATUS_PENDING_VERIFICATION,
		port.StatusTrial:               v1.TenantStatus_TENANT_STATUS_TRIAL,
		port.StatusActive:              v1.TenantStatus_TENANT_STATUS_ACTIVE,
		port.StatusPendingPayment:      v1.TenantStatus_TENANT_STATUS_PENDING_PAYMENT,
		port.StatusSuspendedNonpayment: v1.TenantStatus_TENANT_STATUS_SUSPENDED_NONPAYMENT,
		port.StatusBlockedAdmin:        v1.TenantStatus_TENANT_STATUS_BLOCKED_ADMIN,
		port.StatusPendingDeletion:     v1.TenantStatus_TENANT_STATUS_PENDING_DELETION,
	})
	Roles = grpcx.NewEnum(map[port.OrgRole]commonv1.OrgRole{
		port.RoleOwner: commonv1.OrgRole_ORG_ROLE_OWNER, port.RoleAdmin: commonv1.OrgRole_ORG_ROLE_ADMIN,
		port.RoleOperator: commonv1.OrgRole_ORG_ROLE_OPERATOR, port.RoleViewer: commonv1.OrgRole_ORG_ROLE_VIEWER,
	})
	Channels = grpcx.NewEnum(map[port.Channel]commonv1.Channel{
		port.ChannelEmail: commonv1.Channel_CHANNEL_EMAIL, port.ChannelPush: commonv1.Channel_CHANNEL_PUSH,
		port.ChannelSMS: commonv1.Channel_CHANNEL_SMS,
	})
	MemberStatuses = grpcx.NewEnum(map[port.MemberStatus]v1.MembershipStatus{
		port.MemberStatusInvited: v1.MembershipStatus_MEMBERSHIP_STATUS_INVITED,
		port.MemberStatusActive:  v1.MembershipStatus_MEMBERSHIP_STATUS_ACTIVE,
		port.MemberStatusRemoved: v1.MembershipStatus_MEMBERSHIP_STATUS_REMOVED,
	})
)
