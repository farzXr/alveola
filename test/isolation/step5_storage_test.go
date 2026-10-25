//go:build isolation

package isolation

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rlsExempt — таблицы с tenant_id без RLS. Единственная по модели
// данных — platform.failed_messages (06-data-contracts.md, раздел 4.1.2;
// tenant-isolation.md, строка И-7): в ней сообщения, для которых
// организацию определить не удалось.
var rlsExempt = map[string]bool{
	"platform.failed_messages": true,
}

// Шаг 5 (10-test-strategy.md, раздел 5; tenant-isolation.md, раздел 6):
// с app.tenant_id = A запрос не возвращает ни одной строки B — в каждой
// таблице организации, доступной рабочей роли.
func TestStep5_TenantSeesNoForeignRows(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 4)
	tables := e.tenantTables(t)

	for _, tenant := range []struct {
		name string
		id   uuid.UUID
		own  int
	}{
		{e.tenants.A.Name, e.tenants.A.ID, len(e.tenants.A.Probes)},
		{e.tenants.B.Name, e.tenants.B.ID, len(e.tenants.B.Probes)},
	} {
		require.NoError(t, e.pool.InTenantTx(t.Context(), tenant.id, func(tx pgx.Tx) error {
			for _, tt := range tables {
				var readable bool
				require.NoError(t, tx.QueryRow(t.Context(),
					`SELECT has_table_privilege($1, 'SELECT')`, tt.String()).Scan(&readable))
				if !readable {
					continue // недоступна рабочей роли вовсе — утечки нет
				}
				var foreign int
				require.NoError(t, tx.QueryRow(t.Context(),
					`SELECT count(*) FROM `+tt.ident()+` WHERE tenant_id IS DISTINCT FROM $1`,
					tenant.id).Scan(&foreign))
				assert.Zero(t, foreign, "ИЗОЛЯЦИЯ НАРУШЕНА: %s видит %d строк чужой организации в %s",
					tenant.name, foreign, tt)
			}
			// Проверка не пустая: свои строки фикстуры видны.
			var own int
			require.NoError(t, tx.QueryRow(t.Context(),
				`SELECT count(*) FROM testkit.tenant_probe`).Scan(&own))
			assert.Equal(t, tenant.own, own, "%s не видит собственных строк", tenant.name)
			// Ресурсы организации из фикстуры (R0.3.1–R0.8.4) видны своей
			// организации: проверка чужих строк выше не вырождена в пустые
			// таблицы.
			for _, table := range []string{"tenants.tenants", "devices.devices", "rules.rules", "rules.alerts", "rules.rule_eval_state",
				"notifications.notification_deliveries", "tenants.users", "profiles.profiles", "tenants.invitations",
				"platform.tenant_keys", "notifications.contact_channels", "notifications.alert_progress",
				"runtime.device_commands", "tenants.data_requests", "notifications.notification_preferences",
				"profiles.sso_configs", "audit.activity_log", "notifications.push_policies"} {
				var n int
				require.NoError(t, tx.QueryRow(t.Context(), `SELECT count(*) FROM `+table).Scan(&n))
				assert.Equal(t, 1, n, "%s: своя строка %s", tenant.name, table)
			}
			return nil
		}))
	}
}

// Шаг 5, условие защиты: каждая таблица с tenant_id имеет ENABLE и FORCE
// ROW LEVEL SECURITY и политику для alveola_app (tenant-isolation.md,
// раздел 3). Без FORCE владелец таблицы политике не подчиняется, и
// данные-утечка через пользователя приложения этого не покажет —
// поэтому условие проверяется по каталогу.
func TestStep5_EveryTenantTableIsProtected(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	assertTablesProtected(t, e.tenantTables(t))
}

// assertTablesProtected — условие защиты шага 5 по каталогу: у каждой
// таблицы с tenant_id, кроме исключений rlsExempt, ENABLE и FORCE ROW
// LEVEL SECURITY и политика для alveola_app.
func assertTablesProtected(t *testing.T, tables []tenantTable) {
	t.Helper()
	for _, tt := range tables {
		if rlsExempt[tt.String()] {
			continue
		}
		assert.True(t, tt.rls, "%s без ENABLE ROW LEVEL SECURITY", tt)
		assert.True(t, tt.force, "%s без FORCE ROW LEVEL SECURITY", tt)
		assert.True(t, tt.appPolicy, "%s без политики для alveola_app", tt)
	}
}

// Шаг 5 и шаг 9: ни одна роль базы не имеет BYPASSRLS. Исключены
// суперпользователь (в testcontainers и при initdb он имеет rolbypassrls
// всегда; приложение под ним не работает) и предопределённые роли pg_*.
func TestStep5_NoRoleBypassesRLS(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	assert.Empty(t, bypassRoles(t, e.admin), "роли с BYPASSRLS")
}

// bypassRoles — роли с BYPASSRLS, кроме суперпользователей и
// предопределённых pg_* (каталог pg_roles читает любая роль).
func bypassRoles(t *testing.T, q catalogQuerier) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		SELECT rolname FROM pg_roles
		WHERE rolbypassrls AND NOT rolsuper AND rolname NOT LIKE 'pg\_%'`)
	require.NoError(t, err)
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return names
}
