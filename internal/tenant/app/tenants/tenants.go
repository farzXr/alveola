// Package tenants — сценарии жизненного цикла организации: создание и
// чтение (alveola.tenant.v1.TenantService: CreateTenant, GetTenant).
//
// Регистрация с подтверждением адреса владельца (R0.4.3) и переходы
// статуса (R0.4.4, R1) добавляются сюда же.
package tenants

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

// Repository — хранилище организаций (исходящий порт, реализация —
// internal/tenant/adapter/repo). Организация в аргументах не передаётся:
// она задана контекстом транзакции и применяется политикой RLS
// (10e/12-repository.puml, noTenantArgRule).
type Repository interface {
	// Insert добавляет организацию в транзакции с её контекстом.
	Insert(ctx context.Context, tx pgx.Tx, t domain.Tenant) error
	// Current возвращает организацию контекста транзакции;
	// domain.ErrTenantNotFound, если её нет.
	Current(ctx context.Context, tx pgx.Tx) (domain.Tenant, error)
}

// Service — создание и чтение организаций.
type Service struct {
	pool  *pg.Pool
	repo  Repository
	clock clock.Clock
}

// New возвращает сервис.
func New(pool *pg.Pool, repo Repository, clk clock.Clock) *Service {
	return &Service{pool: pool, repo: repo, clock: clk}
}

// CreateTenant создаёт организацию. Идентификатор — UUIDv7, присваивает
// сервис. Вставка выполняется в транзакции с контекстом НОВОЙ
// организации: политика WITH CHECK пропускает ровно эту строку, и
// служебная роль не нужна.
func (s *Service) CreateTenant(ctx context.Context, req port.CreateTenantRequest) (port.CreateTenantResponse, error) {
	plan := req.Plan
	if plan == "" {
		plan = domain.PlanTrial
	}
	id, err := uuid.NewV7()
	if err != nil {
		return port.CreateTenantResponse{}, fmt.Errorf("tenant: идентификатор организации: %w", err)
	}
	t, err := domain.NewTenant(id, req.Name, plan, s.clock.Now())
	if err != nil {
		return port.CreateTenantResponse{}, invalid(err)
	}
	if err := s.pool.InTenantTx(ctx, id, func(tx pgx.Tx) error {
		return s.repo.Insert(ctx, tx, t)
	}); err != nil {
		return port.CreateTenantResponse{}, fmt.Errorf("tenant: создание организации: %w", err)
	}
	return port.CreateTenantResponse{Tenant: Info(t)}, nil
}

// GetTenant возвращает организацию req.TenantID.
func (s *Service) GetTenant(ctx context.Context, req port.GetTenantRequest) (port.GetTenantResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.GetTenantResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "идентификатор организации не задан", Code: "required",
		})
	}
	var t domain.Tenant
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		t, err = s.repo.Current(ctx, tx)
		return err
	})
	if err != nil {
		return port.GetTenantResponse{}, NotFound(err)
	}
	return port.GetTenantResponse{Tenant: Info(t)}, nil
}

// Info — представление организации в контракте порта.
func Info(t domain.Tenant) port.TenantInfo {
	return port.TenantInfo{
		TenantID:            t.ID,
		Name:                t.Name,
		Plan:                t.Plan,
		Status:              t.Status,
		CreatedAt:           t.CreatedAt,
		TrialEndsAt:         t.TrialEndsAt,
		DeletionScheduledAt: t.DeletionScheduledAt,
	}
}

// NotFound присваивает domain.ErrTenantNotFound вид apperr.NotFound;
// прочие ошибки возвращаются как есть.
func NotFound(err error) error {
	if errors.Is(err, domain.ErrTenantNotFound) {
		return apperr.Wrap(apperr.NotFound, err)
	}
	return err
}

// invalid присваивает ошибке проверки входа вид apperr.Invalid с полем
// нарушения: доменная причина остаётся доступной через errors.Is, а
// Gateway получает поле ошибки через apperr.ViolationsOf.
func invalid(err error) error {
	var v apperr.Violation
	switch {
	case errors.Is(err, domain.ErrInvalidName):
		v = apperr.Violation{Pointer: "/name", Detail: "имя организации не задано", Code: "required"}
	case errors.Is(err, domain.ErrUnknownPlan):
		v = apperr.Violation{Pointer: "/plan", Detail: "неизвестный тариф", Code: "invalid-enum"}
	default:
		return err
	}
	return &apperr.Error{Kind: apperr.Invalid, Err: err, Violations: []apperr.Violation{v}}
}
