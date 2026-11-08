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
	"alveola/internal/tenant/app/datareq"
	"alveola/internal/tenant/app/members"
	"alveola/internal/tenant/app/quota"
	"alveola/internal/tenant/app/siteroles"
	"alveola/internal/tenant/app/sites"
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

// Devices — порт Device Identity: устройства площадки, блокирующие её
// удаление (R1.3.5, FR-59). Занятое устройствами и число устройств
// площадок — из проекции (Deps.DeviceUsage, R2.5.5).
type Devices interface {
	sites.Devices
}

// DeviceUsage — проекция device.binding.changed (deviceusage.Projection):
// занятое устройствами для отчёта об использовании и число устройств
// площадок.
type DeviceUsage interface {
	quota.Devices
	sites.DeviceCounter
}

// Rules — порт Monitoring & Rules: правила площадки, блокирующие её
// удаление (R1.3.5). Занятое правилами — из проекции (Deps.RuleUsage,
// R2.5.4).
type Rules interface {
	sites.Rules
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
	// Devices — устройства площадок для запрета удаления непустой площадки
	// (R1.3.5, FR-59): порт Device Identity (deviceport.DeviceRegistry).
	Devices Devices
	// DeviceUsage — занятое устройствами для отчёта об использовании и
	// число устройств площадок: проекция device.binding.changed в схеме
	// tenants (deviceusage.Projection, R2.5.5); nil — отчёт недоступен,
	// число устройств площадок 0 (служебные подкоманды).
	DeviceUsage DeviceUsage
	// Rules — правила площадок для запрета удаления непустой площадки
	// (R1.3.5, FR-59): порт Monitoring & Rules
	// (monitoringport.MonitoringRules).
	Rules Rules
	// RuleUsage — занятое правилами для отчёта об использовании: проекция
	// rules.changed в схеме tenants (ruleusage.Projection, R2.5.4); nil —
	// отчёт без правил недоступен (служебные подкоманды).
	RuleUsage quota.Rules
	// Sites — хранилище площадок (R1.3.5). Реализация —
	// internal/tenant/adapter/repo.SiteRepo.
	Sites sites.Repository
	// SiteRoles — хранилище ролей на площадках (R1.3.6). Реализация —
	// internal/tenant/adapter/repo.SiteRoleRepo.
	SiteRoles siteroles.Repository
	// DataRequests — хранилище заявок на выгрузку и удаление данных
	// (R1.5.2). Реализация — internal/tenant/adapter/repo.DataRequestRepo.
	DataRequests datareq.Repository
	Events       msgbus.Publisher
	// Relations — запись отношений движка авторизации в tenants.outbox
	// (relation.Writer, R1.3.2): роли участников, с R1.3.5 — площадки.
	Relations Relations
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

// Relations — отношения движка авторизации модуля: роли участников,
// площадки и роли на площадках (relation.Writer).
type Relations interface {
	members.Relations
	sites.Relations
	siteroles.Relations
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
	sites   *sites.Service
	roles   *siteroles.Service
	// requests — заявки на выгрузку и удаление данных (R1.5.2).
	requests *datareq.Service
}

// New собирает сервис модуля.
func New(d Deps) *Service {
	// Порты устройств и правил необязательны (служебные подкоманды): nil
	// интерфейса Deps передаётся дальше как nil, а не как интерфейс с
	// пустым значением.
	var (
		qd quota.Devices
		qr quota.Rules
		sd sites.Devices
		sc sites.DeviceCounter
		sr sites.Rules
	)
	if d.Devices != nil {
		sd = d.Devices
	}
	if d.DeviceUsage != nil {
		qd, sc = d.DeviceUsage, d.DeviceUsage
	}
	if d.Rules != nil {
		sr = d.Rules
	}
	if d.RuleUsage != nil {
		qr = d.RuleUsage
	}
	q := quota.New(d.Pool, d.Tenants, d.Members, qd, qr, d.Plans, d.Clock)
	var emails siteroles.Emails
	if d.Emails != nil {
		emails = d.Emails
	}
	roles := siteroles.New(siteroles.Deps{Pool: d.Pool, Repo: d.SiteRoles, Members: d.Members, Sites: d.Sites,
		Relations: d.Relations, Events: d.Events, Emails: emails, Clock: d.Clock})
	return &Service{
		tenants: tenants.New(d.Pool, d.Tenants, d.Members, d.Events, d.Relations, d.Emails, d.Clock),
		quota:   q,
		members: members.New(members.Deps{
			Pool: d.Pool, Members: d.Members, Invitations: d.Invitations, Tenants: d.Tenants,
			Events: d.Events, Relations: d.Relations, SiteRoles: roles, Quota: q, Sealer: d.Sealer, Emails: d.Emails, Clock: d.Clock, Random: d.Random,
		}),
		trial:   trial.New(d.Pool, d.Tenants, d.Tenants, d.Events, d.Clock, d.Logger),
		billing: billing.New(d.Pool, d.Tenants),
		sites: sites.New(sites.Deps{Pool: d.Pool, Repo: d.Sites, Quota: q, Relations: d.Relations,
			SiteRoles: roles, Devices: sd, Counts: sc, Rules: sr, Clock: d.Clock}),
		roles:    roles,
		requests: datareq.New(d.Pool, d.DataRequests, d.Tenants, d.Events, d.Clock),
	}
}

// Trials — окончание пробного периода: исполнитель периодического
// задания (internal/tenant/adapter/jobs) подключается в cmd/. Метода в
// port.Tenant у него нет — RPC сервиса это не вызов.
func (s *Service) Trials() *trial.Service { return s.trial }

// SiteLocator — принадлежность площадок для встроенной реализации порта
// авторизации (authz.Locators.Site, R1.3.5): подключается в cmd/.
func (s *Service) SiteLocator() authz.ResourceLocator { return s.sites }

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

// ListTenants — port.Tenant.
func (s *Service) ListTenants(ctx context.Context, req port.ListTenantsRequest) (port.ListTenantsResponse, error) {
	return s.tenants.ListTenants(ctx, req)
}

// BlockTenant — port.Tenant.
func (s *Service) BlockTenant(ctx context.Context, req port.BlockTenantRequest) (port.BlockTenantResponse, error) {
	return s.tenants.BlockTenant(ctx, req)
}

// UnblockTenant — port.Tenant.
func (s *Service) UnblockTenant(ctx context.Context, req port.UnblockTenantRequest) (port.UnblockTenantResponse, error) {
	return s.tenants.UnblockTenant(ctx, req)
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

// CreateSite — port.Tenant.
func (s *Service) CreateSite(ctx context.Context, req port.CreateSiteRequest) (port.CreateSiteResponse, error) {
	return s.sites.CreateSite(ctx, req)
}

// RenameSite — port.Tenant.
func (s *Service) RenameSite(ctx context.Context, req port.RenameSiteRequest) (port.RenameSiteResponse, error) {
	return s.sites.RenameSite(ctx, req)
}

// ListSites — port.Tenant.
func (s *Service) ListSites(ctx context.Context, req port.ListSitesRequest) (port.ListSitesResponse, error) {
	return s.sites.ListSites(ctx, req)
}

// GetSite — port.Tenant.
func (s *Service) GetSite(ctx context.Context, req port.GetSiteRequest) (port.GetSiteResponse, error) {
	return s.sites.GetSite(ctx, req)
}

// DeleteSite — port.Tenant.
func (s *Service) DeleteSite(ctx context.Context, req port.DeleteSiteRequest) (port.DeleteSiteResponse, error) {
	return s.sites.DeleteSite(ctx, req)
}

// GrantSiteRole — port.Tenant.
func (s *Service) GrantSiteRole(ctx context.Context, req port.GrantSiteRoleRequest) (port.GrantSiteRoleResponse, error) {
	return s.roles.GrantSiteRole(ctx, req)
}

// RevokeSiteRole — port.Tenant.
func (s *Service) RevokeSiteRole(ctx context.Context, req port.RevokeSiteRoleRequest) (port.RevokeSiteRoleResponse, error) {
	return s.roles.RevokeSiteRole(ctx, req)
}

// ListSiteRoles — port.Tenant.
func (s *Service) ListSiteRoles(ctx context.Context, req port.ListSiteRolesRequest) (port.ListSiteRolesResponse, error) {
	return s.roles.ListSiteRoles(ctx, req)
}

// RequestDataExport — port.Tenant (port.DataRequests).
func (s *Service) RequestDataExport(ctx context.Context, req port.RequestDataExportRequest) (port.RequestDataExportResponse, error) {
	return s.requests.RequestDataExport(ctx, req)
}

// GetDataRequest — port.Tenant (port.DataRequests).
func (s *Service) GetDataRequest(ctx context.Context, req port.GetDataRequestRequest) (port.GetDataRequestResponse, error) {
	return s.requests.GetDataRequest(ctx, req)
}

// ListDataRequests — port.Tenant (port.DataRequests).
func (s *Service) ListDataRequests(ctx context.Context, req port.ListDataRequestsRequest) (port.ListDataRequestsResponse, error) {
	return s.requests.ListDataRequests(ctx, req)
}

// UpdateDataRequestStatus — port.Tenant (port.DataRequests).
func (s *Service) UpdateDataRequestStatus(ctx context.Context, req port.UpdateDataRequestStatusRequest) (port.UpdateDataRequestStatusResponse, error) {
	return s.requests.UpdateDataRequestStatus(ctx, req)
}

// RequestSubjectExport — port.Tenant (port.DataRequests, R1.5.5).
func (s *Service) RequestSubjectExport(ctx context.Context, req port.RequestSubjectRequest) (port.RequestSubjectResponse, error) {
	return s.requests.RequestSubjectExport(ctx, req)
}

// RequestSubjectDeletion — port.Tenant (port.DataRequests, R1.5.5): выход
// из организации — правилами участников (последний владелец остаётся).
func (s *Service) RequestSubjectDeletion(ctx context.Context, req port.RequestSubjectRequest) (port.RequestSubjectResponse, error) {
	return s.requests.RequestSubjectDeletion(ctx, req, s.members.LeaveTx)
}

// ReplayDeletion — port.Tenant (port.DataRequests, R1.5.4).
func (s *Service) ReplayDeletion(ctx context.Context, req port.ReplayDeletionRequest) (port.ReplayDeletionResponse, error) {
	return s.requests.ReplayDeletion(ctx, req)
}

// RequestDataDeletion — port.Tenant (port.DataRequests, R1.5.3).
func (s *Service) RequestDataDeletion(ctx context.Context, req port.RequestDataDeletionRequest) (port.RequestDataDeletionResponse, error) {
	return s.requests.RequestDataDeletion(ctx, req)
}

// PurgeTenantData — port.Tenant (port.DataRequests, R1.5.3).
func (s *Service) PurgeTenantData(ctx context.Context, req port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	return s.requests.PurgeTenantData(ctx, req)
}

// Проверка на этапе компиляции.
var _ port.Tenant = (*Service)(nil)
