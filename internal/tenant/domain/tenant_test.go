package domain

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var now = time.Date(2026, 10, 1, 9, 30, 0, 0, time.UTC)

func TestNewTenant_TrialOpensTrialPeriod(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	tn, err := NewTenant(id, "  Школа № 5  ", PlanTrial, now)
	require.NoError(t, err)
	assert.Equal(t, id, tn.ID)
	assert.Equal(t, "Школа № 5", tn.Name, "пробелы по краям отброшены")
	assert.Equal(t, StatusTrial, tn.Status)
	assert.Equal(t, now.Add(14*24*time.Hour), tn.TrialEndsAt, "пробный период — 14 дней (FR-42)")
	assert.Nil(t, tn.Override)
}

func TestNewTenant_PaidPlanIsActive(t *testing.T) {
	t.Parallel()
	tn, err := NewTenant(uuid.New(), "Поликлиника", PlanPro, now)
	require.NoError(t, err)
	assert.Equal(t, StatusActive, tn.Status)
	assert.True(t, tn.TrialEndsAt.IsZero())
}

func TestNewTenant_Rejects(t *testing.T) {
	t.Parallel()
	_, err := NewTenant(uuid.New(), "   ", PlanTrial, now)
	require.ErrorIs(t, err, ErrInvalidName)
	_, err = NewTenant(uuid.New(), "x", Plan("GOLD"), now)
	require.ErrorIs(t, err, ErrUnknownPlan)
}

func TestParsePlan(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]Plan{
		"trial": PlanTrial, "BASIC": PlanBasic, " Pro ": PlanPro, "enterprise": PlanEnterprise,
	} {
		got, err := ParsePlan(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	_, err := ParsePlan("free")
	require.ErrorIs(t, err, ErrUnknownPlan)
}

// Административная блокировка (FR-33): из любого рабочего статуса —
// BLOCKED_ADMIN с основанием и прежним статусом; повтор — без изменений
// и без подмены основания; ожидающая удаления и блокировка без основания
// — отказ.
func TestTenant_Block(t *testing.T) {
	t.Parallel()
	for _, from := range []Status{StatusPendingVerification, StatusTrial, StatusActive, StatusPendingPayment, StatusSuspendedNonpayment} {
		tn := Tenant{Status: from}
		changed, err := tn.Block("  рассылка спама  ")
		require.NoError(t, err, from)
		assert.True(t, changed, from)
		assert.Equal(t, StatusBlockedAdmin, tn.Status, from)
		assert.Equal(t, from, tn.BlockedFrom, from)
		assert.Equal(t, "рассылка спама", tn.StatusReason)
		again, err := tn.Block("другое основание")
		require.NoError(t, err)
		assert.False(t, again, "повтор блокировки")
		assert.Equal(t, "рассылка спама", tn.StatusReason, "основание первой блокировки сохраняется")
	}
	deleting := Tenant{Status: StatusPendingDeletion}
	_, err := deleting.Block("нарушение условий")
	assert.ErrorIs(t, err, ErrNotBlockable)
	active := Tenant{Status: StatusActive}
	_, err = active.Block("   ")
	assert.ErrorIs(t, err, ErrNoReason)
}

// Снятие блокировки (FR-33a) возвращает статус до блокировки: в том
// числе приостановку за неоплату — снятие блокировки оплату не
// заменяет; пробный период, истёкший за время блокировки, — ожидание
// оплаты. Не заблокированную администратором снять нельзя.
func TestTenant_Unblock(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	suspended := Tenant{Status: StatusSuspendedNonpayment}
	_, err := suspended.Block("нарушение условий")
	require.NoError(t, err)
	require.NoError(t, suspended.Unblock(now))
	assert.Equal(t, StatusSuspendedNonpayment, suspended.Status, "снятие блокировки не снимает приостановку за неоплату")
	assert.Empty(t, suspended.BlockedFrom)
	assert.Empty(t, suspended.StatusReason)

	trial := Tenant{Status: StatusTrial, Plan: PlanTrial, TrialEndsAt: now.Add(24 * time.Hour)}
	_, err = trial.Block("нарушение условий")
	require.NoError(t, err)
	require.NoError(t, trial.Unblock(now.Add(48*time.Hour)))
	assert.Equal(t, StatusPendingPayment, trial.Status, "пробный период истёк за время блокировки")

	err = (&Tenant{Status: StatusSuspendedNonpayment}).Unblock(now)
	assert.ErrorIs(t, err, ErrNotBlocked, "приостановку за неоплату сотрудник не снимает")
}

// US-703: поступление оплаты административную блокировку НЕ снимает —
// меняется только статус, в который организацию вернёт снятие
// блокировки сотрудником; без блокировки оплата возобновляет
// обслуживание (FR-43, FR-33a).
func TestTenant_US703_PaymentDoesNotUnblock(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	tn := Tenant{Status: StatusSuspendedNonpayment}
	_, err := tn.Block("нарушение условий использования")
	require.NoError(t, err)
	assert.False(t, tn.Reinstate(), "оплата статус заблокированной не меняет")
	assert.Equal(t, StatusBlockedAdmin, tn.Status)
	require.NoError(t, tn.Unblock(now))
	assert.Equal(t, StatusActive, tn.Status, "после снятия блокировки — оплаченная организация")

	blockedActive := Tenant{Status: StatusActive}
	_, err = blockedActive.Block("нарушение условий использования")
	require.NoError(t, err)
	assert.False(t, blockedActive.Reinstate())
	assert.Equal(t, StatusBlockedAdmin, blockedActive.Status)

	unpaid := Tenant{Status: StatusSuspendedNonpayment}
	assert.True(t, unpaid.Reinstate())
	assert.Equal(t, StatusActive, unpaid.Status)
}
