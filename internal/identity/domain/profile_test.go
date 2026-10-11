package domain

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Профиль — проекция утверждений: идентификатор — sub, почта — в нижнем
// регистре, отображаемое имя — имя и фамилия (10g/02).
func TestToProfile(t *testing.T) {
	t.Parallel()
	sub, tenant := uuid.New(), uuid.New()
	now := time.Date(2026, 10, 3, 9, 0, 0, 0, time.FixedZone("MSK", 3*3600))
	p, err := ToProfile(Claims{
		Subject: sub.String(), Email: " Owner@Example.Test ", EmailVerified: true,
		GivenName: "Анна", FamilyName: "Смирнова",
	}, tenant, now)
	require.NoError(t, err)
	assert.Equal(t, Profile{
		UserID: sub, TenantID: tenant, IdPSubjectID: sub.String(), Email: "owner@example.test",
		EmailVerified: true, DisplayName: "Анна Смирнова", Status: StatusActive,
		CreatedAt: now.UTC(), SyncedAt: now.UTC(),
	}, p)

	onlyName, err := ToProfile(Claims{Subject: sub.String(), GivenName: "Анна Смирнова"}, tenant, now)
	require.NoError(t, err)
	assert.Equal(t, "Анна Смирнова", onlyName.DisplayName, "полное имя одним полем")

	_, err = ToProfile(Claims{Subject: "service-account"}, tenant, now)
	assert.ErrorIs(t, err, ErrInvalidSubject)
}
