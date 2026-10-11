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
	// StatusPendingPayment — «ожидает оплаты»: пробный период истёк без
	// оформления подписки (FR-42, R0.4.4).
	StatusPendingPayment      Status = "PENDING_PAYMENT"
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

// NewTenant создаёт организацию с идентификатором id в момент now —
// служебное создание (подкоманда alveola tenant create, R0.3.1):
// подтверждать адрес некому, владельца нет.
//
// Пробный тариф открывает пробный период: статус TRIAL и окончание через
// TrialPeriod. Платные тарифы — статус ACTIVE.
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

// NewRegisteredTenant — организация, зарегистрированная пользователем
// (FR-1, R0.4.3): пробный тариф, статус PENDING_VERIFICATION до
// подтверждения адреса владельца (FR-5). Пробный период ещё не начат —
// он отсчитывается от подтверждения (14-pricing-model.md, раздел 3.1), и
// TrialEndsAt пусто. Тариф при регистрации фиксирован: платный выбирался
// бы без оплаты (createOrganization).
func NewRegisteredTenant(id uuid.UUID, name string, now time.Time) (Tenant, error) {
	t, err := NewTenant(id, name, PlanTrial, now)
	if err != nil {
		return Tenant{}, err
	}
	t.Status = StatusPendingVerification
	t.TrialEndsAt = time.Time{}
	return t, nil
}

// ConfirmOwnerEmail — адрес владельца подтверждён в момент now:
// PENDING_VERIFICATION → TRIAL с окончанием пробного периода через
// TrialPeriod (FR-5, FR-42). Организация в другом статусе не меняется:
// changed = false (подтверждение приходит при каждом входе владельца).
func (t *Tenant) ConfirmOwnerEmail(now time.Time) (changed bool) {
	if t.Status != StatusPendingVerification {
		return false
	}
	t.Status = StatusTrial
	t.TrialEndsAt = now.UTC().Add(TrialPeriod)
	return true
}

// ExpireTrial — пробный период истёк к моменту now: TRIAL →
// PENDING_PAYMENT, а не платный тариф и не блокировка (FR-42;
// 14-pricing-model.md, раздел 3: перевод на платный тариф без платёжного
// метода — акцепт без согласия). Тариф остаётся пробным — его пределы
// действуют до оплаты, собранные данные хранятся по сроку пробного
// тарифа. Организация в другом статусе либо с неистёкшим периодом не
// меняется: changed = false.
func (t *Tenant) ExpireTrial(now time.Time) (changed bool) {
	if t.Status != StatusTrial || t.TrialEndsAt.IsZero() || now.Before(t.TrialEndsAt) {
		return false
	}
	t.Status = StatusPendingPayment
	return true
}
