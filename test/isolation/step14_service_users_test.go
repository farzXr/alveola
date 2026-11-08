//go:build isolation

package isolation

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/pg"
)

// Шаг 13 для сервисов Monitoring & Rules и Device Runtime (R2.5.4) и
// сервиса devices (R2.5.5): права
// пользователя сервиса — только своя схема, журнал доставок своих
// потребителей и служебные роли своей строки реестра (публикатор, удаление
// данных организации, запись отказа; у Device Runtime — засев отметок
// команд И-22). Шаблон тот же, что у Telemetry Ingestion (шаг 13), но схема
// модуля переходит к сервису целиком.

// serviceUser — пользователь выделенного сервиса со схемой.
type serviceUser struct {
	user     string
	schema   string
	group    string
	consumer string
	dsn      func(e *env) string
	// set — служебные роли пользователя (только SET ROLE).
	set []pg.SystemRole
	// extra — таблицы вне своей схемы, кроме журнала доставок
	// (platform.tenant_keys у сервисов с ключами организаций, R2.5.6).
	extra []string
	// noOutbox — у схемы нет исходящей таблицы (scheduler).
	noOutbox bool
}

var schemaServiceUsers = []serviceUser{
	{user: pg.MonitoringUser, schema: "rules", group: pg.RulesGroup, consumer: "monitoring.",
		dsn: func(e *env) string { return e.db.MonitoringDSN },
		set: []pg.SystemRole{pg.RoleRulesPublisher, pg.RoleRulesEraser, pg.RoleDLQWriter}},
	{user: pg.RuntimeUser, schema: "runtime", group: pg.RuntimeGroup, consumer: "runtime.",
		dsn: func(e *env) string { return e.db.RuntimeDSN },
		set: []pg.SystemRole{pg.RoleRuntimePublisher, pg.RoleRuntimeEraser, pg.RoleDLQWriter, pg.RoleRuntimeSeeder}},
	// Сервис devices (R2.5.5): Device Identity и Device Provisioning —
	// публикатор devices.outbox (И-23) и служебные роли модулей: привязка
	// (И-1), служебные функции (И-2), проверка устройства для hook брокера
	// (И-4), привязанные устройства (И-8), выпуск (И-10), отказы обработки
	// в консоли поддержки (И-7, И-11).
	{user: pg.DevicesUser, schema: "devices", group: pg.DevicesGroup, consumer: "device.",
		dsn: func(e *env) string { return e.db.DevicesDSN },
		set: []pg.SystemRole{pg.RoleDevicesPublisher, pg.RoleBinder, pg.RolePlatformAdmin, pg.RoleValidator,
			pg.RoleLivenessSeeder, pg.RoleProvisioner, pg.RoleDLQWriter, pg.RoleDLQReader}},
	// Сервисы R2.5.6. tenant: публикатор tenants.outbox (И-24), удаление
	// данных организации в своей схеме (И-25), приглашения (И-5), перебор
	// организаций и заявок (И-6); ключи организаций — общие.
	{user: pg.TenantUser, schema: "tenants", group: pg.TenantsGroup, consumer: "tenant.",
		dsn: func(e *env) string { return e.db.TenantDSN }, extra: []string{"platform.tenant_keys"},
		set: []pg.SystemRole{pg.RoleTenantsPublisher, pg.RoleTenantsEraser, pg.RoleInvitationReader, pg.RoleTenantScanner,
			pg.RoleDLQWriter}},
	// identity: профили и корпоративный вход, удаление профилей (И-26).
	{user: pg.IdentityUser, schema: "profiles", group: pg.ProfilesGroup, consumer: "identity.", noOutbox: true,
		dsn: func(e *env) string { return e.db.IdentityDSN }, extra: []string{"platform.tenant_keys"},
		set: []pg.SystemRole{pg.RoleProfilesEraser, pg.RoleDLQWriter}},
	// admin: журналы и сводка состояния; запись журнала операторов — роль
	// alveola_audit_writer (pg.AuditPool, вне реестра), чтение (И-9),
	// уничтожение ключей (И-14).
	{user: pg.AdminUser, schema: "audit", group: pg.AuditGroup, consumer: "admin.", noOutbox: true,
		dsn: func(e *env) string { return e.db.PlatformAdminDSN }, extra: []string{"platform.tenant_keys"},
		set: []pg.SystemRole{pg.RoleAuditReader, pg.RoleKeyShredder, pg.RoleDLQWriter}},
	// Планировщик: очередь river и журнал запусков; задания по всем схемам
	// — служебными ролями (И-12, И-13, И-15).
	{user: pg.SchedulerUser, schema: "scheduler", group: pg.SchedulerGroup, consumer: "scheduler.", noOutbox: true,
		dsn: func(e *env) string { return e.db.SchedulerDSN },
		set: []pg.SystemRole{pg.RoleOutboxCleaner, pg.RoleDataEraser, pg.RoleActivityCleaner, pg.RoleDLQWriter}},
}

// auditWriter — роль записи журнала операторов (pg.AuditPool): не строка
// реестра, но пользователь admin входит в неё так же, только SET ROLE.
const auditWriter = "alveola_audit_writer"

