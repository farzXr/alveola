// Package quota — пределы тарифа организации (C4 L4
// 10e/07-quota-service.puml). Сервис отдаёт ПРЕДЕЛ, а занятое считает
// владелец объектов (решение Р-11): правила — Monitoring & Rules,
// устройства — Device Identity. Проверки квот устройств, пользователей и
// площадок (CheckDeviceQuota и др.) добавят задачи R0.4.11 и R0.5.2.
package quota

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/app/tenants"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

// TenantReader — чтение организации контекста транзакции (исходящий
// порт; реализация — internal/tenant/adapter/repo).
type TenantReader interface {
	Current(ctx context.Context, tx pgx.Tx) (domain.Tenant, error)
}

// Service — пределы тарифа.
type Service struct {
	pool  *pg.Pool
	repo  TenantReader
	plans domain.PlanCatalog
	clock clock.Clock
}

// New возвращает сервис с тарифной таблицей plans. Часы — зависимость, а
// не деталь: сравнение срока расширения с текущим моментом — часть
// решения, и тест обязан временем управлять (10e/07, overrideExpiryRule).
func New(pool *pg.Pool, repo TenantReader, plans domain.PlanCatalog, clk clock.Clock) *Service {
	return &Service{pool: pool, repo: repo, plans: plans, clock: clk}
}

// GetPlanLimits возвращает эффективные пределы организации req.TenantID.
func (s *Service) GetPlanLimits(ctx context.Context, req port.GetPlanLimitsRequest) (port.GetPlanLimitsResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.GetPlanLimitsResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "идентификатор организации не задан", Code: "required",
		})
	}
	var t domain.Tenant
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		t, err = s.repo.Current(ctx, tx)
		return err
	})
	if err != nil {
		return port.GetPlanLimitsResponse{}, tenants.NotFound(err)
	}
	eff, err := s.plans.For(t.Plan, t.Override, s.clock.Now())
	if err != nil {
		return port.GetPlanLimitsResponse{}, err
	}
	return port.GetPlanLimitsResponse{
		Plan:                 eff.Plan,
		DeviceLimit:          eff.Devices,
		RulesPerDeviceLimit:  eff.RulesPerDevice,
		UserLimit:            eff.Users,
		SiteLimit:            eff.Sites,
		HistoryRetentionDays: eff.RetentionDays,
		AvailableChannels:    slices.Clone(eff.Channels),
		SMSQuotaPerMonth:     eff.SMSQuotaPerMonth,
		LimitsOverridden:     eff.Overridden,
		OverrideExpiresAt:    eff.OverrideExpiresAt,
	}, nil
}
