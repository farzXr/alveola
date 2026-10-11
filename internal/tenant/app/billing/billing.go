// Package billing — подписка организации (C4 L4
// 10e/09-subscription-manager.puml).
//
// Объём R0 (R0.4.10) — чтение подписки: оплаты нет до R3, и подписка —
// представление тарифа и состояния организации (domain.SubscriptionOf).
// Оформление, смена тарифа, отмена и возобновление (Subscribe, ChangePlan,
// платёжный провайдер, правила pro-rata и понижения тарифа) добавит R3 —
// вместе с таблицей tenants.subscriptions.
package billing

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/app/tenants"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

// TenantReader — организация контекста транзакции (исходящий порт;
// реализация — internal/tenant/adapter/repo.TenantRepo).
type TenantReader interface {
	Current(ctx context.Context, tx pgx.Tx) (domain.Tenant, error)
}

// Service — подписки организаций.
type Service struct {
	pool *pg.Pool
	repo TenantReader
}

// New собирает сервис.
func New(pool *pg.Pool, repo TenantReader) *Service {
	return &Service{pool: pool, repo: repo}
}

// GetSubscription — port.Tenant (FR-39; US-209). Право читать подписку
// (только Owner, FR-9) проверяет Gateway до вызова: здесь — организация
// контекста транзакции, чужая и несуществующая неразличимы
// (apperr.NotFound).
func (s *Service) GetSubscription(ctx context.Context, req port.GetSubscriptionRequest) (port.GetSubscriptionResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.GetSubscriptionResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "идентификатор организации не задан", Code: "required",
		})
	}
	var t domain.Tenant
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		t, err = s.repo.Current(ctx, tx)
		return err
	})
	if err != nil {
		return port.GetSubscriptionResponse{}, tenants.NotFound(err)
	}
	sub := domain.SubscriptionOf(t)
	return port.GetSubscriptionResponse{Subscription: port.SubscriptionInfo{
		SubscriptionID: sub.ID,
		TenantID:       sub.TenantID,
		Plan:           sub.Plan,
		Status:         sub.Status,
		PeriodStart:    sub.PeriodStart,
		PeriodEnd:      sub.PeriodEnd,
	}}, nil
}
