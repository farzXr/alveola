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
	// StatusReason — основание текущего статуса: причина блокировки,
	// введённая сотрудником (FR-33); пусто — основания нет (R1.4.3).
	StatusReason string
	// BlockedFrom — статус до административной блокировки; пусто — не
	// заблокирована (R1.4.3).
	BlockedFrom Status
}

// Ошибки административной блокировки (FR-33, FR-33a; R1.4.3).
var (
	// ErrNotBlockable — организацию в этом статусе заблокировать нельзя:
	// ожидающая удаления уже не обслуживается, и блокировка подменила бы
	// статус, по которому её данные удаляются (BR-20).
	ErrNotBlockable = errors.New("tenant: организацию в этом статусе заблокировать нельзя")
	// ErrNotBlocked — снимается блокировка с организации, не
	// заблокированной администратором: приостановка за неоплату снимается
	// оплатой, а не сотрудником (FR-33a).
	ErrNotBlocked = errors.New("tenant: организация не заблокирована администратором")
	// ErrNoReason — блокировка и её снятие без основания: неотличимы от
	// ошибки оператора (10j/04, BlockInput).
	ErrNoReason = errors.New("tenant: основание блокировки не указано")
)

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

// Block — административная блокировка за нарушение условий
// использования (FR-33) с основанием reason: статус
// BLOCKED_ADMIN, прежний статус запоминается для снятия. Уже
// заблокированная — без изменений (changed = false): повтор блокировки не
// подменяет основание первой. Ожидающая удаления — ErrNotBlockable.
func (t *Tenant) Block(reason string) (changed bool, err error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return false, ErrNoReason
	}
	switch t.Status {
	case StatusBlockedAdmin:
		return false, nil
	case StatusPendingDeletion:
		return false, ErrNotBlockable
	case StatusPendingVerification, StatusTrial, StatusActive, StatusPendingPayment, StatusSuspendedNonpayment:
	}
	t.BlockedFrom, t.Status, t.StatusReason = t.Status, StatusBlockedAdmin, reason
	return true, nil
}

// Unblock снимает административную блокировку решением сотрудника
// (FR-33a) в момент now: организация возвращается в статус до блокировки.
// Если до блокировки шёл пробный период и он истёк за время блокировки —
// PENDING_PAYMENT, как при истечении без блокировки (ExpireTrial).
// Приостановленная за неоплату остаётся приостановленной: снятие
// блокировки оплату не заменяет («и наоборот»). Не заблокированная
// администратором — ErrNotBlocked.
func (t *Tenant) Unblock(now time.Time) error {
	if t.Status != StatusBlockedAdmin || t.BlockedFrom == "" {
		return ErrNotBlocked
	}
	t.Status, t.BlockedFrom, t.StatusReason = t.BlockedFrom, "", ""
	t.ExpireTrial(now)
	return nil
}

// Reinstate — поступление оплаты (FR-43; вызывающий — обработка платежа
// R3, HandlePaymentEvent): приостановленная за неоплату и ожидающая оплаты
// организация становится активной. Административную блокировку оплата НЕ
// снимает (FR-33a, US-703): у заблокированной меняется только статус, в
// который её вернёт снятие блокировки сотрудником, — оплата погасила
// неоплату, а нарушение условий остаётся. changed — статус организации
// изменился. Тариф после оплаты выставляет обработка платежа (R3).
func (t *Tenant) Reinstate() (changed bool) {
	switch {
	case t.Status == StatusSuspendedNonpayment || t.Status == StatusPendingPayment:
		t.Status = StatusActive
		return true
	case t.Status == StatusBlockedAdmin &&
		(t.BlockedFrom == StatusSuspendedNonpayment || t.BlockedFrom == StatusPendingPayment):
		t.BlockedFrom = StatusActive
	}
	return false
}

// ScheduleDeletion переводит организацию в ожидание удаления данных
// (заявка на удаление, FR-47; R1.5.3) со сроком at: приём показаний и
// изменения прекращаются (tenantctx — только чтение и заявка на
// выгрузку; реестр устройств — приём закрыт), пока сага удаляет данные.
// Уже ожидающая удаления — без изменений (changed = false). Пробному
// тарифу без окончания пробного периода (адрес владельца не подтверждён)
// оно проставляется моментом now — ограничение tenants_trial_ends_check.
// Административная блокировка заменяется ожиданием удаления: статус до
// блокировки и основание сбрасываются (tenants_blocked_from_check). Заявку
// заблокированная не подаёт (datareq.RequestDataDeletion), но повтор
// удаления после восстановления копии (R1.5.4) застаёт организацию такой,
// какой она была в копии, — в том числе заблокированной.
func (t *Tenant) ScheduleDeletion(at, now time.Time) (changed bool) {
	if t.Status == StatusPendingDeletion {
		return false
	}
	t.Status, t.DeletionScheduledAt = StatusPendingDeletion, at.UTC()
	t.BlockedFrom, t.StatusReason = "", ""
	if t.Plan == PlanTrial && t.TrialEndsAt.IsZero() {
		t.TrialEndsAt = now.UTC()
	}
	return true
}
