//go:build isolation

package isolation

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
)

// Шаг 13 (R2.5.1, G1-43): пользователь базы выделенного сервиса. Граница
// сервиса — не только контракт: процесс с украденным DSN не должен читать
// чужие схемы.

// serviceConn — соединение пользователем сервиса.
func serviceConn(t *testing.T, e *env) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), e.db.NotificationsDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close(context.Background())) })
	return conn
}

// Атрибуты входа: RLS не обходит, ролями не управляет, по умолчанию
// ничего не наследует.
func TestStep13_ServiceUserAttributes(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	var login, bypass, super, createRole, inherit bool
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT rolcanlogin, rolbypassrls, rolsuper, rolcreaterole, rolinherit FROM pg_roles WHERE rolname = $1`,
		pg.NotificationsUser).Scan(&login, &bypass, &super, &createRole, &inherit))
	assert.True(t, login)
	assert.False(t, bypass, "BYPASSRLS")
	assert.False(t, super, "SUPERUSER")
	assert.False(t, createRole, "CREATEROLE")
	assert.False(t, inherit, "умолчание для членства — без наследования")

	got := userMemberships(t, e.admin, pg.NotificationsUser)
	assert.Equal(t, map[string]bool{"alveola_svc_notifications": true, string(pg.RoleNotificationsEraser): false}, got)
}

// Перебор каталога: права пользователя на таблицы и последовательности
// вне своей схемы — только platform.tenant_keys. Новая схема и таблица
// попадают в проверку без правки набора.
func TestStep13_ServiceUserHasNothingOutsideItsSchema(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	rows, err := e.admin.Query(t.Context(), `
		SELECT n.nspname || '.' || c.relname
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p', 'v', 'm', 'S')
		  AND n.nspname NOT IN ('notifications', 'pg_catalog', 'information_schema', 'testkit')
		  AND n.nspname NOT LIKE 'pg\_%'
		  AND (has_table_privilege($1, c.oid, 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')
		       OR has_any_column_privilege($1, c.oid, 'SELECT, INSERT, UPDATE, REFERENCES'))`, pg.NotificationsUser)
	require.NoError(t, err)
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"platform.tenant_keys"}, got)

	conn := serviceConn(t, e)
	for _, stmt := range []string{
		`SELECT count(*) FROM tenants.tenants`,
		`SELECT count(*) FROM tenants.users`,
		`SELECT count(*) FROM devices.devices`,
		`SELECT count(*) FROM rules.rules`,
		`SELECT count(*) FROM audit.audit_log`,
		`SELECT count(*) FROM platform.failed_messages`,
		`SELECT count(*) FROM profiles.profiles`,
	} {
		_, err := conn.Exec(t.Context(), stmt)
		assert.Equal(t, "42501", pgCode(err), stmt)
	}
}

// Ни на чью роль переключиться нельзя, кроме своей служебной.
func TestStep13_ServiceUserCannotSetForeignRole(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	conn := serviceConn(t, e)
	roles := []string{pg.AppRole, "alveola", "alveola_owner", "alveola_svc_notifications"}
	for _, r := range pg.SystemRoles {
		if r != pg.RoleNotificationsEraser {
			roles = append(roles, string(r))
		}
	}
	for _, role := range roles {
		_, err := conn.Exec(t.Context(), `SET ROLE `+pgx.Identifier{role}.Sanitize())
		assert.Error(t, err, role)
	}
}

// Права на схему совпадают с рабочей ролью: монолит и сервис работают с
// одними таблицами, пока потребители не перенесены; таблица новой
// миграции без выдачи группе роняет проверку, а не сервис в кластере.
func TestStep13_ServiceUserMirrorsSchema(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	rows, err := e.admin.Query(t.Context(), `
		SELECT c.relname, p.priv
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		CROSS JOIN unnest(ARRAY['SELECT', 'INSERT', 'UPDATE', 'DELETE']) AS p(priv)
		WHERE n.nspname = 'notifications' AND c.relkind IN ('r', 'p')
		  AND has_table_privilege('alveola_app', c.oid, p.priv)
		      <> has_table_privilege('alveola_svc_notifications', c.oid, p.priv)`)
	require.NoError(t, err)
	type diff struct {
		Table, Priv string
	}
	drift, err := pgx.CollectRows(rows, pgx.RowToStructByPos[diff])
	require.NoError(t, err)
	assert.Empty(t, drift)

	rows, err = e.admin.Query(t.Context(), `
		SELECT polrelid::regclass::text FROM pg_policy p
		JOIN pg_class c ON c.oid = p.polrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'notifications' AND 'alveola_app'::regrole = ANY (p.polroles)
		  AND NOT 'alveola_svc_notifications'::regrole = ANY (p.polroles)`)
	require.NoError(t, err)
	missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Empty(t, missing, "политика рабочей роли без группы сервиса")
}

// RLS действует на сервис так же: своя организация видна, чужая и без
// контекста — нет; строку чужой организации не записать.
func TestStep13_ServiceUserUnderRLS(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	ctx := t.Context()
	a, b := e.tenants.A, e.tenants.B
	pool, closePool, err := pg.New(ctx, config.PG{DSN: config.Secret(e.db.NotificationsDSN), MaxConns: 2})
	require.NoError(t, err)
	t.Cleanup(closePool)

	var want int
	require.NoError(t, e.admin.QueryRow(ctx,
		`SELECT count(*) FROM notifications.contact_channels WHERE tenant_id = $1`, a.ID).Scan(&want))
	require.Positive(t, want, "фикстура: каналы A")

	require.NoError(t, pool.InTenantTx(ctx, a.ID, func(tx pgx.Tx) error {
		var n, foreign, keys int
		if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE tenant_id <> $1)
			FROM notifications.contact_channels`, a.ID).Scan(&n, &foreign); err != nil {
			return err
		}
		assert.Equal(t, want, n, "каналы своей организации")
		assert.Zero(t, foreign, "каналы чужой организации")
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM platform.tenant_keys WHERE tenant_id = $1`, b.ID).Scan(&keys); err != nil {
			return err
		}
		assert.Zero(t, keys, "ключ чужой организации")
		return nil
	}))

	conn := serviceConn(t, e)
	var n int
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM notifications.contact_channels`).Scan(&n))
	assert.Zero(t, n, "без контекста — ни строки")

	err = pool.InTenantTx(ctx, a.ID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO notifications.push_policies (tenant_id, enabled, changed_by_user_id, changed_at)
			VALUES ($1, true, $2, now())`, b.ID, uuid.New())
		return err
	})
	assert.Equal(t, "42501", pgCode(err), "запись от имени чужой организации")

	// Удаление организации — только через свою служебную роль и только
	// в контексте; своей группе удаление каналов не выдано.
	err = pool.InTenantTx(ctx, a.ID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM notifications.contact_channels`)
		return err
	})
	assert.Equal(t, "42501", pgCode(err), "удаление рабочими правами")
}