func schemaUserConn(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dsn)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close(context.Background())) })
	return conn
}

func TestStep14_ServiceUserAttributes(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	for _, u := range schemaServiceUsers {
		var login, bypass, super, createRole, inherit bool
		require.NoError(t, e.admin.QueryRow(t.Context(), `
			SELECT rolcanlogin, rolbypassrls, rolsuper, rolcreaterole, rolinherit FROM pg_roles WHERE rolname = $1`,
			u.user).Scan(&login, &bypass, &super, &createRole, &inherit))
		assert.True(t, login, u.user)
		assert.False(t, bypass, "%s: BYPASSRLS", u.user)
		assert.False(t, super, "%s: SUPERUSER", u.user)
		assert.False(t, createRole, "%s: CREATEROLE", u.user)
		assert.False(t, inherit, "%s: умолчание для членства — без наследования", u.user)

		want := map[string]bool{u.group: true}
		for _, r := range u.set {
			want[string(r)] = false
		}
		if u.user == pg.AdminUser {
			want[auditWriter] = false
		}
		assert.Equal(t, want, userMemberships(t, e.admin, u.user), u.user)
	}
}

// Перебор каталога: права вне своей схемы — только журнал доставок,
// строки которого ограничены политикой.
func TestStep14_ServiceUserHasOnlyItsSchema(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	for _, u := range schemaServiceUsers {
		rows, err := e.admin.Query(t.Context(), `
			SELECT n.nspname || '.' || c.relname
			FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relkind IN ('r', 'p', 'v', 'm', 'S')
			  AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'testkit')
			  AND n.nspname NOT LIKE 'pg\_%'
			  AND (has_table_privilege($1, c.oid, 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')
			       OR has_any_column_privilege($1, c.oid, 'SELECT, INSERT, UPDATE, REFERENCES'))`, u.user)
		require.NoError(t, err)
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		if !u.noOutbox {
			assert.Contains(t, got, u.schema+".outbox", u.user)
		}
		for _, rel := range got {
			assert.True(t, strings.HasPrefix(rel, u.schema+".") || rel == "platform.bus_deliveries" ||
				slices.Contains(u.extra, rel), "%s: права на %s", u.user, rel)
		}

		conn := schemaUserConn(t, u.dsn(e))
		for _, stmt := range []string{
			`SELECT count(*) FROM tenants.tenants`,
			`SELECT count(*) FROM devices.devices`,
			`SELECT count(*) FROM platform.tenant_keys`,
			`SELECT count(*) FROM platform.failed_messages`,
			`SELECT count(*) FROM notifications.contact_channels`,
			`SELECT count(*) FROM ingestion.outbox`,
		} {
			if strings.Contains(stmt, " "+u.schema+".") || slices.ContainsFunc(u.extra, func(rel string) bool {
				return strings.HasSuffix(stmt, " "+rel)
			}) {
				continue
			}
			_, err := conn.Exec(t.Context(), stmt)
			assert.Equal(t, "42501", pgCode(err), "%s: %s", u.user, stmt)
		}
	}
}

// Переключиться можно только на служебные роли своей строки реестра.
func TestStep14_ServiceUserCannotSetForeignRole(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	for _, u := range schemaServiceUsers {
		conn := schemaUserConn(t, u.dsn(e))
		roles := []string{pg.AppRole, "alveola", "alveola_owner", u.group, pg.NotificationsGroup, pg.IngestionGroup,
			pg.TenantsGroup, pg.ProfilesGroup, pg.AuditGroup, pg.SchedulerGroup}
		if u.user != pg.AdminUser {
			roles = append(roles, auditWriter)
		}
		for _, r := range pg.SystemRoles {
			if !slices.Contains(u.set, r) {
				roles = append(roles, string(r))
			}
		}
		for _, role := range roles {
			_, err := conn.Exec(t.Context(), `SET ROLE `+pgx.Identifier{role}.Sanitize())
			assert.Error(t, err, "%s: %s", u.user, role)
		}
		for _, role := range u.set {
			_, err := conn.Exec(t.Context(), `SET ROLE `+pgx.Identifier{string(role)}.Sanitize())
			assert.NoError(t, err, "%s: %s", u.user, role)
			_, err = conn.Exec(t.Context(), `RESET ROLE`)
			require.NoError(t, err)
		}
	}
}

