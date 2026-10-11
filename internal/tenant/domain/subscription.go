package domain

import (
	"time"

	"github.com/google/uuid"
)

// SubscriptionStatus — состояние подписки; значения —
// alveola.tenant.v1.SubscriptionStatus без префикса.
type SubscriptionStatus string

// Состояния подписки.
const (
	// SubscriptionTrial — пробный период: подписка не оформлена, действует
	// пробный тариф (FR-42; SUBSCRIPTION_STATUS_TRIAL, R0.4.10).
	SubscriptionTrial SubscriptionStatus = "TRIAL"
	// SubscriptionPendingPayment — ожидает оплаты: пробный период истёк
	// без оформления подписки (14-pricing-model.md, раздел 3.1).
	SubscriptionPendingPayment SubscriptionStatus = "PENDING_PAYMENT"
	SubscriptionActive         SubscriptionStatus = "ACTIVE"
	SubscriptionPastDue        SubscriptionStatus = "PAST_DUE"
	SubscriptionCancelled      SubscriptionStatus = "CANCELLED"
)

// Subscription — подписка организации (alveola.tenant.v1.Subscription).
//
// До подключения оплаты (FR-39, R3) записи подписки нет — таблица
// tenants.subscriptions появится вместе с платёжным провайдером. Подписка
// здесь — представление тарифа и состояния организации (SubscriptionOf):
// идентификатор — идентификатор организации, провайдера и числа
// оплаченных устройств нет.
type Subscription struct {
	ID       uuid.UUID
	TenantID uuid.UUID
	Plan     Plan
	Status   SubscriptionStatus
	// PeriodStart, PeriodEnd — текущий период: для пробного периода — его
	// начало и окончание. Нулевые — период не определён.
	PeriodStart time.Time
	PeriodEnd   time.Time
}

// SubscriptionOf — подписка организации t до подключения оплаты:
//
//   - PENDING_VERIFICATION — пробный период, ещё не начатый: он
//     отсчитывается от подтверждения адреса владельца (FR-5), период не
//     определён;
//   - TRIAL — пробный период с окончанием TrialEndsAt и началом за
//     TrialPeriod до него;
//   - PENDING_PAYMENT — ожидает оплаты, период — истёкший пробный;
//   - ACTIVE (организация платного тарифа, созданная служебной командой),
//     SUSPENDED_NONPAYMENT и PENDING_DELETION — действующая, просроченная
//     и отменённая подписка без оплаченного периода: до R3 его негде
//     взять;
//   - BLOCKED_ADMIN — блокировка подписку не меняет: пробная для пробного
//     тарифа, иначе действующая.
func SubscriptionOf(t Tenant) Subscription {
	s := Subscription{ID: t.ID, TenantID: t.ID, Plan: t.Plan}
	switch t.Status {
	case StatusPendingVerification, StatusTrial:
		s.Status = SubscriptionTrial
	case StatusPendingPayment:
		s.Status = SubscriptionPendingPayment
	case StatusSuspendedNonpayment:
		s.Status = SubscriptionPastDue
	case StatusPendingDeletion:
		s.Status = SubscriptionCancelled
	case StatusBlockedAdmin:
		s.Status = SubscriptionActive
		if t.Plan == PlanTrial {
			s.Status = SubscriptionTrial
		}
	case StatusActive:
		s.Status = SubscriptionActive
	default:
		// Статуса вне перечня таблица не допускает (tenants_status_check).
		s.Status = SubscriptionActive
	}
	if (s.Status == SubscriptionTrial || s.Status == SubscriptionPendingPayment) && !t.TrialEndsAt.IsZero() {
		s.PeriodEnd = t.TrialEndsAt.UTC()
		s.PeriodStart = s.PeriodEnd.Add(-TrialPeriod)
	}
	return s
}
