// Package grpcin — сервер alveola.tenant.v1.TenantService поверх порта
// модуля (R2.5.1, R2.5.6): все методы порта Tenant, включая заявки на
// выгрузку и удаление данных (port.DataRequests). RPC контракта без
// метода порта отвечают UNIMPLEMENTED: устаревшие проверки квот
// CheckDeviceQuota, CheckUserQuota и CheckRuleQuota (занятое считает
// владелец объектов, решение Р-11; решение R2.5.6 — оставить объявленными
// без реализации), CheckSiteQuota, подписка с оплатой и счета (R3),
// политика хранения, федерация провайдера (владелец — Identity & Access).
// Вызывающий узнаёт об этом сразу, а не получает заглушку.
//
// Организацию тела сверяет с заголовком x-tenant-id grpcx.Handle. Без
// заголовка (SystemMethods) — только методы, где организация неизвестна
// по построению либо вызов идёт поперёк организаций.
package grpcin

import (
	"fmt"

	"github.com/google/uuid"
	"google.golang.org/grpc"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/tenant/v1"
	"alveola/internal/platform/grpcx"
	"alveola/internal/tenant/port"
)

// Tenants — порт модуля целиком (port.Tenant встраивает port.DataRequests).
type Tenants interface {
	port.Tenant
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

func method(name string) string { return "/" + v1.TenantService_ServiceDesc.ServiceName + "/" + name }

// SystemMethods — методы без x-tenant-id (grpcx.WithoutTenant) по перечню
// tenant.proto: регистрация организации (её ещё нет), приём приглашения
// (организацию определяет токен), перечень организаций консоли поддержки
// (поперёк организаций, И-6) и перечень заявок — служебный перебор
// планировщика с пустым tenant_id (И-6); перечень заявок одной
// организации сверяет заголовок сам (ListDataRequests).
var SystemMethods = []string{
	method("CreateTenant"),
	method("AcceptInvitation"),
	method("ListTenants"),
	method("ListDataRequests"),
}

// RespIDs разбирает идентификаторы ответа (общий с клиентом): пусто — uuid.Nil, не UUID —
// дефект сервера (Internal), а не ошибка запроса вызывающего.
func RespIDs(pairs ...grpcx.IDField) error {
	for _, p := range pairs {
		if p.Value == "" {
			*p.Into = uuid.Nil
			continue
		}
		id, err := uuid.Parse(p.Value)
		if err != nil {
			return fmt.Errorf("идентификатор в ответе Tenant: %w", err)
		}
		*p.Into = id
	}
	return nil
}

// UserActor — пользователь-автор в контракте (Actor); uuid.Nil — не задан.
func UserActor(id uuid.UUID) *commonv1.Actor {
	if id == uuid.Nil {
		return nil
	}
	return &commonv1.Actor{Type: commonv1.ActorType_ACTOR_TYPE_USER, Id: &commonv1.Actor_UserId{UserId: id.String()}}
}

// EncPage — страница запроса в контракте (общая с клиентом).
func EncPage(p port.PageRequest) *commonv1.PageRequest {
	return &commonv1.PageRequest{Cursor: p.Cursor, Limit: p.Limit}
}

func decPage(p *commonv1.PageRequest) port.PageRequest {
	return port.PageRequest{Cursor: p.GetCursor(), Limit: p.GetLimit()}
}

func encPageResponse(p port.PageResponse) *commonv1.PageResponse {
	return &commonv1.PageResponse{NextCursor: p.NextCursor}
}

// EncTenant — карточка организации в контракте (общая с клиентом).
func EncTenant(t *port.TenantInfo) *v1.Tenant {
	return &v1.Tenant{TenantId: grpcx.IDString(t.TenantID), Name: t.Name,
		Plan: Plans.Wire(t.Plan), Status: Statuses.Wire(t.Status), CreatedAt: grpcx.Timestamp(t.CreatedAt),
		TrialEndsAt: grpcx.Timestamp(t.TrialEndsAt), DeletionScheduledAt: grpcx.Timestamp(t.DeletionScheduledAt),
		StatusReason: t.StatusReason}
}

// DecTenant — карточка организации в типах порта (общая с клиентом).
func DecTenant(t *v1.Tenant) (port.TenantInfo, error) {
	out := port.TenantInfo{Name: t.GetName(), Plan: Plans.Port(t.GetPlan()), Status: Statuses.Port(t.GetStatus()),
		CreatedAt: grpcx.Time(t.GetCreatedAt()), TrialEndsAt: grpcx.Time(t.GetTrialEndsAt()),
		DeletionScheduledAt: grpcx.Time(t.GetDeletionScheduledAt()), StatusReason: t.GetStatusReason()}
	err := RespIDs(grpcx.IDField{Value: t.GetTenantId(), Into: &out.TenantID})
	return out, err
}

// EncMembership — участник в контракте (общий с клиентом).
func EncMembership(m *port.MembershipInfo) *v1.Membership {
	return &v1.Membership{TenantId: grpcx.IDString(m.TenantID), UserId: grpcx.IDString(m.UserID), Email: m.Email,
		DisplayName: m.DisplayName, Role: Roles.Wire(m.Role), Status: MemberStatuses.Wire(m.Status),
		JoinedAt: grpcx.Timestamp(m.JoinedAt)}
}

// DecMembership — участник в типах порта (общий с клиентом).
func DecMembership(m *v1.Membership) (port.MembershipInfo, error) {
	out := port.MembershipInfo{Email: m.GetEmail(), DisplayName: m.GetDisplayName(), Role: Roles.Port(m.GetRole()),
		Status: MemberStatuses.Port(m.GetStatus()), JoinedAt: grpcx.Time(m.GetJoinedAt())}
	err := RespIDs(grpcx.IDField{Value: m.GetTenantId(), Into: &out.TenantID},
		grpcx.IDField{Value: m.GetUserId(), Into: &out.UserID})
	return out, err
}

// EncInvitation — приглашение в контракте (общее с клиентом).
func EncInvitation(i *port.InvitationInfo) *v1.Invitation {
	return &v1.Invitation{InvitationId: grpcx.IDString(i.InvitationID), TenantId: grpcx.IDString(i.TenantID),
		Email: i.Email, Role: Roles.Wire(i.Role), Status: InvitationStatuses.Wire(i.Status),
		ExpiresAt: grpcx.Timestamp(i.ExpiresAt), AcceptedAt: grpcx.Timestamp(i.AcceptedAt)}
}

// DecInvitation — приглашение в типах порта (общее с клиентом).
func DecInvitation(i *v1.Invitation) (port.InvitationInfo, error) {
	out := port.InvitationInfo{Email: i.GetEmail(), Role: Roles.Port(i.GetRole()),
		Status: InvitationStatuses.Port(i.GetStatus()), ExpiresAt: grpcx.Time(i.GetExpiresAt()),
		AcceptedAt: grpcx.Time(i.GetAcceptedAt())}
	err := RespIDs(grpcx.IDField{Value: i.GetInvitationId(), Into: &out.InvitationID},
		grpcx.IDField{Value: i.GetTenantId(), Into: &out.TenantID})
	return out, err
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
	SiteRoles = grpcx.NewEnum(map[port.SiteRole]commonv1.SiteRole{
		port.SiteRoleAdmin: commonv1.SiteRole_SITE_ROLE_ADMIN, port.SiteRoleOperator: commonv1.SiteRole_SITE_ROLE_OPERATOR,
		port.SiteRoleViewer: commonv1.SiteRole_SITE_ROLE_VIEWER,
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
	InvitationStatuses = grpcx.NewEnum(map[port.InvitationStatus]v1.InvitationStatus{
		port.InvitationPending:  v1.InvitationStatus_INVITATION_STATUS_PENDING,
		port.InvitationAccepted: v1.InvitationStatus_INVITATION_STATUS_ACCEPTED,
		port.InvitationExpired:  v1.InvitationStatus_INVITATION_STATUS_EXPIRED,
		port.InvitationRevoked:  v1.InvitationStatus_INVITATION_STATUS_REVOKED,
	})
	SubscriptionStatuses = grpcx.NewEnum(map[port.SubscriptionStatus]v1.SubscriptionStatus{
		port.SubscriptionTrial:          v1.SubscriptionStatus_SUBSCRIPTION_STATUS_TRIAL,
		port.SubscriptionPendingPayment: v1.SubscriptionStatus_SUBSCRIPTION_STATUS_PENDING_PAYMENT,
		port.SubscriptionActive:         v1.SubscriptionStatus_SUBSCRIPTION_STATUS_ACTIVE,
		port.SubscriptionPastDue:        v1.SubscriptionStatus_SUBSCRIPTION_STATUS_PAST_DUE,
		port.SubscriptionCancelled:      v1.SubscriptionStatus_SUBSCRIPTION_STATUS_CANCELLED,
	})
	DataRequestKinds = grpcx.NewEnum(map[port.DataRequestKind]v1.DataRequestKind{
		port.DataRequestExport:   v1.DataRequestKind_DATA_REQUEST_KIND_EXPORT,
		port.DataRequestDeletion: v1.DataRequestKind_DATA_REQUEST_KIND_DELETION,
	})
	DataRequestStatuses = grpcx.NewEnum(map[port.DataRequestStatus]v1.DataRequestStatus{
		port.DataRequestPending:    v1.DataRequestStatus_DATA_REQUEST_STATUS_PENDING,
		port.DataRequestInProgress: v1.DataRequestStatus_DATA_REQUEST_STATUS_IN_PROGRESS,
		port.DataRequestReady:      v1.DataRequestStatus_DATA_REQUEST_STATUS_READY,
		port.DataRequestCompleted:  v1.DataRequestStatus_DATA_REQUEST_STATUS_COMPLETED,
		port.DataRequestFailed:     v1.DataRequestStatus_DATA_REQUEST_STATUS_FAILED,
	})
	DeletionStepStatuses = grpcx.NewEnum(map[port.DeletionStepStatus]v1.DeletionStepStatus{
		port.DeletionStepPending: v1.DeletionStepStatus_DELETION_STEP_STATUS_PENDING,
		port.DeletionStepDone:    v1.DeletionStepStatus_DELETION_STEP_STATUS_DONE,
		port.DeletionStepFailed:  v1.DeletionStepStatus_DELETION_STEP_STATUS_FAILED,
		port.DeletionStepSkipped: v1.DeletionStepStatus_DELETION_STEP_STATUS_SKIPPED,
	})
	PurgeParts = grpcx.NewEnum(map[port.PurgePart]v1.PurgePart{
		port.PurgeSites:        v1.PurgePart_PURGE_PART_SITES,
		port.PurgeOrganization: v1.PurgePart_PURGE_PART_ORGANIZATION,
	})
)
