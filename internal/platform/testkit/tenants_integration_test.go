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
		// Ключ организации и канал владельца (R0.8.1): адрес — шифротекстом
		// ключом организации версии 1, открытого текста в строке нет.
		require.Len(t, tenant.ChannelIDs, 1)
		require.Equal(t, []int32{1}, tenant.KeyVersions)
		var sealed []byte
		require.NoError(t, admin.QueryRow(t.Context(), `
			SELECT c.address_ciphertext FROM notifications.contact_channels c
			JOIN platform.tenant_keys k ON k.tenant_id = c.tenant_id AND k.version = 1
			WHERE c.tenant_id = $1 AND c.channel_id = $2 AND c.user_id = $3 AND c.verification_status = 'VERIFIED'`,
			tenant.ID, tenant.ChannelIDs[0], tenant.UserIDs[0]).Scan(&sealed))
		assert.Equal(t, byte(2), sealed[0], "%s: формат шифротекста ключом организации", tenant.Name)
		assert.NotContains(t, string(sealed), "owner@example.test", tenant.Name)
		// Площадка (R1.3.5): действующая, без устройств.
		require.Len(t, tenant.SiteIDs, 1)
		require.NoError(t, admin.QueryRow(t.Context(), `
			SELECT count(*) FROM tenants.sites s
			WHERE s.tenant_id = $1 AND s.site_id = $2 AND s.archived_at IS NULL
			  AND NOT EXISTS (SELECT 1 FROM devices.devices d WHERE d.site_id = s.site_id)`,
			tenant.ID, tenant.SiteIDs[0]).Scan(&n))
		assert.Equal(t, 1, n, "%s: пустая площадка", tenant.Name)
	}
}

// Слой площадок (R1.3.10): вторая площадка, закреплённые устройства с
// тревогами, проекция площадок и участник только с ролью на site-A1 —
// строки видны суперпользователю, у участника нет роли организации.
func TestSiteLayer(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)
	tt := testkit.TwoTenants(t, db)
	s := testkit.SiteLayer(t, db, tt.A)
	assert.Equal(t, tt.A.SiteIDs[0], s.SiteA1)
	assert.Equal(t, tt.A.DeviceIDs[0], s.Unassigned)

	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	var n int
	require.NoError(t, admin.QueryRow(t.Context(), `
		SELECT count(*) FROM devices.devices WHERE tenant_id = $1 AND (device_id, site_id) IN (($2, $3), ($4, $5))`,
		tt.A.ID, s.DeviceA1, s.SiteA1, s.DeviceA2, s.SiteA2).Scan(&n))
	assert.Equal(t, 2, n)
	require.NoError(t, admin.QueryRow(t.Context(), `
		SELECT count(*) FROM rules.alerts WHERE alert_id = $1 AND site_id = $2`, s.AlertA2, s.SiteA2).Scan(&n))
	assert.Equal(t, 1, n)
	var role *string
	require.NoError(t, admin.QueryRow(t.Context(), `SELECT org_role FROM tenants.users WHERE user_id = $1`, s.SiteUser).
		Scan(&role))
	assert.Nil(t, role, "роли уровня организации нет")
	require.NoError(t, admin.QueryRow(t.Context(), `
		SELECT count(*) FROM tenants.user_site_roles WHERE user_id = $1 AND site_id = $2 AND role = 'OPERATOR'`,
		s.SiteUser, s.SiteA1).Scan(&n))
	assert.Equal(t, 1, n)
}
