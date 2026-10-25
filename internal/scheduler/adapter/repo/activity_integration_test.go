//go:build integration

package repo_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/scheduler/adapter/repo"
)

// insertActivity — запись журнала действий организации от имени
// суперпользователя с заданным сроком хранения.
func insertActivity(t *testing.T, e *env, tenant uuid.UUID, expiresAt time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := e.admin.Exec(t.Context(), `
		INSERT INTO audit.activity_log (activity_id, tenant_id, actor_type, actor_id, action, target_type,
		                                occurred_at, expires_at, recorded_at)
		VALUES ($1, $2, 'USER', $3, 'RULE_CREATED', 'rule', $4, $5, $4)`,
		id, tenant, uuid.NewString(), expiresAt.Add(-24*time.Hour), expiresAt)
	require.NoError(t, err)
	return id
}

func activityExists(t *testing.T, e *env, id uuid.UUID) bool {
	t.Helper()
	var ok bool
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM audit.activity_log WHERE activity_id = $1)`,
		id).Scan(&ok))
	return ok
}

// И-15: очистка журнала удаляет истёкшие записи всех организаций
// пакетами и не трогает действующие.
func TestActivityPurger_DeletesOnlyExpired(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	now := time.Now().UTC()
	var expired, live []uuid.UUID
	for _, tenant := range []uuid.UUID{uuid.New(), uuid.New()} {
		expired = append(expired, insertActivity(t, e, tenant, now.Add(-time.Hour)), insertActivity(t, e, tenant, now.Add(-48*time.Hour)))
		live = append(live, insertActivity(t, e, tenant, now.Add(time.Hour)))
	}

	p := repo.NewActivityPurger(e.pool)
	n, err := p.DeleteExpired(t.Context(), 3)
	require.NoError(t, err)
	assert.Equal(t, int64(3), n, "пакет ограничен")
	n, err = p.DeleteExpired(t.Context(), 3)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	n, err = p.DeleteExpired(t.Context(), 3)
	require.NoError(t, err)
	assert.Zero(t, n)
	for _, id := range expired {
		assert.False(t, activityExists(t, e, id))
	}
	for _, id := range live {
		assert.True(t, activityExists(t, e, id), "действующая запись")
	}
}

// И-13: шаг outbox саги удаления стирает журнал действий организации —
// весь, независимо от срока, — и не трогает журнал другой организации.
func TestOutboxEraser_PurgesActivityLog(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, other := uuid.New(), uuid.New()
	future := time.Now().UTC().Add(30 * 24 * time.Hour)
	mine := []uuid.UUID{insertActivity(t, e, tenant, future), insertActivity(t, e, tenant, future)}
	foreign := insertActivity(t, e, other, future)

	deleted, pending, err := repo.NewOutboxEraser(e.pool).PurgeTenant(t.Context(), tenant)
	require.NoError(t, err)
	assert.Equal(t, int64(2), deleted)
	assert.Zero(t, pending)
	for _, id := range mine {
		assert.False(t, activityExists(t, e, id))
	}
	assert.True(t, activityExists(t, e, foreign), "журнал другой организации")
}
