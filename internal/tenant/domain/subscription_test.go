package domain

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Подписка до оплаты (R0.4.10): пробный период — с границами, не начатый
// пробный период — без них; истёкший — ожидает оплаты с границами
// истёкшего; платный тариф без оплаты — действующая подписка без периода.
func TestSubscriptionOf(t *testing.T) {
	t.Parallel()
	registered, err := NewRegisteredTenant(uuid.New(), "Гимназия", now)
	require.NoError(t, err)
	s := SubscriptionOf(registered)
	assert.Equal(t, Subscription{ID: registered.ID, TenantID: registered.ID, Plan: PlanTrial, Status: SubscriptionTrial}, s,
		"адрес владельца не подтверждён — период не начат")

	trial := registered
	require.True(t, trial.ConfirmOwnerEmail(now.Add(time.Hour)))
	s = SubscriptionOf(trial)
	assert.Equal(t, SubscriptionTrial, s.Status)
	assert.Equal(t, now.Add(time.Hour), s.PeriodStart)
	assert.Equal(t, now.Add(time.Hour+TrialPeriod), s.PeriodEnd)

	expired := trial
	require.True(t, expired.ExpireTrial(now.Add(30*24*time.Hour)))
	s = SubscriptionOf(expired)
	assert.Equal(t, SubscriptionPendingPayment, s.Status)
	assert.Equal(t, trial.TrialEndsAt, s.PeriodEnd, "период — истёкший пробный")

	paid, err := NewTenant(uuid.New(), "Завод", PlanPro, now)
	require.NoError(t, err)
	s = SubscriptionOf(paid)
	assert.Equal(t, SubscriptionActive, s.Status)
	assert.Equal(t, PlanPro, s.Plan)
	assert.True(t, s.PeriodStart.IsZero() && s.PeriodEnd.IsZero(), "оплаченного периода до R3 нет")

	for status, want := range map[Status]SubscriptionStatus{
		StatusSuspendedNonpayment: SubscriptionPastDue,
		StatusPendingDeletion:     SubscriptionCancelled,
		StatusBlockedAdmin:        SubscriptionActive,
	} {
		p := paid
		p.Status = status
		assert.Equal(t, want, SubscriptionOf(p).Status, status)
	}
	blocked := trial
	blocked.Status = StatusBlockedAdmin
	assert.Equal(t, SubscriptionTrial, SubscriptionOf(blocked).Status, "блокировка пробную подписку не меняет")
}
