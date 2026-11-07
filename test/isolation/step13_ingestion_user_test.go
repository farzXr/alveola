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

// Шаг 13 для сервиса Telemetry Ingestion (R2.5.3): у конвейера в
// PostgreSQL только исходящая таблица ingestion.outbox, журнал доставок
// своих потребителей и запись отказа ролью И-7. Публикация — своей ролью
// И-17, а не общей И-3: та читает исходящие таблицы всех модулей.

// ingestionConn — соединение пользователем сервиса.
func ingestionConn(t *testing.T, e *env) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), e.db.IngestionDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close(context.Background())) })
	return conn
}

func TestStep13_IngestionUserAttributes(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	var login, bypass, super, createRole, inherit bool
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT rolcanlogin, rolbypassrls, rolsuper, rolcreaterole, rolinherit FROM pg_roles WHERE rolname = $1`,
		pg.IngestionUser).Scan(&login, &bypass, &super, &createRole, &inherit))
	assert.True(t, login)
	assert.False(t, bypass, "BYPASSRLS")
	assert.False(t, super, "SUPERUSER")
	assert.False(t, createRole, "CREATEROLE")
	assert.False(t, inherit, "умолчание для членства — без наследования")

	assert.Equal(t, map[string]bool{pg.IngestionGroup: true, string(pg.RoleIngestionPublisher): false,
		string(pg.RoleDLQWriter): false}, userMemberships(t, e.admin, pg.IngestionUser))
}

// Перебор каталога: права вне таблицы конвейера — только журнал доставок,
// строки которого ограничены политикой.
func TestStep13_IngestionUserHasOnlyItsOutbox(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	rows, err := e.admin.Query(t.Context(), `
		SELECT n.nspname || '.' || c.relname
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p', 'v', 'm', 'S')
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'testkit')
		  AND n.nspname NOT LIKE 'pg\_%'
		  AND (has_table_privilege($1, c.oid, 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')
		       OR has_any_column_privilege($1, c.oid, 'SELECT, INSERT, UPDATE, REFERENCES'))`, pg.IngestionUser)
	require.NoError(t, err)
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"ingestion.outbox", "platform.bus_deliveries"}, got)

	conn := ingestionConn(t, e)
	for _, stmt := range []string{
		`SELECT count(*) FROM ingestion.outbox`,
		`SELECT count(*) FROM tenants.tenants`,
		`SELECT count(*) FROM devices.devices`,
		`SELECT count(*) FROM platform.tenant_keys`,
		`SELECT count(*) FROM platform.failed_messages`,
		`SELECT count(*) FROM notifications.contact_channels`,
	} {
		_, err := conn.Exec(t.Context(), stmt)
		assert.Equal(t, "42501", pgCode(err), stmt)
	}
}

// Переключиться можно только на свою роль публикатора и роль записи
// отказа.
func TestStep13_IngestionUserCannotSetForeignRole(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	conn := ingestionConn(t, e)
	roles := []string{pg.AppRole, "alveola", "alveola_owner", pg.IngestionGroup, pg.NotificationsGroup}
	for _, r := range pg.SystemRoles {
		if r != pg.RoleIngestionPublisher && r != pg.RoleDLQWriter {
			roles = append(roles, string(r))
		}
	}
	for _, role := range roles {
		_, err := conn.Exec(t.Context(), `SET ROLE `+pgx.Identifier{role}.Sanitize())
		assert.Error(t, err, role)
	}
	for _, role := range []pg.SystemRole{pg.RoleIngestionPublisher, pg.RoleDLQWriter} {
		_, err := conn.Exec(t.Context(), `SET ROLE `+pgx.Identifier{string(role)}.Sanitize())
		assert.NoError(t, err, role)
		_, err = conn.Exec(t.Context(), `RESET ROLE`)
		require.NoError(t, err)
	}
}

// Схема принадлежит группе: у рабочей роли прав на неё нет, политики
// рабочей роли адресованы и группе.
func TestStep13_IngestionSchemaBelongsToGroup(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	ctx := t.Context()
	var appUsage bool
	require.NoError(t, e.admin.QueryRow(ctx,
		`SELECT has_schema_privilege($1, 'ingestion', 'USAGE')`, pg.AppRole).Scan(&appUsage))
	assert.False(t, appUsage, "рабочая роль: USAGE на схему ingestion")

	rows, err := e.admin.Query(ctx, `
		SELECT c.relname FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'ingestion' AND c.relkind IN ('r', 'p')
		  AND NOT has_table_privilege($1, c.oid, 'INSERT')`, pg.IngestionGroup)
	require.NoError(t, err)
	noGrant, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Empty(t, noGrant, "таблица схемы без прав группы")

	rows, err = e.admin.Query(ctx, `
		SELECT polrelid::regclass::text || ' ' || polname FROM pg_policy p
		JOIN pg_class c ON c.oid = p.polrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'ingestion' AND 'alveola_app'::regrole = ANY (p.polroles)
		  AND NOT $1::regrole = ANY (p.polroles)`, pg.IngestionGroup)
	require.NoError(t, err)
	missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Empty(t, missing, "политика рабочей роли без группы сервиса")
}

// Журнал доставок: видны и пишутся только строки потребителей ingestion.
func TestStep13_IngestionSeesOwnBusDeliveries(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	ctx := t.Context()
	conn := ingestionConn(t, e)
	foreign, own := "notification.step13-"+uuid.NewString(), "ingestion.step13-"+uuid.NewString()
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
}

// Запись в исходящую таблицу — под RLS: своя организация проходит, чужая
// отклоняется; публикатор сервиса видит записи всех организаций только
// своей таблицы.
func TestStep13_IngestionOutboxUnderRLS(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	ctx := t.Context()
	a, b := e.tenants.A.ID, e.tenants.B.ID
	pool, closePool, err := pg.New(ctx, config.PG{DSN: config.Secret(e.db.IngestionDSN), MaxConns: 2})
	require.NoError(t, err)
	t.Cleanup(closePool)

	insert := func(tenant uuid.UUID) error {
		return pool.InTenantTx(ctx, a, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				INSERT INTO ingestion.outbox (id, tenant_id, relation_key, kind, topic, event_type, payload, created_at)
				VALUES (gen_random_uuid(), $1, 'k', 'DOMAIN_EVENT', 'telemetry.validated.v1', 'e', '{}', now())`, tenant)
			return err
		})
	}
	require.NoError(t, insert(a), "запись своей организации")
	assert.Equal(t, "42501", pgCode(insert(b)), "запись чужой организации")

	require.NoError(t, pool.InSystemTx(ctx, pg.RoleIngestionPublisher, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM ingestion.outbox WHERE tenant_id = $1`, a).Scan(&n); err != nil {
			return err
		}
		assert.Equal(t, 1, n, "публикатор видит запись")
		return nil
	}))
	err = pool.InSystemTx(ctx, pg.RoleIngestionPublisher, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT count(*) FROM devices.outbox`)
		return err
	})
	assert.Equal(t, "42501", pgCode(err), "исходящая таблица другого модуля")
}
