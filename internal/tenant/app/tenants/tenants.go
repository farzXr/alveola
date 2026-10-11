// Package tenants — сценарии жизненного цикла организации: создание,
// регистрация с подтверждением адреса владельца, чтение
// (alveola.tenant.v1.TenantService: CreateTenant, ConfirmOwnerEmail,
// GetTenant). Переходы статуса по сроку (R0.4.4) и оплате (R3)
// добавляются сюда же.
package tenants

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/app/members"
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
	// UpdateStatus сохраняет статус и окончание пробного периода.
	UpdateStatus(ctx context.Context, tx pgx.Tx, t domain.Tenant) error
}

// MemberWriter — участники организации (исходящий порт; реализация —
// internal/tenant/adapter/repo.MemberRepo).
type MemberWriter interface {
	// Insert добавляет участника; domain.ErrUserHasTenant — пользователь
	// уже состоит в организации.
	Insert(ctx context.Context, tx pgx.Tx, m domain.Member) error
	// Get — участник организации контекста; domain.ErrMemberNotFound.
	Get(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (domain.Member, error)
}

// Service — создание и чтение организаций.
type Service struct {
	pool    *pg.Pool
	repo    Repository
	members MemberWriter
	events  msgbus.Publisher
	// relations — роль владельца в движке авторизации (R1.3.2).
	relations members.Relations
	emails    members.Emails
	clock     clock.Clock
}

// New возвращает сервис. events — публикатор исходящей таблицы
// tenants.outbox (событие tenant.member.changed при регистрации),
// relations — запись отношения владельца в ту же таблицу (R1.3.2), emails —
// поле адреса владельца (R0.10.8; nil — регистрация с владельцем
// недоступна, служебное создание организации — доступно).
func New(pool *pg.Pool, repo Repository, mw MemberWriter, events msgbus.Publisher, relations members.Relations,
	emails members.Emails, clk clock.Clock) *Service {
	return &Service{pool: pool, repo: repo, members: mw, events: events, relations: relations, emails: emails, clock: clk}
}

// CreateTenant создаёт организацию. Идентификатор — UUIDv7, присваивает
// сервис. Вставка выполняется в транзакции с контекстом НОВОЙ
// организации: политика WITH CHECK пропускает ровно эту строку, и
// служебная роль не нужна. С владельцем (req.OwnerUserID) — регистрация
// (register).
func (s *Service) CreateTenant(ctx context.Context, req port.CreateTenantRequest) (port.CreateTenantResponse, error) {
	if req.OwnerUserID != uuid.Nil {
		return s.register(ctx, req)
	}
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

// register — регистрация организации пользователем (FR-1, US-101): в
// одной транзакции организация в PENDING_VERIFICATION, её владелец
// (tenants.users, OWNER), отношение organization:T#owner@user:U для
// движка авторизации (R1.3.2) и событие tenant.member.changed (ADDED). По
// событию Identity & Access привязывает учётную запись владельца к
// организации (атрибут tenant_id у провайдера) и просит провайдера
// отправить письмо подтверждения адреса (FR-5).
func (s *Service) register(ctx context.Context, req port.CreateTenantRequest) (port.CreateTenantResponse, error) {
	if req.Plan != "" && req.Plan != domain.PlanTrial {
		return port.CreateTenantResponse{}, &apperr.Error{Kind: apperr.Invalid, Err: domain.ErrUnknownPlan,
			Violations: []apperr.Violation{{Pointer: "/plan", Detail: "при регистрации доступен только пробный тариф", Code: "invalid-enum"}}}
	}
	id, err := uuid.NewV7()
	if err != nil {
		return port.CreateTenantResponse{}, fmt.Errorf("tenant: идентификатор организации: %w", err)
	}
	now := s.clock.Now()
	t, err := domain.NewRegisteredTenant(id, req.Name, now)
	if err != nil {
		return port.CreateTenantResponse{}, invalid(err)
	}
	owner, err := domain.NewOwner(id, req.OwnerUserID, req.OwnerEmail, req.OwnerDisplayName, now)
	if err != nil {
		return port.CreateTenantResponse{}, invalid(err)
	}
	// Адрес владельца — шифротекстом и имитовставкой (FR-28c, R0.10.8),
	// до транзакции: ключ организации создаётся хранилищем ключей в
	// собственной транзакции, и строки организации для этого не нужно.
	if owner.SealedEmail, err = members.SealEmail(ctx, s.emails, id, owner.UserID, owner.Email); err != nil {
		return port.CreateTenantResponse{}, err
	}
	payload, err := json.Marshal(port.TenantMemberChanged{
		TenantID: id, UserID: owner.UserID, ChangeKind: port.MemberAdded,
		OrgRole: owner.Role, ChangedAt: msgbus.At(now),
	})
	if err != nil {
		return port.CreateTenantResponse{}, fmt.Errorf("tenant: тело события: %w", err)
	}
	err = s.pool.InTenantTx(ctx, id, func(tx pgx.Tx) error {
		if err := s.repo.Insert(ctx, tx, t); err != nil {
			return err
		}
		if err := s.members.Insert(ctx, tx, owner); err != nil {
			return err
		}
		if err := s.relations.SetOrgRole(ctx, tx, id, owner.UserID, authz.OrgRole(owner.Role)); err != nil {
			return err
		}
		return s.events.Publish(ctx, tx, msgbus.Event{
			Topic: port.TopicTenantMemberChanged, Type: port.EventTypeTenantMemberChanged,
			TenantID: id, Key: msgbus.PartitionKey(id, uuid.Nil), Payload: payload, OccurredAt: now,
		})
	})
	if errors.Is(err, domain.ErrUserHasTenant) {
		return port.CreateTenantResponse{}, apperr.Wrap(apperr.Conflict, err)
	}
	if err != nil {
		return port.CreateTenantResponse{}, fmt.Errorf("tenant: регистрация организации: %w", err)
	}
	return port.CreateTenantResponse{Tenant: Info(t)}, nil
}

// ConfirmOwnerEmail — адрес владельца подтверждён (FR-5): организация
// из PENDING_VERIFICATION переходит в TRIAL, пробный период начинается
// сейчас; в той же транзакции — событие tenant.status.changed (R0.4.4). Вызывающий — не участник — apperr.NotFound (для него
// организации не существует, FR-51), участник не владелец —
// apperr.Forbidden.
func (s *Service) ConfirmOwnerEmail(ctx context.Context, req port.ConfirmOwnerEmailRequest) (port.ConfirmOwnerEmailResponse, error) {
	if req.TenantID == uuid.Nil || req.UserID == uuid.Nil {
		return port.ConfirmOwnerEmailResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "организация и пользователь обязательны", Code: "required",
		})
	}
	var (
		t       domain.Tenant
		changed bool
	)
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		if t, err = s.repo.Current(ctx, tx); err != nil {
			return err
		}
		m, err := s.members.Get(ctx, tx, req.UserID)
		if err != nil {
			return err
		}
		if m.Role != domain.RoleOwner || m.Status != domain.MemberActive {
			return domain.ErrNotOwner
		}
		previous, now := t.Status, s.clock.Now()
		if changed = t.ConfirmOwnerEmail(now); !changed {
			return nil
		}
		if err := s.repo.UpdateStatus(ctx, tx, t); err != nil {
			return err
		}
		return PublishStatusChanged(ctx, tx, s.events, t, previous, now)
	})
	switch {
	case errors.Is(err, domain.ErrTenantNotFound), errors.Is(err, domain.ErrMemberNotFound):
		return port.ConfirmOwnerEmailResponse{}, apperr.Wrap(apperr.NotFound, err)
	case errors.Is(err, domain.ErrNotOwner):
		return port.ConfirmOwnerEmailResponse{}, apperr.Wrap(apperr.Forbidden, err)
	case err != nil:
		return port.ConfirmOwnerEmailResponse{}, fmt.Errorf("tenant: подтверждение адреса владельца: %w", err)
	}
	return port.ConfirmOwnerEmailResponse{Tenant: Info(t), Confirmed: changed}, nil
}

