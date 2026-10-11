//go:build integration

package testkit_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// Фикстура создаёт две организации с собственными строками
// таблицы-образца; суперпользователь видит строки обеих.
func TestTwoTenants(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)
	tt := testkit.TwoTenants(t, db)

	assert.Equal(t, "tenant-A", tt.A.Name)
	assert.Equal(t, "tenant-B", tt.B.Name)
	assert.NotEqual(t, tt.A.ID, tt.B.ID)
	require.Len(t, tt.A.Probes, 3)
	require.Len(t, tt.B.Probes, 3)

	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	for _, tenant := range []testkit.Tenant{tt.A, tt.B} {
		var n int
		require.NoError(t, admin.QueryRow(t.Context(),
			`SELECT count(*) FROM testkit.tenant_probe WHERE tenant_id = $1 AND probe_id = ANY($2)`,
			tenant.ID, tenant.Probes).Scan(&n))
		assert.Equal(t, 3, n, tenant.Name)
		require.Len(t, tenant.AuditIDs, 1)
		require.NoError(t, admin.QueryRow(t.Context(),
			`SELECT count(*) FROM audit.audit_log WHERE tenant_id = $1 AND audit_id = ANY($2)`,
			tenant.ID, tenant.AuditIDs).Scan(&n))
		assert.Equal(t, 1, n, tenant.Name)
		require.Len(t, tenant.DeliveryIDs, 1)
		require.NoError(t, admin.QueryRow(t.Context(), `
			SELECT count(*) FROM notifications.notification_deliveries
			WHERE tenant_id = $1 AND delivery_id = ANY($2) AND alert_id = ANY($3)`,
			tenant.ID, tenant.DeliveryIDs, tenant.AlertIDs).Scan(&n))
		assert.Equal(t, 1, n, "%s: запись журнала доставки по тревоге фикстуры", tenant.Name)
		require.Len(t, tenant.UserIDs, 1)
		require.NoError(t, admin.QueryRow(t.Context(), `
			SELECT count(*) FROM tenants.users u JOIN profiles.profiles p USING (user_id)
			WHERE u.tenant_id = $1 AND p.tenant_id = $1 AND u.org_role = 'OWNER' AND u.user_id = ANY($2)`,
			tenant.ID, tenant.UserIDs).Scan(&n))
		assert.Equal(t, 1, n, "%s: владелец с профилем", tenant.Name)
		require.Len(t, tenant.InvitationIDs, 1)
		require.Len(t, tenant.InvitationTokens, 1)
		require.NoError(t, admin.QueryRow(t.Context(), `
			SELECT count(*) FROM tenants.invitations
			WHERE tenant_id = $1 AND invitation_id = ANY($2) AND status = 'PENDING'
			  AND token_hash = encode(sha256(convert_to($3, 'UTF8')), 'hex')`,
			tenant.ID, tenant.InvitationIDs, tenant.InvitationTokens[0]).Scan(&n))
		assert.Equal(t, 1, n, "%s: действующее приглашение с хешем токена", tenant.Name)
	}
}
