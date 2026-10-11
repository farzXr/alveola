package alerts

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Таблица переходов (10c/00-alert-lifecycle.puml): FIRING → ACKNOWLEDGED
// → RESOLVED и FIRING → RESOLVED; из ACKNOWLEDGED в FIRING перехода нет
// (подтверждение повторно — признак идемпотентности, а не смена
// состояния); RESOLVED терминально.
func TestAlert_Transitions(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 4, 9, 0, 0, 0, time.FixedZone("MSK", 3*3600))
	user := uuid.New()

	a := Alert{State: StateFiring}
	require.True(t, a.IsOpen())
	require.NoError(t, a.Acknowledge(user, at))
	assert.Equal(t, StateAcknowledged, a.State)
	assert.Equal(t, user, a.AcknowledgedBy)
	assert.Equal(t, at.UTC(), a.AcknowledgedAt)
	assert.ErrorIs(t, a.Acknowledge(uuid.New(), at.Add(time.Minute)), ErrAlreadyAcknowledged)
	assert.Equal(t, user, a.AcknowledgedBy, "повторное подтверждение не перезаписывает подтвердившего")
	require.NoError(t, a.Resolve(ResolutionRecoveryConfirmed, at.Add(time.Hour)))
	assert.Equal(t, StateResolved, a.State)
	assert.Equal(t, ResolutionRecoveryConfirmed, a.Resolution)
	assert.False(t, a.IsOpen())
	assert.ErrorIs(t, a.Resolve(ResolutionManual, at), ErrAlreadyResolved)
	assert.ErrorIs(t, a.Acknowledge(user, at), ErrAlreadyResolved)
	assert.Equal(t, ResolutionRecoveryConfirmed, a.Resolution, "закрытая тревога не меняется")

	b := Alert{State: StateFiring}
	require.NoError(t, b.Resolve(ResolutionRuleDeleted, at))
	assert.Equal(t, StateResolved, b.State)
	assert.True(t, b.AcknowledgedAt.IsZero(), "закрыта без подтверждения")
}

// Таблица решений Deduplicator (10c/10, decisionTable) полна: нет
// открытой тревоги или последняя закрыта — новая тревога; FIRING и
// ACKNOWLEDGED — молчаливое обновление.
func TestDecide(t *testing.T) {
	t.Parallel()
	assert.Equal(t, ActionCreate, Decide(nil))
	for state, want := range map[State]Action{
		StateFiring: ActionUpdateSilently, StateAcknowledged: ActionUpdateSilently, StateResolved: ActionCreate,
	} {
		assert.Equal(t, want, Decide(&Alert{State: state}), state)
	}
}

// Напоминание — только по неподтверждённой открытой тревоге (Р-3, FR-29):
// номер повтора растёт на 1; у подтверждённой и закрытой — ErrNotFiring,
// номер не меняется.
func TestAlert_RegisterRepeat(t *testing.T) {
	t.Parallel()
	a := Alert{State: StateFiring}
	require.NoError(t, a.RegisterRepeat())
	require.NoError(t, a.RegisterRepeat())
	assert.Equal(t, int32(2), a.RepeatIndex)
	for _, st := range []State{StateAcknowledged, StateResolved} {
		b := Alert{State: st, RepeatIndex: 2}
		assert.ErrorIs(t, b.RegisterRepeat(), ErrNotFiring, st)
		assert.Equal(t, int32(2), b.RepeatIndex)
	}
}
