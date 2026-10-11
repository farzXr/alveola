package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Доменные ошибки модуля (00-conventions.md, раздел 8). Вид apperr им
// присваивает прикладной слой.
var (
	// ErrTenantNotFound — организации нет либо она вне контекста
	// транзакции. Ответ для чужой и несуществующей организации одинаков
	// (FR-51).
	ErrTenantNotFound = errors.New("tenant: организация не найдена")
	// ErrInvalidName — пустое имя организации.
	ErrInvalidName = errors.New("tenant: имя организации не задано")
	// ErrUnknownPlan — тариф не из перечня alveola.common.v1.Plan.
	ErrUnknownPlan = errors.New("tenant: неизвестный тариф")
)

// Plan — тарифный план; значения — alveola.common.v1.Plan без префикса.
type Plan string

// Тарифы (14-pricing-model.md, раздел 2).
const (
	PlanTrial      Plan = "TRIAL"
	PlanBasic      Plan = "BASIC"
	PlanPro        Plan = "PRO"
	PlanEnterprise Plan = "ENTERPRISE"
)

// Plans — все тарифы в порядке перечисления контракта.
var Plans = []Plan{PlanTrial, PlanBasic, PlanPro, PlanEnterprise}

// ParsePlan разбирает тариф без учёта регистра: «trial» (OpenAPI,
// командная строка) и «TRIAL» (хранилище, gRPC) — одно значение.
func ParsePlan(s string) (Plan, error) {
	p := Plan(strings.ToUpper(strings.TrimSpace(s)))
	for _, known := range Plans {
		if p == known {
			return p, nil
		}
	}
	return "", fmt.Errorf("%w: %q", ErrUnknownPlan, s)
}

// Status — статус организации; значения — alveola.tenant.v1.TenantStatus
// без префикса (14-pricing-model.md, раздел 3.1).
type Status string

// Статусы организации.
const (
	StatusPendingVerification Status = "PENDING_VERIFICATION"
	StatusTrial               Status = "TRIAL"
	StatusActive              Status = "ACTIVE"
	StatusSuspendedNonpayment Status = "SUSPENDED_NONPAYMENT"
	StatusBlockedAdmin        Status = "BLOCKED_ADMIN"
	StatusPendingDeletion     Status = "PENDING_DELETION"
)

// TrialPeriod — длительность пробного периода (FR-42; 14-pricing-model.md,
// раздел 3).
const TrialPeriod = 14 * 24 * time.Hour

// Tenant — организация: строка tenants.tenants (06-data-contracts.md,
// раздел 4.1) и сообщение alveola.tenant.v1.Tenant.
type Tenant struct {
	ID     uuid.UUID
	Name   string
	Plan   Plan
	Status Status
	// Override — индивидуальное расширение лимитов; nil — не задано.
	Override *LimitOverride
	// TrialEndsAt — окончание пробного периода; нулевое — не задано.
	TrialEndsAt time.Time
	CreatedAt   time.Time
	// DeletionScheduledAt — плановое удаление данных после отмены
	// подписки; нулевое — не запланировано.
	DeletionScheduledAt time.Time
}

// NewTenant создаёт организацию с идентификатором id в момент now.
//
// Пробный тариф открывает пробный период: статус TRIAL и окончание через
// TrialPeriod. Платные тарифы — статус ACTIVE. Статус
// PENDING_VERIFICATION (организация до подтверждения адреса владельца,
// FR-5) появится вместе с регистрацией (R0.4.3): служебному созданию
// организации подтверждать нечего.
func NewTenant(id uuid.UUID, name string, plan Plan, now time.Time) (Tenant, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Tenant{}, ErrInvalidName
	}
	if _, err := ParsePlan(string(plan)); err != nil {
		return Tenant{}, err
	}
	t := Tenant{ID: id, Name: name, Plan: plan, Status: StatusActive, CreatedAt: now.UTC()}
	if plan == PlanTrial {
		t.Status = StatusTrial
		t.TrialEndsAt = t.CreatedAt.Add(TrialPeriod)
	}
	return t, nil
}
