package app

import (
	"context"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/app/quota"
	"alveola/internal/tenant/app/tenants"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

// Repository — хранилище модуля: объединение исходящих портов
// прикладных сервисов. Реализация — internal/tenant/adapter/repo.TenantRepo.
type Repository interface {
	tenants.Repository
	quota.TenantReader
}

// Service реализует входящий порт port.Tenant внутри процесса (R0–R1;
// go-module-structure.md, раздел 2.1): методы порта распределены по
// прикладным сервисам, как компоненты на диаграммах 10e, а Service
// направляет вызов нужному. На R2 тот же порт реализует gRPC-клиент.
type Service struct {
	tenants *tenants.Service
	quota   *quota.Service
}

// New собирает сервис модуля с тарифной таблицей plans.
func New(pool *pg.Pool, repo Repository, plans domain.PlanCatalog, clk clock.Clock) *Service {
	return &Service{
		tenants: tenants.New(pool, repo, clk),
		quota:   quota.New(pool, repo, plans, clk),
	}
}

// CreateTenant — port.Tenant.
func (s *Service) CreateTenant(ctx context.Context, req port.CreateTenantRequest) (port.CreateTenantResponse, error) {
	return s.tenants.CreateTenant(ctx, req)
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