// PublishStatusChanged публикует tenant.status.changed в транзакции tx
// смены статуса организации t (с previous): копия статуса у устройств
// (devices.tenant_status, И-4) и Notifications узнают о смене тем же
// путём, что о любом событии модуля.
func PublishStatusChanged(ctx context.Context, tx pgx.Tx, events msgbus.Publisher, t domain.Tenant, previous domain.Status, now time.Time) error {
	payload, err := json.Marshal(port.TenantStatusChanged{
		TenantID: t.ID, Status: t.Status, PreviousStatus: previous, Plan: t.Plan, ChangedAt: msgbus.At(now),
	})
	if err != nil {
		return fmt.Errorf("tenant: тело события: %w", err)
	}
	return events.Publish(ctx, tx, msgbus.Event{
		Topic: port.TopicTenantStatusChanged, Type: port.EventTypeTenantStatusChanged,
		TenantID: t.ID, Key: msgbus.PartitionKey(t.ID, uuid.Nil), Payload: payload, OccurredAt: now,
	})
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
	case errors.Is(err, domain.ErrInvalidEmail):
		v = apperr.Violation{Pointer: "/ownerEmail", Detail: "неверный адрес электронной почты", Code: "invalid-format"}
	default:
		return err
	}
	return &apperr.Error{Kind: apperr.Invalid, Err: err, Violations: []apperr.Violation{v}}
}
