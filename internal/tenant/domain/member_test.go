package domain

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Регистрация: пробный тариф, PENDING_VERIFICATION, пробный период не
// начат; подтверждение адреса начинает его с момента подтверждения и
// повторно ничего не меняет (FR-5, FR-42).
func TestRegisteredTenant_ConfirmOwnerEmail(t *testing.T) {
	t.Parallel()
	tn, err := NewRegisteredTenant(uuid.New(), " Гимназия ", now)
	require.NoError(t, err)
	assert.Equal(t, PlanTrial, tn.Plan)
	assert.Equal(t, StatusPendingVerification, tn.Status)
	assert.True(t, tn.TrialEndsAt.IsZero())

	confirmed := now.Add(5 * time.Hour)
	assert.True(t, tn.ConfirmOwnerEmail(confirmed))
	assert.Equal(t, StatusTrial, tn.Status)
	assert.Equal(t, confirmed.Add(TrialPeriod), tn.TrialEndsAt)
	assert.False(t, tn.ConfirmOwnerEmail(confirmed.Add(time.Hour)), "повтор")
	assert.Equal(t, confirmed.Add(TrialPeriod), tn.TrialEndsAt)

	active, err := NewTenant(uuid.New(), "Завод", PlanPro, now)
	require.NoError(t, err)
	assert.False(t, active.ConfirmOwnerEmail(now), "организация не ждёт подтверждения")
	assert.Equal(t, StatusActive, active.Status)

	_, err = NewRegisteredTenant(uuid.New(), " ", now)
	assert.ErrorIs(t, err, ErrInvalidName)
}

func TestNewOwner(t *testing.T) {
	t.Parallel()
	tenant, user := uuid.New(), uuid.New()
	m, err := NewOwner(tenant, user, " Owner@Example.Test ", " Анна ", now)
	require.NoError(t, err)
	assert.Equal(t, Member{
		TenantID: tenant, UserID: user, IdPSubjectID: user.String(), Email: "owner@example.test",
		DisplayName: "Анна", Role: RoleOwner, Status: MemberActive, JoinedAt: now,
	}, m)
	for _, bad := range []string{"", "не-адрес", "Анна <a@example.test>", "a@b@c"} {
		_, err := NewOwner(tenant, user, bad, "", now)
		assert.ErrorIs(t, err, ErrInvalidEmail, bad)
	}
}

// Окончание пробного периода: TRIAL → PENDING_PAYMENT ровно с момента
// окончания, тариф прежний (FR-42); раньше срока и в другом статусе —
// без изменений.
func TestExpireTrial(t *testing.T) {
	t.Parallel()
	tn, err := NewTenant(uuid.New(), "Школа", PlanTrial, now)
	require.NoError(t, err)
	assert.False(t, tn.ExpireTrial(tn.TrialEndsAt.Add(-time.Second)), "до окончания")
	assert.Equal(t, StatusTrial, tn.Status)
	assert.True(t, tn.ExpireTrial(tn.TrialEndsAt), "в момент окончания")
	assert.Equal(t, StatusPendingPayment, tn.Status)
	assert.Equal(t, PlanTrial, tn.Plan, "не перевод на платный тариф")
	assert.False(t, tn.ExpireTrial(tn.TrialEndsAt.Add(time.Hour)), "повтор")

	pending, err := NewRegisteredTenant(uuid.New(), "Гимназия", now)
	require.NoError(t, err)
	assert.False(t, pending.ExpireTrial(now.Add(30*24*time.Hour)), "пробный период не начат")
}

// Правило последнего владельца (FR-50): владелец не перестаёт им быть,
// если других владельцев нет; при втором владельце — может; правило не
// касается остальных ролей и смены «владелец → владелец».
func TestKeepsOwner(t *testing.T) {
	t.Parallel()
	assert.ErrorIs(t, KeepsOwner(RoleOwner, RoleAdmin, 1), ErrLastOwner)
	assert.ErrorIs(t, KeepsOwner(RoleOwner, "", 1), ErrLastOwner, "исключение")
	assert.ErrorIs(t, KeepsOwner(RoleOwner, RoleViewer, 0), ErrLastOwner)
	assert.NoError(t, KeepsOwner(RoleOwner, RoleAdmin, 2))
	assert.NoError(t, KeepsOwner(RoleOwner, RoleOwner, 1))
	assert.NoError(t, KeepsOwner(RoleAdmin, "", 1))
}
