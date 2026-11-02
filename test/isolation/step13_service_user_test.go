//go:build isolation

package isolation

import (
	"context"
	"slices"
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
	assert.Equal(t, map[string]bool{"alveola_svc_notifications": true, string(pg.RoleNotificationsEraser): false,
		string(pg.RoleDLQWriter): false}, got)
}

// Перебор каталога: права пользователя на таблицы и последовательности
// вне своей схемы — только перечисленные ниже. Новая схема и таблица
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
	assert.ElementsMatch(t, []string{"platform.tenant_keys", "platform.bus_deliveries"}, got,
		"ключи организаций и журнал доставок шины, строки которого ограничены политикой")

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
		if r != pg.RoleNotificationsEraser && r != pg.RoleDLQWriter {
			roles = append(roles, string(r))
		}
	}
	for _, role := range roles {
		_, err := conn.Exec(t.Context(), `SET ROLE `+pgx.Identifier{role}.Sanitize())
		assert.Error(t, err, role)
	}
}

// Схема принадлежит группе (R2.5.2): у рабочей роли и служебных ролей
// монолита прав на неё нет, поэтому отзыв одного членства закрывает её
// целиком; таблица новой миграции без выдачи группе роняет проверку, а не
// сервис в кластере. Тот же перечень ролей проверяет, что монолиту после
// отзыва не на что переключиться.
func TestStep13_SchemaBelongsToGroup(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	rows, err := e.admin.Query(t.Context(), `
		SELECT c.relname FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'notifications' AND c.relkind IN ('r', 'p')
		  AND NOT has_table_privilege('alveola_svc_notifications', c.oid, 'SELECT')`)
	require.NoError(t, err)
	noGrant, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Empty(t, noGrant, "таблица схемы без прав группы")

	// Очередь river держится и на функциях схемы: без EXECUTE сервис падает
	// на первом задании, а не при запуске.
	rows, err = e.admin.Query(t.Context(), `
		SELECT p.proname FROM pg_proc p
		JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname = 'notifications'
		  AND (NOT has_function_privilege('alveola_svc_notifications', p.oid, 'EXECUTE')
		       OR EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_app'::regrole))`)
	require.NoError(t, err)
	funcs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Empty(t, funcs, "функция схемы без группы либо у рабочей роли")

	var kept []string
	for role := range userMemberships(t, e.admin, "alveola") {
		if !slices.Contains(pg.ServiceAccessRoles, role) {
			kept = append(kept, role)
		}
	}
	rows, err = e.admin.Query(t.Context(), `
		SELECT r.role || ' ' || c.relname FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		CROSS JOIN unnest($1::text[]) AS r(role)
		CROSS JOIN unnest(ARRAY['SELECT', 'INSERT', 'UPDATE', 'DELETE']) AS p(priv)
		WHERE n.nspname = 'notifications' AND c.relkind IN ('r', 'p')
		  AND has_table_privilege(r.role, c.oid, p.priv)`, kept)
	require.NoError(t, err)
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Empty(t, left, "права на схему notifications мимо группы")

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

// Журнал доставок шины общий (R2.5.2): сервису видны только его
// потребители, а строку чужого потребителя он не запишет и не удалит.
func TestStep13_ServiceSeesOwnBusDeliveries(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	ctx := t.Context()
	conn := serviceConn(t, e)
	foreign, own := "monitoring.step13-"+uuid.NewString(), "notification.step13-"+uuid.NewString()
	insert := `INSERT INTO platform.bus_deliveries (consumer, event_id, topic, partition_key, status, finished_at)
		VALUES ($1, $2, 't', 'k', 'PROCESSED', now())`
	_, err := e.admin.Exec(ctx, insert, foreign, uuid.New())
	require.NoError(t, err)
	_, err = conn.Exec(ctx, insert, own, uuid.New())
	require.NoError(t, err, "своя строка")
	_, err = conn.Exec(ctx, insert, "monitoring.step13-write", uuid.New())
	assert.Equal(t, "42501", pgCode(err), "чужой потребитель")

	var n int
	require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM platform.bus_deliveries WHERE consumer = $1`, foreign).Scan(&n))
	assert.Zero(t, n, "чужая строка не видна")
	tag, err := conn.Exec(ctx, `DELETE FROM platform.bus_deliveries WHERE consumer = $1`, foreign)
	require.NoError(t, err)
	assert.Zero(t, tag.RowsAffected(), "чужая строка не удаляется")
}

// Запись отказа — только через служебную роль И-7, как у монолита.
func TestStep13_ServiceWritesDeadLettersAsRole(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	conn := serviceConn(t, e)
	_, err := conn.Exec(t.Context(), `SELECT count(*) FROM platform.failed_messages`)
	assert.Equal(t, "42501", pgCode(err), "прямое чтение очереди")
	_, err = conn.Exec(t.Context(), `SET ROLE alveola_dlq_writer`)
	assert.NoError(t, err)
	_, err = conn.Exec(t.Context(), `RESET ROLE`)
	assert.NoError(t, err)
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
