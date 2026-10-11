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
