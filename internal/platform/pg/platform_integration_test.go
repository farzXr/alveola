//go:build integration

package pg

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// InPlatformTx — рабочая роль без контекста организации: служебные
// таблицы платформы доступны, таблицы под RLS видны пустыми.
func TestInPlatformTx_NoTenantContext(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 1)
	insertProbe(t, f.pool, f.a, "a-1")

	require.NoError(t, f.pool.InPlatformTx(t.Context(), func(tx pgx.Tx) error {
		var user string
		require.NoError(t, tx.QueryRow(t.Context(), `SELECT current_user`).Scan(&user))
		assert.Equal(t, "alveola", user)

		ids, err := tenantsVisible(t.Context(), tx)
		require.NoError(t, err)
		assert.Empty(t, ids, "строки организаций не видны без контекста")

		var n int
		return tx.QueryRow(t.Context(), `SELECT count(*) FROM platform.bus_deliveries`).Scan(&n)
	}))
}

// RiverDriver работает поверх пула приложения: таблицы очереди в схеме
// platform доступны пользователю alveola.
func TestRiverDriver_UsesAppPool(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 2)
	d := f.pool.RiverDriver()
	require.True(t, d.PoolIsSet())
	var n int
	require.NoError(t, d.GetExecutor().QueryRow(t.Context(), `SELECT count(*) FROM platform.river_job`).Scan(&n))
	assert.Zero(t, n)
}
