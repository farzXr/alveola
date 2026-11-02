// Package grpcin — сервер alveola.tenant.v1.TenantService поверх порта
// модуля (R2.5.1). Только то, что нужно уже выделенным сервисам: перечень
// участников и карточка организации; остальные методы — UNIMPLEMENTED до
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
	MemberStatuses = grpcx.NewEnum(map[port.MemberStatus]v1.MembershipStatus{
		port.MemberStatusInvited: v1.MembershipStatus_MEMBERSHIP_STATUS_INVITED,
		port.MemberStatusActive:  v1.MembershipStatus_MEMBERSHIP_STATUS_ACTIVE,
		port.MemberStatusRemoved: v1.MembershipStatus_MEMBERSHIP_STATUS_REMOVED,
	})
)