// Схема принадлежит группе: у рабочей роли прав на неё нет, у каждой
// таблицы схемы есть права группы (у исходящей — только вставка), функции
// river — у группы, политики рабочей роли адресованы и группе.
func TestStep14_SchemaBelongsToGroup(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	ctx := t.Context()
	for _, u := range schemaServiceUsers {
		var appUsage bool
		require.NoError(t, e.admin.QueryRow(ctx, `SELECT has_schema_privilege($1, $2, 'USAGE')`,
			pg.AppRole, u.schema).Scan(&appUsage))
		assert.False(t, appUsage, "рабочая роль: USAGE на схему %s", u.schema)

		rows, err := e.admin.Query(ctx, `
			SELECT c.relname FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $2 AND c.relkind IN ('r', 'p')
			  AND NOT has_table_privilege($1, c.oid, 'SELECT, INSERT, UPDATE, DELETE')`, u.group, u.schema)
		require.NoError(t, err)
		noGrant, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		// Таблица без прав группы допустима, только если до неё доходит
		// служебная роль сервиса (devices: коды привязки, сертификаты,
		// прошивка — только через И-1, роль выпуска, R2.5.5): иначе сервису
		// таблица недоступна вовсе.
		var orphans []string
		for _, table := range noGrant {
			reachable := false
			for _, role := range u.set {
				var ok bool
				require.NoError(t, e.admin.QueryRow(ctx, `SELECT has_table_privilege($1, $2, 'SELECT, INSERT, UPDATE, DELETE')`,
					string(role), u.schema+"."+table).Scan(&ok))
				reachable = reachable || ok
			}
			if !reachable {
				orphans = append(orphans, table)
			}
		}
		assert.Empty(t, orphans, "%s: таблица схемы без прав группы и служебных ролей сервиса", u.schema)

		rows, err = e.admin.Query(ctx, `
			SELECT p.oid::regprocedure::text FROM pg_proc p
			JOIN pg_namespace n ON n.oid = p.pronamespace
			WHERE n.nspname = $1 AND has_function_privilege($2, p.oid, 'EXECUTE')`, u.schema, pg.AppRole)
		require.NoError(t, err)
		appFuncs, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		assert.Empty(t, appFuncs, "%s: функции схемы у рабочей роли", u.schema)

		rows, err = e.admin.Query(ctx, `
			SELECT polrelid::regclass::text || ' ' || polname FROM pg_policy p
			JOIN pg_class c ON c.oid = p.polrelid JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $2 AND 'alveola_app'::regrole = ANY (p.polroles)
			  AND NOT $1::regrole = ANY (p.polroles)`, u.group, u.schema)
		require.NoError(t, err)
		missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		assert.Empty(t, missing, "%s: политика рабочей роли без группы сервиса", u.schema)
	}
}

// Журнал доставок: видны и пишутся только строки своих потребителей.
func TestStep14_ServiceSeesOwnBusDeliveries(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	ctx := t.Context()
	insert := `INSERT INTO platform.bus_deliveries (consumer, event_id, topic, partition_key, status, finished_at)
		VALUES ($1, $2, 't', 'k', 'PROCESSED', now())`
	foreign := "notification.step14-" + uuid.NewString()
	_, err := e.admin.Exec(ctx, insert, foreign, uuid.New())
	require.NoError(t, err)
	for _, u := range schemaServiceUsers {
		conn := schemaUserConn(t, u.dsn(e))
		_, err = conn.Exec(ctx, insert, u.consumer+"step14-"+uuid.NewString(), uuid.New())
		require.NoError(t, err, "%s: своя строка", u.user)
		_, err = conn.Exec(ctx, insert, "ingestion.step14-write", uuid.New())
		assert.Equal(t, "42501", pgCode(err), "%s: чужой потребитель", u.user)

		var n int
		require.NoError(t, conn.QueryRow(ctx, `SELECT count(*) FROM platform.bus_deliveries WHERE consumer = $1`,
			foreign).Scan(&n))
		assert.Zero(t, n, "%s: чужая строка не видна", u.user)
	}
}

// Gateway (R2.5.6) схемы не имеет: права — только журнал доставок своих
// подписок (префикс gateway.) и запись отказа (И-7).
func TestStep14_GatewayUserHasNoSchema(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)
	ctx := t.Context()
	assert.Equal(t, map[string]bool{pg.GatewayGroup: true, string(pg.RoleDLQWriter): false},
		userMemberships(t, e.admin, pg.GatewayUser))

	rows, err := e.admin.Query(ctx, `
		SELECT n.nspname || '.' || c.relname
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p', 'v', 'm', 'S')
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'testkit')
		  AND n.nspname NOT LIKE 'pg\_%'
		  AND (has_table_privilege($1, c.oid, 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')
		       OR has_any_column_privilege($1, c.oid, 'SELECT, INSERT, UPDATE, REFERENCES'))`, pg.GatewayUser)
	require.NoError(t, err)
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Equal(t, []string{"platform.bus_deliveries"}, got)

	conn := schemaUserConn(t, e.db.GatewayDSN)
	insert := `INSERT INTO platform.bus_deliveries (consumer, event_id, topic, partition_key, status, finished_at)
		VALUES ($1, $2, 't', 'k', 'PROCESSED', now())`
	_, err = conn.Exec(ctx, insert, "gateway.step14-"+uuid.NewString(), uuid.New())
	require.NoError(t, err)
	_, err = conn.Exec(ctx, insert, "tenant.step14-"+uuid.NewString(), uuid.New())
	assert.Equal(t, "42501", pgCode(err), "чужой потребитель")
	for _, stmt := range []string{`SELECT count(*) FROM tenants.users`, `SELECT count(*) FROM platform.tenant_keys`,
		`SELECT count(*) FROM audit.activity_log`} {
		_, err := conn.Exec(ctx, stmt)
		assert.Equal(t, "42501", pgCode(err), stmt)
	}
}
