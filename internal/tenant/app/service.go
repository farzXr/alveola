package app

import (
	"context"
	"io"
	"log/slog"

	"alveola/internal/platform/authz"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/app/billing"
	"alveola/internal/tenant/app/members"
	"alveola/internal/tenant/app/quota"
	"alveola/internal/tenant/app/tenants"
	"alveola/internal/tenant/app/trial"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

// Repository — хранилище организаций: объединение исходящих портов
// прикладных сервисов. Реализация — internal/tenant/adapter/repo.TenantRepo.
type Repository interface {
	tenants.Repository
	quota.TenantReader
	billing.TenantReader
	trial.Scanner
}

// MemberRepository — хранилище участников. Реализация —
// internal/tenant/adapter/repo.MemberRepo.
type MemberRepository interface {
	tenants.MemberWriter
	members.Repository
	quota.Counter
}

// Deps — зависимости модуля: хранилища, тарифная таблица, публикатор
// исходящей таблицы tenants.outbox и часы. Структура, а не перечень
// аргументов: задачи добавляют зависимости (приглашения — R0.4.7), а
// места сборки (cmd/, тесты) не меняются там, где новая зависимость не
// нужна.
type Deps struct {
	Pool        *pg.Pool
	Tenants     Repository
	Members     MemberRepository
	Invitations members.Invitations
	Plans       domain.PlanCatalog
	// Devices — занятое устройствами для отчёта об использовании
	// (GetUsageReport, R0.4.12): порт Device Identity
	// (deviceport.DeviceRegistry).
	Devices quota.Devices
	// Rules — занятое правилами для отчёта об использовании (R0.7.1):
	// порт Monitoring & Rules (monitoringport.MonitoringRules).
	Rules  quota.Rules
	Events msgbus.Publisher
	// Relations — запись отношений движка авторизации в tenants.outbox
	// (relation.Writer, R1.3.2): роли участников, с R1.3.5 — площадки.
	Relations members.Relations
	// Sealer — запечатывание токенов приглашений ключом платформы
	// (*crypto.Cipher); nil — приглашения недоступны (служебные
	// подкоманды).
	Sealer members.Sealer
	// Emails — адрес учётной записи шифротекстом и имитовставкой
	// (*crypto.Field с меткой domain.AccountEmailField; FR-28c, R0.10.8);
	// nil — операции с адресом недоступны (служебные подкоманды без
	// ключей).
	Emails members.Emails
	Clock  clock.Clock
	// Random — источник случайности токенов приглашений; nil —
	// crypto/rand.
	Random io.Reader
	Logger *slog.Logger
}

// Service реализует входящий порт port.Tenant внутри процесса (R0–R1;
// go-module-structure.md, раздел 2.1): методы порта распределены по
// прикладным сервисам, как компоненты на диаграммах 10e, а Service
// направляет вызов нужному. На R2 тот же порт реализует gRPC-клиент.
type Service struct {
	tenants *tenants.Service
	quota   *quota.Service
	members *members.Service
	trial   *trial.Service
	billing *billing.Service
}

// New собирает сервис модуля.
func New(d Deps) *Service {
	q := quota.New(d.Pool, d.Tenants, d.Members, d.Devices, d.Rules, d.Plans, d.Clock)
	return &Service{
		tenants: tenants.New(d.Pool, d.Tenants, d.Members, d.Events, d.Relations, d.Emails, d.Clock),
		quota:   q,
		members: members.New(members.Deps{
			Pool: d.Pool, Members: d.Members, Invitations: d.Invitations, Tenants: d.Tenants,
			Events: d.Events, Relations: d.Relations, Quota: q, Sealer: d.Sealer, Emails: d.Emails, Clock: d.Clock, Random: d.Random,
		}),
		trial:   trial.New(d.Pool, d.Tenants, d.Tenants, d.Events, d.Clock, d.Logger),
		billing: billing.New(d.Pool, d.Tenants),
	}
}

// Trials — окончание пробного периода: исполнитель периодического
// задания (internal/tenant/adapter/jobs) подключается в cmd/. Метода в
// port.Tenant у него нет — RPC сервиса это не вызов.
func (s *Service) Trials() *trial.Service { return s.trial }

// RoleSource — источник ролей движка авторизации: подключается в cmd/ к
// authz.NewEmbedded. Метода в port.Tenant у него нет — это порт
// platform/authz, а не RPC сервиса.
func (s *Service) RoleSource() authz.RoleSource { return s.members }

// CreateTenant — port.Tenant.
func (s *Service) CreateTenant(ctx context.Context, req port.CreateTenantRequest) (port.CreateTenantResponse, error) {
	return s.tenants.CreateTenant(ctx, req)
}

// ConfirmOwnerEmail — port.Tenant.
func (s *Service) ConfirmOwnerEmail(ctx context.Context, req port.ConfirmOwnerEmailRequest) (port.ConfirmOwnerEmailResponse, error) {
	return s.tenants.ConfirmOwnerEmail(ctx, req)
}

// GetEffectiveScope — port.Tenant.
func (s *Service) GetEffectiveScope(ctx context.Context, req port.GetEffectiveScopeRequest) (port.GetEffectiveScopeResponse, error) {
	return s.members.GetEffectiveScope(ctx, req)
}

// GetTenant — port.Tenant.
func (s *Service) GetTenant(ctx context.Context, req port.GetTenantRequest) (port.GetTenantResponse, error) {
	return s.tenants.GetTenant(ctx, req)
}

// GetPlanLimits — port.Tenant.
func (s *Service) GetPlanLimits(ctx context.Context, req port.GetPlanLimitsRequest) (port.GetPlanLimitsResponse, error) {
	return s.quota.GetPlanLimits(ctx, req)
}

// InviteUser — port.Tenant.
func (s *Service) InviteUser(ctx context.Context, req port.InviteUserRequest) (port.InviteUserResponse, error) {
	return s.members.InviteUser(ctx, req)
}

// AcceptInvitation — port.Tenant.
func (s *Service) AcceptInvitation(ctx context.Context, req port.AcceptInvitationRequest) (port.AcceptInvitationResponse, error) {
	return s.members.AcceptInvitation(ctx, req)
}

// RevokeInvitation — port.Tenant.
func (s *Service) RevokeInvitation(ctx context.Context, req port.RevokeInvitationRequest) (port.RevokeInvitationResponse, error) {
	return s.members.RevokeInvitation(ctx, req)
}

// ListInvitations — port.Tenant.
func (s *Service) ListInvitations(ctx context.Context, req port.ListInvitationsRequest) (port.ListInvitationsResponse, error) {
	return s.members.ListInvitations(ctx, req)
}

// ListMembers — port.Tenant.
func (s *Service) ListMembers(ctx context.Context, req port.ListMembersRequest) (port.ListMembersResponse, error) {
	return s.members.ListMembers(ctx, req)
}

// AssignRole — port.Tenant.
func (s *Service) AssignRole(ctx context.Context, req port.AssignRoleRequest) (port.AssignRoleResponse, error) {
	return s.members.AssignRole(ctx, req)
}

// RemoveMember — port.Tenant.
func (s *Service) RemoveMember(ctx context.Context, req port.RemoveMemberRequest) (port.RemoveMemberResponse, error) {
	return s.members.RemoveMember(ctx, req)
}

// GetUsageReport — port.Tenant.
func (s *Service) GetUsageReport(ctx context.Context, req port.GetUsageReportRequest) (port.GetUsageReportResponse, error) {
	return s.quota.GetUsageReport(ctx, req)
}

// GetSubscription — port.Tenant.
func (s *Service) GetSubscription(ctx context.Context, req port.GetSubscriptionRequest) (port.GetSubscriptionResponse, error) {
	return s.billing.GetSubscription(ctx, req)
}

// Проверка на этапе компиляции.
var _ port.Tenant = (*Service)(nil)
