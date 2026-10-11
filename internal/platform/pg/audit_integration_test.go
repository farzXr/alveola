//go:build integration

package pg

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// AuditPool переключается на роль записи журнала только внутри своей
// транзакции; через InSystemTx эта роль недоступна.
func TestAuditPool_WriterRoleOnlyInsideTx(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 1)

	var inside string
	require.NoError(t, f.pool.AuditPool().InTx(t.Context(), func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT current_user`).Scan(&inside)
	}))
	assert.Equal(t, "alveola_audit_writer", inside)

	var after string
	require.NoError(t, f.pool.InTenantTx(t.Context(), f.a, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT current_user`).Scan(&after)
	}))
	assert.Equal(t, "alveola", after)

	// Роль записи журнала читать его не может.
	err := f.pool.AuditPool().InTx(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `SELECT 1 FROM audit.audit_log`)
		return err
	})
	assert.Equal(t, "42501", pgCode(err))
}
