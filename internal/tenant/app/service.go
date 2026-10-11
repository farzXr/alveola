package app

import (
	"context"
	"log/slog"

	"alveola/internal/platform/authz"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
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
	trial.Scanner
}

// MemberRepository — хранилище участников. Реализация —
// internal/tenant/adapter/repo.MemberRepo.
type MemberRepository interface {
	tenants.MemberWriter
	members.Repository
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
}

// New собирает сервис модуля с тарифной таблицей plans. events —
// публикатор исходящей таблицы tenants.outbox.
func New(pool *pg.Pool, repo Repository, memberRepo MemberRepository, plans domain.PlanCatalog,
	events msgbus.Publisher, clk clock.Clock, logger *slog.Logger) *Service {
	return &Service{
		tenants: tenants.New(pool, repo, memberRepo, events, clk),
		quota:   quota.New(pool, repo, plans, clk),
		members: members.New(pool, memberRepo),
		trial:   trial.New(pool, repo, repo, events, clk, logger),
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

// Проверка на этапе компиляции.
var _ port.Tenant = (*Service)(nil)
