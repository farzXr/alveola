//go:build isolation

package isolation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

// registryRow — строка реестра служебных доступов (tenant-isolation.md,
// раздел 5). Каждая строка обязана иметь тест (правило реестра 5,
// 06-data-contracts.md, раздел 4.3).
type registryRow struct {
	// ID — номер строки реестра.
	ID string
	// Role — служебная роль строки.
	Role pg.SystemRole
	// Tables — таблицы, на которые роли допустимо иметь права. Права на
	// любую другую таблицу — нарушение правила 2 реестра.
	Tables []string
	// Present сообщает, существуют ли объекты строки; nil — роли выдано
	// право хотя бы на одну из Tables либо на них есть политика для роли.
	// Признак — права и политики роли, а не существование таблицы: одна
	// таблица обслуживает несколько строк (devices.devices — И-1, И-4,
	// И-8), а создаёт её задача только одной из них (R0.3.2 — И-4).
	Present func(ctx context.Context, conn *pgx.Conn) (bool, error)
	// Check — проверка строки: разрешённая операция выполняется, любая
	// за пределами политики или прав — отклоняется. Добавляется задачей,
	// создающей объекты строки; пока их нет, Check == nil, и набор
	// проверяет, что их действительно нет.
	Check func(t *testing.T, e *env)
}

// registry — все строки реестра в порядке И-1…И-23.
var registry = []registryRow{
	// devices.device_claims — коды привязки (R0.5.1): их проверяет и
	// гасит привязка, а заносит загрузка партии.
	{ID: "И-1", Role: pg.RoleBinder, Tables: []string{"devices.devices", "devices.device_claims"}, Check: checkBinder},
	{ID: "И-2", Role: pg.RolePlatformAdmin, Present: devicesFunctionsPresent, Check: checkPlatformAdmin},
	// testkit.outbox — исходящая таблица-образец, созданная той же
	// функцией platform.create_outbox, что и таблицы модулей (R0.2.8).
	// ingestion.outbox — исходящая таблица конвейера приёма на R0–R1, где
	// шина — outbox и river (R0.3.4).
	// runtime.outbox — исходящая таблица Device Runtime (R0.5.5).
	{ID: "И-3", Role: pg.RoleOutboxPublisher, Tables: []string{"tenants.outbox", "devices.outbox", "rules.outbox", "ingestion.outbox", "runtime.outbox", "testkit.outbox"}, Check: checkOutboxPublisher},
	{ID: "И-4", Role: pg.RoleValidator, Tables: []string{"devices.devices"}, Check: checkValidator},
	{ID: "И-5", Role: pg.RoleInvitationReader, Tables: []string{"tenants.invitations"}, Check: checkInvitationReader},
	// tenants.data_requests — перебор незавершённых заявок планировщиком
	// (R1.5.2): наблюдатель сроков, подхват, истечение архивов.
	{ID: "И-6", Role: pg.RoleTenantScanner, Tables: []string{"tenants.tenants", "tenants.data_requests"}, Check: checkTenantScanner},
	{ID: "И-7", Role: pg.RoleDLQWriter, Tables: []string{"platform.failed_messages"}, Check: checkDLQWriter},
	// Привязанные устройства у владельца схемы (R2.5.5): засев обхода
	// Device Runtime — через порт ListBoundDevices, команды — И-22.
	{ID: "И-8", Role: pg.RoleLivenessSeeder, Tables: []string{"devices.devices"}, Check: checkLivenessSeeder},
	{ID: "И-9", Role: pg.RoleAuditReader, Tables: []string{"audit.audit_log"}, Check: checkAuditReader},
	// devices.device_certificates — реестр операционных сертификатов
	// (R1.1.3): выпуск без контекста организации. Обновление прошивки
	// (R1.2.1): выпуски, выкаты и состояние обновления устройств.
	{ID: "И-10", Role: pg.RoleProvisioner, Tables: []string{"devices.devices", "devices.device_certificates", "devices.device_crl",
		"devices.firmware_releases", "devices.firmware_rollouts", "devices.firmware_rollout_devices", "devices.device_firmware"},
		Check: checkProvisioner},
	// platform.failed_messages — классы отказов обработки показаний
	// устройства в консоли поддержки (R1.4.4).
	{ID: "И-11", Role: pg.RoleDLQReader, Tables: []string{"platform.failed_messages"}, Check: checkDLQReader},
	// Исходящие таблицы модулей и образец testkit.outbox (R1.5.1): очистка
	// опубликованных записей заданием планировщика.
	{ID: "И-12", Role: pg.RoleOutboxCleaner, Tables: []string{"tenants.outbox", "devices.outbox", "rules.outbox", "ingestion.outbox",
		"runtime.outbox", "testkit.outbox"}, Check: checkOutboxCleaner},
	// Удаление данных организации по заявке (R1.5.3): таблицы организации,
	// исходящие таблицы (только опубликованные записи) и очередь
	// неразобранных.
	{ID: "И-13", Role: pg.RoleDataEraser, Tables: eraserTables, Check: checkDataEraser},
	// Уничтожение ключей организации (R1.5.4): только platform.tenant_keys.
	{ID: "И-14", Role: pg.RoleKeyShredder, Tables: []string{"platform.tenant_keys"}, Check: checkKeyShredder},
	// Очистка журнала действий организаций по сроку хранения (R2.7.1).
	{ID: "И-15", Role: pg.RoleActivityCleaner, Tables: []string{"audit.activity_log"}, Check: checkActivityCleaner},
	// Удаление данных организации в схеме notifications (R2.5.1): роль, в
	// которую входит и пользователь сервиса.
	{ID: "И-16", Role: pg.RoleNotificationsEraser, Tables: notificationsEraserTables, Check: checkNotificationsEraser},
	// Публикатор шины сервиса Telemetry Ingestion (R2.5.3): только
	// исходящая таблица конвейера.
	{ID: "И-17", Role: pg.RoleIngestionPublisher, Tables: []string{"ingestion.outbox"},
		Check: servicePublisherCheck("И-17", pg.RoleIngestionPublisher, "ingestion.outbox")},
	// Сервис Monitoring & Rules (R2.5.4): публикатор rules.outbox и удаление
	// данных организации в схеме rules.
	{ID: "И-18", Role: pg.RoleRulesPublisher, Tables: []string{"rules.outbox"},
		Check: servicePublisherCheck("И-18", pg.RoleRulesPublisher, "rules.outbox")},
	{ID: "И-19", Role: pg.RoleRulesEraser, Tables: rulesEraserTables,
		Check: schemaEraserCheck("И-19", pg.RoleRulesEraser, rulesEraserTables)},
	// Сервис Device Runtime (R2.5.4): публикатор runtime.outbox и удаление
	// команд организации.
	{ID: "И-20", Role: pg.RoleRuntimePublisher, Tables: []string{"runtime.outbox"},
		Check: servicePublisherCheck("И-20", pg.RoleRuntimePublisher, "runtime.outbox")},
	{ID: "И-21", Role: pg.RoleRuntimeEraser, Tables: runtimeEraserTables,
		Check: schemaEraserCheck("И-21", pg.RoleRuntimeEraser, runtimeEraserTables)},
	// Засев отметок недоставленных команд Device Runtime (R1.2.3; с R2.5.5 —
	// своя роль вместо И-8) и публикатор devices.outbox сервиса devices.
	{ID: "И-22", Role: pg.RoleRuntimeSeeder, Tables: []string{"runtime.device_commands"}, Check: checkRuntimeSeeder},
	{ID: "И-23", Role: pg.RoleDevicesPublisher, Tables: []string{"devices.outbox"},
		Check: servicePublisherCheck("И-23", pg.RoleDevicesPublisher, "devices.outbox")},
	// Сервисы tenant и identity (R2.5.6): публикатор tenants.outbox,
	// удаление данных организации в схемах tenants и profiles.
	{ID: "И-24", Role: pg.RoleTenantsPublisher, Tables: []string{"tenants.outbox"},
		Check: servicePublisherCheck("И-24", pg.RoleTenantsPublisher, "tenants.outbox")},
	{ID: "И-25", Role: pg.RoleTenantsEraser, Tables: tenantsEraserTables,
		Check: schemaEraserCheck("И-25", pg.RoleTenantsEraser, tenantsEraserTables)},
	{ID: "И-26", Role: pg.RoleProfilesEraser, Tables: profilesEraserTables,
		Check: schemaEraserCheck("И-26", pg.RoleProfilesEraser, profilesEraserTables)},
}

// tenantsEraserTables — таблицы строки И-25 в порядке удаления, как у
// задания удаления данных (repo.DataRequestRepo): роли на площадках — до
// площадок и участников.
var tenantsEraserTables = []string{
	"tenants.invitations", "tenants.user_site_roles", "tenants.sites", "tenants.users", "tenants.tenants",
}

// profilesEraserTables — таблицы строки И-26.
var profilesEraserTables = []string{"profiles.sso_configs", "profiles.profiles"}

// rulesEraserTables — таблицы строки И-19.
var rulesEraserTables = []string{"rules.rules", "rules.alerts", "rules.rule_eval_state", "rules.device_sites"}

// runtimeEraserTables — таблицы строки И-21.
var runtimeEraserTables = []string{"runtime.device_commands"}

// notificationsEraserTables — таблицы строки И-16.
var notificationsEraserTables = []string{
	"notifications.notification_deliveries", "notifications.alert_progress", "notifications.contact_channels",
	"notifications.notification_preferences", "notifications.push_policies",
}

// eraserTables — таблицы строки И-13. Таблицы схем выделенных сервисов —
// у их ролей (И-16, И-19, И-21, И-25, И-26); исходящие таблицы, очередь
// неразобранных и журнал действий организации — задания планировщика —
// остаются здесь.
var eraserTables = []string{
	"platform.failed_messages", "audit.activity_log",
	"tenants.outbox", "devices.outbox", "rules.outbox", "ingestion.outbox", "runtime.outbox", "testkit.outbox",
}

// devicesFunctionsPresent — И-2 работает через функции SECURITY DEFINER
// devices.unbind и devices.rebind (и devices.block, R1.6.2), а не через
// права на таблицу.
func devicesFunctionsPresent(ctx context.Context, conn *pgx.Conn) (bool, error) {
	var n int
	err := conn.QueryRow(ctx, `
		SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname = 'devices' AND p.proname IN ('unbind', 'rebind')`).Scan(&n)
	return n > 0, err
}

func (r registryRow) present(t *testing.T, e *env) bool {
	t.Helper()
	if r.Present != nil {
		ok, err := r.Present(t.Context(), e.admin)
		require.NoError(t, err)
		return ok
	}
	var granted bool
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT EXISTS (
		    SELECT 1 FROM information_schema.role_table_grants
		    WHERE grantee = $1 AND table_schema || '.' || table_name = ANY ($2)
		    UNION ALL
		    SELECT 1 FROM information_schema.column_privileges
		    WHERE grantee = $1 AND table_schema || '.' || table_name = ANY ($2)
		    UNION ALL
		    SELECT 1 FROM pg_policy p
		    JOIN pg_class c ON c.oid = p.polrelid
		    JOIN pg_namespace n ON n.oid = c.relnamespace
		    WHERE $1::regrole = ANY (p.polroles) AND n.nspname || '.' || c.relname = ANY ($2))`,
		string(r.Role), r.Tables).Scan(&granted))
	return granted
}

// Реестр в наборе совпадает с перечнем ролей в коде (pg.SystemRoles) и с
// миграцией: строка без роли или роль без строки — расхождение.
func TestStep9_RegistryCoversEverySystemRole(t *testing.T) {
	t.Parallel()
	var roles []pg.SystemRole
	for _, r := range registry {
		roles = append(roles, r.Role)
	}
	assert.Equal(t, pg.SystemRoles, roles)
}

// Шаг 9 (10-test-strategy.md, раздел 5; tenant-isolation.md, раздел 6,
// шаг 6): для каждой строки реестра.
func TestStep9_ServiceAccessRegistry(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 2)

	for _, row := range registry {
		t.Run(row.ID, func(t *testing.T) {
			role := string(row.Role)

			// Атрибуты роли: войти под ней нельзя, RLS она не обходит.
			var login, bypass, super bool
			require.NoError(t, e.admin.QueryRow(t.Context(),
				`SELECT rolcanlogin, rolbypassrls, rolsuper FROM pg_roles WHERE rolname = $1`,
				role).Scan(&login, &bypass, &super))
			assert.False(t, login, "%s: LOGIN", role)
			assert.False(t, bypass, "%s: BYPASSRLS", role)
			assert.False(t, super, "%s: SUPERUSER", role)

			// Членство alveola — без наследования (00-conventions.md,
			// раздел 10.1): политики роли не действуют на рабочие запросы.
			var inherit, set bool
			require.NoError(t, e.admin.QueryRow(t.Context(), `
				SELECT m.inherit_option, m.set_option FROM pg_auth_members m
				WHERE m.roleid = $1::regrole AND m.member = 'alveola'::regrole`,
				role).Scan(&inherit, &set))
			assert.False(t, inherit, "%s: alveola наследует роль", role)
			assert.True(t, set, "%s: alveola не может переключиться на роль", role)

			// Правило 2 реестра: права — только на таблицы строки.
			rows, err := e.admin.Query(t.Context(), `
				SELECT DISTINCT table_schema || '.' || table_name
				FROM information_schema.role_table_grants WHERE grantee = $1
				UNION
				SELECT DISTINCT table_schema || '.' || table_name
				FROM information_schema.column_privileges WHERE grantee = $1`, role)
			require.NoError(t, err)
			granted, err := pgx.CollectRows(rows, pgx.RowTo[string])
			require.NoError(t, err)
			for _, table := range granted {
				assert.True(t, slices.Contains(row.Tables, table),
					"%s (%s): права на %s вне строки реестра", role, row.ID, table)
			}

			// Операция за пределами прав отклоняется: таблица организации,
			// не входящая в строку реестра.
			// И-1…И-10 tenant-isolation.md: проверка отказа служебной роли.
			err = e.pool.InSystemTx(t.Context(), row.Role, func(tx pgx.Tx) error {
				_, err := tx.Exec(t.Context(), `SELECT count(*) FROM testkit.tenant_probe`)
				return err
			})
			assert.Equal(t, "42501", pgCode(err), "%s: чтение чужой таблицы не отклонено: %v", role, err)

			present := row.present(t, e)
			switch {
			case row.Check != nil:
				row.Check(t, e)
			case present:
				t.Fatalf("объекты строки %s (%v) существуют, а проверки строки нет: "+
					"задача, создавшая их, обязана добавить Check в registry", row.ID, row.Tables)
			}
		})
	}
}

// checkAuditReader — И-9 (TC-FR35-03): роль чтения журнала видит записи
// всех организаций и записи уровня платформы; рабочая роль — только
// записи своей организации; вставка и изменение под ролью чтения
// отклоняются.
func checkAuditReader(t *testing.T, e *env) {
	t.Helper()
	platformID := uuid.New()
	require.NoError(t, e.pool.AuditPool().InTx(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `
			INSERT INTO audit.audit_log (audit_id, tenant_id, actor_type, actor_id, action,
			                             target_type, target_id, reason_code, phase, outcome)
			VALUES ($1, NULL, 'PLATFORM_OPERATOR', 'op-1', 'LIMIT_OVERRIDE_SET',
			        'platform', 'limits', 'MAINTENANCE', 'SINGLE', 'SUCCEEDED')`, platformID)
		return err
	}))

	// И-9 tenant-isolation.md: чтение поперёк организаций.
	require.NoError(t, e.pool.InSystemTx(t.Context(), pg.RoleAuditReader, func(tx pgx.Tx) error {
		var a, b, platform int
		err := tx.QueryRow(t.Context(), `
			SELECT count(*) FILTER (WHERE tenant_id = $1),
			       count(*) FILTER (WHERE tenant_id = $2),
			       count(*) FILTER (WHERE tenant_id IS NULL)
			FROM audit.audit_log`, e.tenants.A.ID, e.tenants.B.ID).Scan(&a, &b, &platform)
		require.NoError(t, err)
		assert.Equal(t, len(e.tenants.A.AuditIDs), a, "записи tenant-A видны роли чтения")
		assert.Equal(t, len(e.tenants.B.AuditIDs), b, "записи tenant-B видны роли чтения")
		assert.Equal(t, 1, platform, "запись уровня платформы видна роли чтения")
		return nil
	}))

	// Разрешено только чтение.
	for _, stmt := range []string{
		`INSERT INTO audit.audit_log (audit_id, actor_type, actor_id, action, target_type,
		                              target_id, reason_code, phase, outcome)
		 VALUES (gen_random_uuid(), 'SYSTEM', 'x', 'x', 'x', 'x', 'x', 'SINGLE', 'FAILED')`,
		`UPDATE audit.audit_log SET reason_code = 'x'`,
		`DELETE FROM audit.audit_log`,
	} {
		// И-9 tenant-isolation.md: операция за пределами прав роли чтения.
		err := e.pool.InSystemTx(t.Context(), pg.RoleAuditReader, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "роль чтения: %s", stmt)
	}

	// Рабочая роль видит только записи своей организации, без записей
	// уровня платформы.
	require.NoError(t, e.pool.InTenantTx(t.Context(), e.tenants.A.ID, func(tx pgx.Tx) error {
		rows, err := tx.Query(t.Context(), `SELECT audit_id FROM audit.audit_log`)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		require.NoError(t, err)
		assert.ElementsMatch(t, e.tenants.A.AuditIDs, ids)
		return nil
	}))
}

// checkOutboxPublisher — И-3 (TC-NFR-SEC7-02): публикатор читает записи
// всех организаций и меняет только колонки аренды; изменение тела,
// вставка и удаление отклоняются. Рабочая роль только добавляет записи
// своей организации и не читает таблицу. Проверяется на образце
// testkit.outbox; у каждой существующей таблицы модуля — тот же шаблон
// защиты, что у образца (таблицы создаёт одна функция).
func checkOutboxPublisher(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()

	// И-3 tenant-isolation.md: чтение записей разных организаций.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleOutboxPublisher, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM testkit.outbox`)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		require.NoError(t, err)
		want := append(slices.Clone(e.tenants.A.OutboxIDs), e.tenants.B.OutboxIDs...)
		assert.ElementsMatch(t, want, ids, "публикатор видит записи обеих организаций")

		// Колонки аренды и отметки изменяются.
		_, err = tx.Exec(ctx, `
			UPDATE testkit.outbox
			SET locked_until = now(), attempts = attempts + 1, last_error = 'x', published_at = now()
			WHERE id = $1`, e.tenants.A.OutboxIDs[0])
		return err
	}))

	for _, stmt := range []string{
		`UPDATE testkit.outbox SET payload = '{"x":1}'`,
		`UPDATE testkit.outbox SET tenant_id = gen_random_uuid()`,
		`INSERT INTO testkit.outbox (id, tenant_id, relation_key, kind, topic, event_type, payload, created_at)
		 VALUES (gen_random_uuid(), gen_random_uuid(), 'k', 'DOMAIN_EVENT', 't', 'e', '{}', now())`,
		`DELETE FROM testkit.outbox`,
	} {
		// И-3 tenant-isolation.md: операция за пределами прав публикатора.
		err := e.pool.InSystemTx(ctx, pg.RoleOutboxPublisher, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "публикатор: %s", stmt)
	}

	// Рабочая роль: чтение отклоняется правами, запись чужой организации —
	// политикой WITH CHECK, своей — проходит.
	err := e.pool.InTenantTx(ctx, e.tenants.A.ID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT 1 FROM testkit.outbox`)
		return err
	})
	assert.Equal(t, "42501", pgCode(err), "рабочая роль читает outbox")
	insert := func(tenant uuid.UUID) error {
		return e.pool.InTenantTx(ctx, e.tenants.A.ID, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				INSERT INTO testkit.outbox (id, tenant_id, relation_key, kind, topic, event_type, payload, created_at)
				VALUES (gen_random_uuid(), $1, 'k', 'DOMAIN_EVENT', 't', 'e', '{}', now())`, tenant)
			return err
		})
	}
	assert.NoError(t, insert(e.tenants.A.ID), "запись своей организации")
	assert.Equal(t, "42501", pgCode(insert(e.tenants.B.ID)), "запись чужой организации")

	// Таблицы модулей защищены тем же шаблоном, что образец.
	reference := policiesOf(t, e, "testkit.outbox")
	require.Len(t, reference, 7, "политики образца: tenant_isolation, publisher_read, publisher_lease, очистки (И-12) и удаления (И-13)")
	for _, table := range []string{"tenants.outbox", "devices.outbox", "rules.outbox", "ingestion.outbox", "runtime.outbox"} {
		var exists bool
		require.NoError(t, e.admin.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists))
		if !exists {
			continue
		}
		assert.Equal(t, ownPolicies(table, reference), policiesOf(t, e, table), "%s: политики отличаются от шаблона", table)
	}
}

// serviceOutboxes — исходящие таблицы выделенных сервисов: группа прав
// схемы и роль публикатора сервиса (R2.5.3, R2.5.4).
var serviceOutboxes = map[string]struct {
	group     string
	publisher pg.SystemRole
}{
	"ingestion.outbox": {pg.IngestionGroup, pg.RoleIngestionPublisher},
	"rules.outbox":     {pg.RulesGroup, pg.RoleRulesPublisher},
	"runtime.outbox":   {pg.RuntimeGroup, pg.RoleRuntimePublisher},
	"devices.outbox":   {pg.DevicesGroup, pg.RoleDevicesPublisher},
	"tenants.outbox":   {pg.TenantsGroup, pg.RoleTenantsPublisher},
}

// ownPolicies — политики образца для таблицы модуля. У выделенного сервиса
// адресаты шире: рабочая политика — и группе прав сервиса, публикатор — и
// своей роли публикатора (И-17, И-18, И-20, И-23).
func ownPolicies(table string, reference []string) []string {
	svc, ok := serviceOutboxes[table]
	if !ok {
		return reference
	}
	out := make([]string, 0, len(reference))
	for _, p := range reference {
		switch {
		case strings.HasPrefix(p, "tenant_isolation:"):
			p += "," + svc.group
		case strings.HasPrefix(p, "publisher_read:"), strings.HasPrefix(p, "publisher_lease:"):
			p += "," + string(svc.publisher)
		}
		out = append(out, p)
	}
	return out
}

// servicePublisherCheck — публикатор выделенного сервиса (И-17, R2.5.3;
// И-18, И-20, R2.5.4) читает и арендует записи своей исходящей таблицы
// всех организаций, тело и организацию записи не меняет, записей не
// добавляет и не удаляет, исходящих таблиц других модулей не читает.
func servicePublisherCheck(id string, role pg.SystemRole, table string) func(t *testing.T, e *env) {
	return func(t *testing.T, e *env) {
		t.Helper()
		ctx := t.Context()
		a, b := e.tenants.A.ID, e.tenants.B.ID
		ids := []uuid.UUID{uuid.New(), uuid.New()}
		for i, tenant := range []uuid.UUID{a, b} {
			_, err := e.admin.Exec(ctx, `
				INSERT INTO `+table+` (id, tenant_id, relation_key, kind, topic, event_type, payload, created_at)
				VALUES ($1, $2, 'k', 'DOMAIN_EVENT', 't', 'e', '{}', now())`, ids[i], tenant)
			require.NoError(t, err)
		}
		t.Cleanup(func() {
			_, err := e.admin.Exec(context.Background(), `DELETE FROM `+table+` WHERE id = ANY ($1)`, ids)
			assert.NoError(t, err)
		})

		// И-17, И-18, И-20, И-23 tenant-isolation.md: чтение и аренда записей
		// разных организаций.
		require.NoError(t, e.pool.InSystemTx(ctx, role, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT id FROM `+table+` WHERE id = ANY ($1)`, ids)
			if err != nil {
				return err
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			require.NoError(t, err)
			assert.ElementsMatch(t, ids, got, "%s: публикатор видит записи обеих организаций", id)
			_, err = tx.Exec(ctx, `
				UPDATE `+table+`
				SET locked_until = now(), attempts = attempts + 1, last_error = 'x', published_at = now()
				WHERE id = ANY ($1)`, ids)
			return err
		}), id)

		stmts := []string{
			`UPDATE ` + table + ` SET payload = '{"x":1}'`,
			`UPDATE ` + table + ` SET tenant_id = gen_random_uuid()`,
			`INSERT INTO ` + table + ` (id, tenant_id, relation_key, kind, topic, event_type, payload, created_at)
			 VALUES (gen_random_uuid(), gen_random_uuid(), 'k', 'DOMAIN_EVENT', 't', 'e', '{}', now())`,
			`DELETE FROM ` + table,
			`SELECT id FROM testkit.outbox`,
		}
		for other := range serviceOutboxes {
			if other != table {
				stmts = append(stmts, `SELECT id FROM `+other)
			}
		}
		for _, stmt := range stmts {
			// И-17, И-18, И-20 tenant-isolation.md: операция за пределами
			// прав публикатора.
			err := e.pool.InSystemTx(ctx, role, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, stmt)
				return err
			})
			assert.Equal(t, "42501", pgCode(err), "%s: публикатор сервиса: %s", id, stmt)
		}
	}
}

// schemaEraserCheck — удаление данных организации в схеме выделенного
// сервиса (И-19, И-21, R2.5.4): с контекстом организации A удаляются только
// её строки таблиц tables; чтение данных, изменение и чужие схемы — отказ;
// без контекста строк не видно.
func schemaEraserCheck(id string, role pg.SystemRole, tables []string) func(t *testing.T, e *env) {
	return func(t *testing.T, e *env) {
		t.Helper()
		ctx := t.Context()
		a, b := e.tenants.A, e.tenants.B
		if slices.Contains(tables, "rules.device_sites") {
			// Проекции привязок в общей фикстуре нет: строки обеих
			// организаций — здесь.
			devs := []uuid.UUID{uuid.New(), uuid.New()}
			for i, tenant := range []uuid.UUID{a.ID, b.ID} {
				_, err := e.admin.Exec(ctx, `INSERT INTO rules.device_sites (tenant_id, device_id, changed_at)
					VALUES ($1, $2, now())`, tenant, devs[i])
				require.NoError(t, err)
			}
			t.Cleanup(func() {
				_, err := e.admin.Exec(context.Background(), `DELETE FROM rules.device_sites WHERE device_id = ANY ($1)`, devs)
				assert.NoError(t, err)
			})
		}
		if slices.Contains(tables, "tenants.user_site_roles") {
			// Ролей на площадках в общей фикстуре нет: роль владельца на
			// площадке в каждой организации — здесь.
			grants := []uuid.UUID{uuid.New(), uuid.New()}
			for i, tn := range []testkit.Tenant{a, b} {
				_, err := e.admin.Exec(ctx, `
					INSERT INTO tenants.user_site_roles (grant_id, tenant_id, user_id, site_id, role, granted_by_user_id, granted_at)
					VALUES ($1, $2, $3, $4, 'ADMIN', $3, now())`, grants[i], tn.ID, tn.UserIDs[0], tn.SiteIDs[0])
				require.NoError(t, err)
			}
			t.Cleanup(func() {
				_, err := e.admin.Exec(context.Background(), `DELETE FROM tenants.user_site_roles WHERE grant_id = ANY ($1)`, grants)
				assert.NoError(t, err)
			})
		}
		want := make(map[string]int64, len(tables))
		for _, table := range tables {
			var n int64
			require.NoError(t, e.admin.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE tenant_id = $1`, a.ID).Scan(&n))
			require.Positive(t, n, "фикстура: строки A в %s", table)
			want[table] = n
		}

		// И-19, И-21 tenant-isolation.md: удаление данных организации A.
		err := e.pool.InSystemTenantTx(ctx, role, a.ID, func(tx pgx.Tx) error {
			for _, table := range tables {
				tag, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE tenant_id = $1 OR tenant_id = $2`, a.ID, b.ID)
				require.NoError(t, err, table)
				assert.Equal(t, want[table], tag.RowsAffected(), "%s: удалены только строки A", table)
			}
			return errRollback
		})
		require.ErrorIs(t, err, errRollback)

		// Роль читает только tenant_id: чтение всей строки и изменение —
		// отказ.
		stmts := []string{
			`SELECT * FROM ` + tables[0],
			`UPDATE ` + tables[0] + ` SET tenant_id = tenant_id`,
			`DELETE FROM notifications.contact_channels`,
			`DELETE FROM platform.tenant_keys`,
		}
		others := append(append(append(append([]string{"tenants.users"}, rulesEraserTables...), runtimeEraserTables...),
			tenantsEraserTables...), profilesEraserTables...)
		for _, other := range others {
			stmt := `DELETE FROM ` + other
			if !slices.Contains(tables, other) && !slices.Contains(stmts, stmt) {
				stmts = append(stmts, stmt)
			}
		}
		for _, stmt := range stmts {
			// И-19, И-21 tenant-isolation.md: операция за пределами прав
			// удаления.
			err := e.pool.InSystemTenantTx(ctx, role, a.ID, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, stmt)
				return err
			})
			assert.Equal(t, "42501", pgCode(err), "%s: %s", id, stmt)
		}

		// И-19, И-21 tenant-isolation.md: без контекста организации — ни
		// одной строки.
		err = e.pool.InSystemTx(ctx, role, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `DELETE FROM `+tables[0])
			require.NoError(t, err)
			assert.Zero(t, tag.RowsAffected(), "%s: без контекста роль строк не видит", id)
			return errRollback
		})
		require.ErrorIs(t, err, errRollback)
	}
}

// checkOutboxCleaner — И-12 (R1.5.1): роль очистки удаляет опубликованные
// записи ВСЕХ организаций и не видит неопубликованных; тело записи ей
// недоступно, изменить или добавить запись она не может, чужих таблиц не
// читает.
func checkOutboxCleaner(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()
	// Запись A — опубликована давно, запись B — не опубликована.
	_, err := e.admin.Exec(ctx, `UPDATE testkit.outbox SET published_at = now() - interval '8 days' WHERE id = $1`,
		e.tenants.A.OutboxIDs[0])
	require.NoError(t, err)
	_, err = e.admin.Exec(ctx, `UPDATE testkit.outbox SET published_at = NULL WHERE id = $1`, e.tenants.B.OutboxIDs[0])
	require.NoError(t, err)
	// Ещё одна давно опубликованная запись B: роль удаляет поперёк
	// организаций.
	extra := uuid.New()
	_, err = e.admin.Exec(ctx, `
		INSERT INTO testkit.outbox (id, tenant_id, relation_key, kind, topic, event_type, payload, created_at, published_at)
		VALUES ($1, $2, 'k', 'DOMAIN_EVENT', 't', 'e', '{}', now() - interval '9 days', now() - interval '8 days')`,
		extra, e.tenants.B.ID)
	require.NoError(t, err)

	// И-12 tenant-isolation.md: удаление опубликованных записей по сроку.
	var deleted []uuid.UUID
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleOutboxCleaner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM testkit.outbox`)
		if err != nil {
			return err
		}
		visible, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		require.NoError(t, err)
		assert.NotContains(t, visible, e.tenants.B.OutboxIDs[0], "неопубликованная запись роли не видна")
		rows, err = tx.Query(ctx, `DELETE FROM testkit.outbox WHERE published_at < now() - interval '7 days' RETURNING id`)
		if err != nil {
			return err
		}
		deleted, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	}))
	assert.ElementsMatch(t, []uuid.UUID{e.tenants.A.OutboxIDs[0], extra}, deleted, "удалены опубликованные записи обеих организаций")

	// Неопубликованная запись не удаляется и без условия срока.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleOutboxCleaner, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM testkit.outbox WHERE id = $1`, e.tenants.B.OutboxIDs[0])
		if err == nil {
			assert.Zero(t, tag.RowsAffected(), "неопубликованная запись удалена")
		}
		return err
	}))

	for _, stmt := range []string{
		`SELECT payload FROM testkit.outbox`,
		`UPDATE testkit.outbox SET published_at = NULL`,
		`INSERT INTO testkit.outbox (id, tenant_id, relation_key, kind, topic, event_type, payload, created_at)
		 VALUES (gen_random_uuid(), gen_random_uuid(), 'k', 'DOMAIN_EVENT', 't', 'e', '{}', now())`,
		`SELECT 1 FROM tenants.users`,
		`DELETE FROM tenants.tenants`,
	} {
		// И-12 tenant-isolation.md: операция за пределами прав очистки.
		err := e.pool.InSystemTx(ctx, pg.RoleOutboxCleaner, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "очистка: %s", stmt)
	}
}

// errRollback — откат проверочной транзакции: строки фикстуры остаются.
var errRollback = errors.New("откат проверки")

// checkDataEraser — И-13 (R1.5.3): с контекстом организации A роль
// удаляет строки A и не видит строк B; содержимого строк не читает,
// строки не меняет и не вставляет; из исходящей таблицы удаляет
// опубликованные записи и не взятые публикатором записи отношений; без
// контекста не удаляет ничего. Удаления
// выполняются в транзакции с откатом — фикстура не меняется.
func checkDataEraser(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()
	a, b := e.tenants.A, e.tenants.B
	// Собственные записи образца (строки фикстуры к этому моменту изменены
	// проверкой И-12): опубликованные события A и B, неопубликованное
	// событие A, неопубликованные отношения A — свободное и взятое
	// публикатором.
	for _, row := range []struct {
		tenant    uuid.UUID
		published bool
		relation  bool
		leased    bool
	}{{a.ID, true, false, false}, {b.ID, true, false, false}, {a.ID, false, false, false},
		{a.ID, false, true, false}, {a.ID, false, true, true}, {b.ID, false, true, false}} {
		_, err := e.admin.Exec(ctx, `
			INSERT INTO testkit.outbox (id, tenant_id, relation_key, kind, op, topic, event_type, payload, created_at,
			                            published_at, locked_until)
			VALUES (gen_random_uuid(), $1, 'k', CASE WHEN $3 THEN 'RELATION' ELSE 'DOMAIN_EVENT' END,
			        CASE WHEN $3 THEN 'WRITE' END, 't', 'e', '{}', now(), CASE WHEN $2 THEN now() END,
			        CASE WHEN $4 THEN now() + interval '1 minute' END)`,
			row.tenant, row.published, row.relation, row.leased)
		require.NoError(t, err)
	}
	tables := []string{"audit.activity_log"}
	want := make(map[string]int64, len(tables))
	for _, table := range tables {
		var n int64
		require.NoError(t, e.admin.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE tenant_id = $1`, a.ID).Scan(&n))
		require.Positive(t, n, "фикстура: строки A в %s", table)
		want[table] = n
	}
	var wantDeleted, wantPending int64
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE published_at IS NOT NULL
		                          OR (kind = 'RELATION' AND (locked_until IS NULL OR locked_until < now()))),
		       count(*) FILTER (WHERE published_at IS NULL AND (kind = 'DOMAIN_EVENT' OR locked_until >= now()))
		FROM testkit.outbox WHERE tenant_id = $1`, a.ID).Scan(&wantDeleted, &wantPending))
	require.Positive(t, wantPending)

	// И-13 tenant-isolation.md: удаление данных организации A.
	err := e.pool.InSystemTenantTx(ctx, pg.RoleDataEraser, a.ID, func(tx pgx.Tx) error {
		for _, table := range tables {
			tag, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE tenant_id = $1 OR tenant_id = $2`, a.ID, b.ID)
			require.NoError(t, err, table)
			assert.Equal(t, want[table], tag.RowsAffected(), "%s: удалены только строки A", table)
		}
		tag, err := tx.Exec(ctx, `DELETE FROM testkit.outbox`)
		require.NoError(t, err)
		assert.Equal(t, wantDeleted, tag.RowsAffected(), "удалены опубликованные и свободные записи отношений A")
		var pending int64
		require.NoError(t, tx.QueryRow(ctx, `SELECT count(*) FROM testkit.outbox WHERE published_at IS NULL`).Scan(&pending))
		assert.Equal(t, wantPending, pending, "неопубликованные события и взятые отношения A видны (шаг ждёт их публикации)")
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)

	for _, stmt := range []string{
		`SELECT name FROM tenants.tenants`,
		`SELECT email_ciphertext FROM tenants.users`,
		`SELECT payload FROM testkit.outbox`,
		`SELECT actor_id FROM audit.activity_log`,
		`UPDATE tenants.sites SET name = 'x'`,
		// Таблицы схем выделенных сервисов — у их ролей (И-16, И-19, И-21,
		// И-25, И-26).
		`DELETE FROM rules.alerts`,
		`DELETE FROM tenants.sites`,
		`DELETE FROM tenants.tenants`,
		`DELETE FROM profiles.profiles`,
		`DELETE FROM runtime.device_commands`,
		`INSERT INTO tenants.sites (site_id, tenant_id, name, created_at) VALUES (gen_random_uuid(), gen_random_uuid(), 'x', now())`,
		`DELETE FROM platform.tenant_keys`,
		`DELETE FROM tenants.data_requests`,
		`DELETE FROM audit.audit_log`,
	} {
		// И-13 tenant-isolation.md: операция за пределами прав удаления.
		err := e.pool.InSystemTenantTx(ctx, pg.RoleDataEraser, a.ID, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "удаление: %s", stmt)
	}

	// Без контекста организации — ни одной строки.
	err = e.pool.InSystemTx(ctx, pg.RoleDataEraser, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM audit.activity_log`)
		require.NoError(t, err)
		assert.Zero(t, tag.RowsAffected(), "без контекста роль строк не видит")
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
}

// checkKeyShredder — И-14 (R1.5.4): с контекстом организации A роль
// удаляет версии ключа A и ни одной версии B; обёрнутых ключей не читает,
// ключей не вставляет и не меняет, других таблиц не касается; без
// контекста — ни строки. Удаление — в транзакции с откатом.
func checkKeyShredder(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()
	a, b := e.tenants.A, e.tenants.B
	var want int
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT count(*) FROM platform.tenant_keys WHERE tenant_id = $1`, a.ID).Scan(&want))
	require.Positive(t, want, "фикстура: ключ организации A")

	// И-14 tenant-isolation.md: уничтожение ключей организации A.
	err := e.pool.InSystemTenantTx(ctx, pg.RoleKeyShredder, a.ID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `DELETE FROM platform.tenant_keys WHERE tenant_id = $1 OR tenant_id = $2 RETURNING version`,
			a.ID, b.ID)
		require.NoError(t, err)
		versions, err := pgx.CollectRows(rows, pgx.RowTo[int32])
		require.NoError(t, err)
		assert.Len(t, versions, want, "уничтожены только версии ключа A")
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)

	for _, stmt := range []string{
		`SELECT wrapped_key FROM platform.tenant_keys`,
		`UPDATE platform.tenant_keys SET kek_id = 'x'`,
		`INSERT INTO platform.tenant_keys (tenant_id, version, wrapped_key, kek_id) VALUES (gen_random_uuid(), 1, '\x00', 'k')`,
		`DELETE FROM tenants.users`,
		`DELETE FROM tenants.data_requests`,
		`INSERT INTO audit.audit_log (audit_id, actor_type, actor_id, action, target_type, target_id, reason_code, phase, outcome)
		 VALUES (gen_random_uuid(), 'SYSTEM', 'x', 'X', 'X', 'x', 'X', 'SINGLE', 'SUCCEEDED')`,
	} {
		// И-14 tenant-isolation.md: операция за пределами прав уничтожения.
		err := e.pool.InSystemTenantTx(ctx, pg.RoleKeyShredder, a.ID, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "уничтожение ключей: %s", stmt)
	}

	err = e.pool.InSystemTx(ctx, pg.RoleKeyShredder, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM platform.tenant_keys`)
		require.NoError(t, err)
		assert.Zero(t, tag.RowsAffected(), "без контекста роль ключей не видит")
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
}

// checkActivityCleaner — И-15 (R2.7.1): роль очистки журнала действий
// организаций видит и удаляет записи с истёкшим сроком хранения ВСЕХ
// организаций, а действующих записей не видит и не удаляет даже без
// условия срока; содержимого записи (субъект, объект) не читает, записи
// не меняет и не вставляет, чужих таблиц не касается.
func checkActivityCleaner(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()
	a, b := e.tenants.A, e.tenants.B
	var expired []uuid.UUID
	for _, tenant := range []uuid.UUID{a.ID, b.ID} {
		id := uuid.New()
		_, err := e.admin.Exec(ctx, `
			INSERT INTO audit.activity_log (activity_id, tenant_id, actor_type, actor_id, action, target_type,
			                                occurred_at, expires_at, recorded_at)
			VALUES ($1, $2, 'SYSTEM', 'monitoring', 'ALERT_RESOLVED', 'alert', now() - interval '91 days',
			        now() - interval '1 day', now() - interval '91 days')`, id, tenant)
		require.NoError(t, err)
		expired = append(expired, id)
	}
	live := []uuid.UUID{a.ActivityIDs[0], b.ActivityIDs[0]}

	// И-15 tenant-isolation.md: очистка журнала действий организаций по сроку.
	err := e.pool.InSystemTx(ctx, pg.RoleActivityCleaner, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM audit.activity_log WHERE activity_id = ANY ($1)`, live)
		require.NoError(t, err)
		assert.Zero(t, tag.RowsAffected(), "И-15: роли очистки доступна действующая запись журнала")
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)

	// И-15 tenant-isolation.md: очистка журнала действий организаций по сроку.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleActivityCleaner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT activity_id FROM audit.activity_log`)
		if err != nil {
			return err
		}
		visible, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		require.NoError(t, err)
		assert.ElementsMatch(t, expired, visible, "И-15: роли очистки видны только истёкшие записи")
		rows, err = tx.Query(ctx, `DELETE FROM audit.activity_log WHERE expires_at <= now() RETURNING activity_id`)
		if err != nil {
			return err
		}
		deleted, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		assert.ElementsMatch(t, expired, deleted, "удалены истёкшие записи обеих организаций")
		return err
	}))
	for _, id := range live {
		var exists bool
		require.NoError(t, e.admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM audit.activity_log WHERE activity_id = $1)`,
			id).Scan(&exists))
		assert.True(t, exists, "действующая запись на месте")
	}

	for _, stmt := range []string{
		`SELECT actor_id FROM audit.activity_log`,
		`SELECT tenant_id FROM audit.activity_log`,
		`UPDATE audit.activity_log SET expires_at = now()`,
		`INSERT INTO audit.activity_log (activity_id, tenant_id, actor_type, actor_id, action, target_type, occurred_at,
		                                 expires_at, recorded_at)
		 VALUES (gen_random_uuid(), gen_random_uuid(), 'SYSTEM', 'x', 'RULE_CREATED', 'rule', now(), now(), now())`,
		`DELETE FROM audit.audit_log`,
		`SELECT 1 FROM tenants.users`,
	} {
		// И-15 tenant-isolation.md: операция за пределами прав очистки.
		err := e.pool.InSystemTx(ctx, pg.RoleActivityCleaner, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "очистка журнала: %s", stmt)
	}
}

// checkNotificationsEraser — И-16 (R2.5.1): с контекстом организации A
// роль удаляет строки A в схеме notifications и ни одной строки B, не
// читает содержимого, не меняет и не вставляет, чужих схем не касается; без
// контекста — ни строки. Удаление — в транзакции с откатом.
func checkNotificationsEraser(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()
	a, b := e.tenants.A, e.tenants.B
	want := make(map[string]int64, len(notificationsEraserTables))
	for _, table := range notificationsEraserTables {
		var n int64
		require.NoError(t, e.admin.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE tenant_id = $1`, a.ID).Scan(&n))
		require.Positive(t, n, "фикстура: строки A в %s", table)
		want[table] = n
	}

	// И-16 tenant-isolation.md: удаление данных организации A.
	err := e.pool.InSystemTenantTx(ctx, pg.RoleNotificationsEraser, a.ID, func(tx pgx.Tx) error {
		for _, table := range notificationsEraserTables {
			tag, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE tenant_id = $1 OR tenant_id = $2`, a.ID, b.ID)
			require.NoError(t, err, table)
			assert.Equal(t, want[table], tag.RowsAffected(), "%s: удалены только строки A", table)
		}
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)

	for _, stmt := range []string{
		`SELECT address_ciphertext FROM notifications.contact_channels`,
		`UPDATE notifications.push_policies SET enabled = false`,
		`INSERT INTO notifications.push_policies (tenant_id, enabled, changed_by_user_id, changed_at)
		 VALUES (gen_random_uuid(), true, gen_random_uuid(), now())`,
		`DELETE FROM rules.alerts`,
		`DELETE FROM tenants.users`,
		`DELETE FROM platform.tenant_keys`,
	} {
		// И-16 tenant-isolation.md: операция за пределами прав удаления.
		err := e.pool.InSystemTenantTx(ctx, pg.RoleNotificationsEraser, a.ID, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "удаление notifications: %s", stmt)
	}

	// И-16 tenant-isolation.md: без контекста организации — ни одной строки.
	err = e.pool.InSystemTx(ctx, pg.RoleNotificationsEraser, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM notifications.contact_channels`)
		require.NoError(t, err)
		assert.Zero(t, tag.RowsAffected(), "без контекста роль строк не видит")
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
}

// policiesOf — политики таблицы в виде «имя:команда:роли».
func policiesOf(t *testing.T, e *env, table string) []string {
	t.Helper()
	rows, err := e.admin.Query(t.Context(), `
		SELECT polname || ':' || polcmd::text || ':' || array_to_string(polroles::regrole[], ',')
		FROM pg_policy WHERE polrelid = $1::regclass ORDER BY 1`, table)
	require.NoError(t, err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return out
}

// checkDLQWriter — И-7 (TC-FR13-05): сообщение неизвестного устройства
// записывается с tenant_id IS NULL; роль записи только вставляет и
// удаляет по сроку хранения функцией, а не читает, не меняет и не
// удаляет строки; рабочая роль таблицу не читает и не пишет. Таблица —
// единственная с tenant_id без RLS (rlsExempt).
func checkDLQWriter(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()
	insert := `
		INSERT INTO platform.failed_messages (id, tenant_id, original_topic, original_partition,
		    original_offset, original_payload, original_headers, failure_class, failure_message,
		    replayable, consumer_group, failed_at)
		VALUES (gen_random_uuid(), NULL, 'telemetry.raw.v1', 0, 1, '\x01', '{}', 'DEVICE_UNKNOWN',
		        'неизвестное устройство', false, 'telemetry.ingestion', now())`

	// И-7 tenant-isolation.md: запись сообщения без организации.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleDLQWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, insert)
		return err
	}))
	var nullTenant int
	require.NoError(t, e.admin.QueryRow(ctx,
		`SELECT count(*) FROM platform.failed_messages WHERE tenant_id IS NULL`).Scan(&nullTenant))
	assert.Equal(t, 1, nullTenant, "сообщение неизвестного устройства записано с tenant_id IS NULL")

	// И-7 tenant-isolation.md: удаление только по сроку хранения.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleDLQWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT platform.purge_failed_messages()`)
		return err
	}))

	for _, stmt := range []string{
		`SELECT count(*) FROM platform.failed_messages`,
		`UPDATE platform.failed_messages SET replayable = true`,
		`DELETE FROM platform.failed_messages`,
	} {
		// И-7 tenant-isolation.md: операция за пределами прав роли записи.
		err := e.pool.InSystemTx(ctx, pg.RoleDLQWriter, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "роль записи: %s", stmt)
	}

	// Рабочая роль: ни чтения, ни записи, ни очистки.
	for _, stmt := range []string{
		`SELECT count(*) FROM platform.failed_messages`,
		insert,
		`SELECT platform.purge_failed_messages()`,
	} {
		err := e.pool.InTenantTx(ctx, e.tenants.A.ID, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "рабочая роль: %s", stmt)
	}
}

// checkValidator — И-4 (TC-FR13-04): роль разрешения устройства читает
// организацию любого устройства (это и есть её назначение) и только семь
// колонок строки реестра; метаданные (room, serial_number), запись и
// исходящая таблица схемы ей недоступны. Политика — только на чтение.
func checkValidator(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()

	// И-4 tenant-isolation.md: разрешение устройств обеих организаций.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleValidator, func(tx pgx.Tx) error {
		for _, tenant := range []testkit.Tenant{e.tenants.A, e.tenants.B} {
			var got uuid.UUID
			require.NoError(t, tx.QueryRow(ctx, `
				SELECT tenant_id FROM devices.devices WHERE device_id = $1`, tenant.DeviceIDs[0]).Scan(&got))
			assert.Equal(t, tenant.ID, got, "организация устройства %s", tenant.Name)
		}
		return nil
	}))

	for _, stmt := range []string{
		`SELECT room FROM devices.devices`,
		`SELECT serial_number FROM devices.devices`,
		`SELECT * FROM devices.devices`,
		`UPDATE devices.devices SET binding_generation = binding_generation + 1`,
		`INSERT INTO devices.devices (device_id, serial_number, status) VALUES (gen_random_uuid(), 'x', 'PROVISIONED')`,
		`DELETE FROM devices.devices`,
		`SELECT count(*) FROM devices.outbox`,
		`DELETE FROM devices.device_crl`,
		// Выпуски не изменяются и не удаляются (запрет понижения сверяет с
		// каждым опубликованным), группа выката только пополняется.
		`UPDATE devices.firmware_releases SET secure_version = 0`,
		`DELETE FROM devices.firmware_releases`,
		`UPDATE devices.firmware_rollouts SET release_id = gen_random_uuid()`,
		`DELETE FROM devices.firmware_rollout_devices`,
		`DELETE FROM devices.device_firmware`,
	} {
		// И-4 tenant-isolation.md: операция за пределами прав роли разрешения.
		err := e.pool.InSystemTx(ctx, pg.RoleValidator, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "И-4: роли разрешения доступно: %s", stmt)
	}

	// Колоночные права — ровно перечень строки реестра.
	rows, err := e.admin.Query(ctx, `
		SELECT column_name FROM information_schema.column_privileges
		WHERE grantee = 'alveola_validator' AND table_schema = 'devices' AND table_name = 'devices'
		  AND privilege_type = 'SELECT'`)
	require.NoError(t, err)
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		"device_id", "tenant_id", "site_id", "status", "binding_generation", "tenant_status", "retention_days",
	}, columns, "И-4: колоночные права роли разрешения")

	// Политика роли — только на чтение (polcmd 'r').
	var cmd string
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT polcmd::text FROM pg_policy
		WHERE polrelid = 'devices.devices'::regclass AND 'alveola_validator'::regrole = ANY (polroles)`).Scan(&cmd))
	assert.Equal(t, "r", cmd, "И-4: политика роли разрешения — FOR SELECT")
}

// checkTenantScanner — И-6 (R0.4.4): задание по всем организациям читает
// реестр организаций поперёк организаций — и только четыре колонки строки
// реестра; ни участников, ни названий, ни изменения строк. TC-FR37-03:
// роль не может прочитать tenants.users.
func checkTenantScanner(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()

	// И-6 tenant-isolation.md: перебор организаций обеих организаций фикстуры.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleTenantScanner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT tenant_id FROM tenants.tenants WHERE status = 'TRIAL' AND trial_ends_at IS NOT NULL`)
		require.NoError(t, err)
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		require.NoError(t, err)
		assert.Subset(t, ids, []uuid.UUID{e.tenants.A.ID, e.tenants.B.ID}, "организации обеих сторон видны роли перебора")
		// Перечень организаций консоли поддержки (ListTenants, R1.4.1):
		// название и дата создания — метаданные FR-32.
		var names []string
		rows, err = tx.Query(ctx, `SELECT name FROM tenants.tenants WHERE tenant_id = ANY ($1) ORDER BY created_at`,
			[]uuid.UUID{e.tenants.A.ID, e.tenants.B.ID})
		require.NoError(t, err)
		names, err = pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		assert.Len(t, names, 2, "название организации — метаданные перечня консоли")
		return nil
	}))

	// И-6 tenant-isolation.md: перебор заявок на данные обеих организаций —
	// колонки состояния и сроков (R1.5.2).
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleTenantScanner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT request_id FROM tenants.data_requests WHERE due_at > now() AND status <> 'PENDING'`)
		require.NoError(t, err)
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		require.NoError(t, err)
		assert.Subset(t, ids, []uuid.UUID{e.tenants.A.DataRequestIDs[0], e.tenants.B.DataRequestIDs[0]},
			"заявки обеих организаций видны роли перебора")
		return nil
	}))

	for _, stmt := range []string{
		`SELECT requested_by_user_id FROM tenants.data_requests`,
		`SELECT export_uri FROM tenants.data_requests`,
		`UPDATE tenants.data_requests SET status = 'FAILED'`,
		`SELECT custom_limit_override FROM tenants.tenants`,
		`SELECT deletion_scheduled_at FROM tenants.tenants`,
		`SELECT * FROM tenants.tenants`,
		`UPDATE tenants.tenants SET status = 'PENDING_PAYMENT'`,
		`INSERT INTO tenants.tenants (tenant_id, name, plan, status) VALUES (gen_random_uuid(), 'x', 'BASIC', 'ACTIVE')`,
		`SELECT count(*) FROM tenants.users`,
		`SELECT count(*) FROM tenants.outbox`,
	} {
		// И-6 tenant-isolation.md: операция за пределами прав роли перебора.
		err := e.pool.InSystemTx(ctx, pg.RoleTenantScanner, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "И-6: роли перебора доступно: %s", stmt)
	}

	rows, err := e.admin.Query(ctx, `
		SELECT column_name FROM information_schema.column_privileges
		WHERE grantee = 'alveola_tenant_scanner' AND table_schema = 'tenants' AND table_name = 'tenants'
		  AND privilege_type = 'SELECT'`)
	require.NoError(t, err)
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"tenant_id", "status", "plan", "trial_ends_at", "name", "created_at"}, columns,
		"И-6: колоночные права роли перебора")

	for _, table := range []string{"tenants.tenants", "tenants.data_requests"} {
		var cmd string
		require.NoError(t, e.admin.QueryRow(ctx, `
			SELECT polcmd::text FROM pg_policy
			WHERE polrelid = $1::regclass AND 'alveola_tenant_scanner'::regrole = ANY(polroles)`, table).Scan(&cmd))
		assert.Equal(t, "r", cmd, "И-6: политика роли перебора на %s — только чтение", table)
	}
}

// checkInvitationReader — И-5 (R0.4.7): приём приглашения по токену без
// контекста организации. Роль находит действующее приглашение любой
// организации по хешу токена (в этом её назначение) и видит только
// колонки поиска; TC-FR7-02: просроченное приглашение не видно даже по
// верному токену — как и отозванное и принятое, поэтому роль не средство
// перечисления.
func checkInvitationReader(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()
	hash := func(token string) string {
		sum := sha256.Sum256([]byte(token))
		return hex.EncodeToString(sum[:])
	}
	find := func(token string) (uuid.UUID, error) {
		var tenant uuid.UUID
		// И-5 tenant-isolation.md: поиск приглашения по хешу токена.
		err := e.pool.InSystemTx(ctx, pg.RoleInvitationReader, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT tenant_id FROM tenants.invitations WHERE token_hash = $1`,
				hash(token)).Scan(&tenant)
		})
		return tenant, err
	}

	for _, tenant := range []testkit.Tenant{e.tenants.A, e.tenants.B} {
		got, err := find(tenant.InvitationTokens[0])
		require.NoError(t, err, "И-5: действующее приглашение %s находится по токену", tenant.Name)
		assert.Equal(t, tenant.ID, got)
	}

	// TC-FR7-02: просроченное, отозванное и принятое приглашения с верным
	// токеном роли не видны.
	owner := e.tenants.A.UserIDs[0]
	for status, row := range map[string]struct{ expires, accepted string }{
		"PENDING":  {"now() - interval '1 second'", "NULL"},
		"REVOKED":  {"now() + interval '7 days'", "NULL"},
		"ACCEPTED": {"now() + interval '7 days'", "now()"},
	} {
		token := "tc-fr7-02-" + strings.ToLower(status) + "-0123456789abcdef0123456789"
		_, err := e.admin.Exec(ctx, `
			INSERT INTO tenants.invitations (invitation_id, tenant_id, email_ciphertext, email_hmac, role, token_hash,
			                                 invited_by_user_id, status, expires_at, accepted_at)
			VALUES (gen_random_uuid(), $1, $2, $3, 'VIEWER', $4, $5, $6, `+row.expires+`, `+row.accepted+`)`,
			e.tenants.A.ID, []byte("sealed-"+status), []byte("mac-"+status), hash(token), owner, status)
		require.NoError(t, err)
		_, err = find(token)
		assert.ErrorIs(t, err, pgx.ErrNoRows, "TC-FR7-02: приглашение %s (срок %s) видно роли по верному токену", status, row.expires)
	}

	for _, stmt := range []string{
		`SELECT email_ciphertext FROM tenants.invitations`,
		`SELECT role FROM tenants.invitations`,
		`SELECT * FROM tenants.invitations`,
		`UPDATE tenants.invitations SET status = 'ACCEPTED'`,
		`INSERT INTO tenants.invitations (invitation_id, tenant_id, email_ciphertext, email_hmac, role, token_hash,
		                                 invited_by_user_id, status, expires_at)
		 VALUES (gen_random_uuid(), gen_random_uuid(), '\x01', '\x02', 'OWNER', repeat('0', 64), gen_random_uuid(), 'PENDING', now())`,
		`SELECT count(*) FROM tenants.users`,
		`SELECT count(*) FROM tenants.tenants`,
	} {
		// И-5 tenant-isolation.md: операция за пределами прав роли приёма.
		err := e.pool.InSystemTx(ctx, pg.RoleInvitationReader, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "И-5: роли приёма приглашения доступно: %s", stmt)
	}

	rows, err := e.admin.Query(ctx, `
		SELECT column_name FROM information_schema.column_privileges
		WHERE grantee = 'alveola_invitation_reader' AND table_schema = 'tenants' AND table_name = 'invitations'
		  AND privilege_type = 'SELECT'`)
	require.NoError(t, err)
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"invitation_id", "tenant_id", "token_hash", "status", "expires_at"}, columns,
		"И-5: колоночные права роли приёма")
	var cmd string
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT polcmd::text FROM pg_policy
		WHERE polrelid = 'tenants.invitations'::regclass AND 'alveola_invitation_reader'::regrole = ANY(polroles)`).Scan(&cmd))
	assert.Equal(t, "r", cmd, "И-5: политика роли приёма — только чтение")
}

// checkBinder — И-1 (R0.5.1, R0.5.2; TC-FR14-03): роль привязки видит
// только непривязанные устройства и устройства организации контекста — и
// только колонки поиска, подсчёта и привязки; присваивает непривязанному
// устройству только организацию контекста (WITH CHECK); заносит
// устройство партии только непривязанным; коды привязки читает и гасит.
// Всё прочее отклоняется.
func checkBinder(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()
	unbound := uuid.New()

	// И-1 tenant-isolation.md: загрузка партии — непривязанное устройство и код.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleBinder, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO devices.devices (device_id, serial_number, status, provisioned_at)
			VALUES ($1, 'binder-unbound-1', 'PROVISIONED', now())`, unbound); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO devices.device_claims (device_id, claim_code_hmac, rotated_at)
			VALUES ($1, decode(repeat('ab', 32), 'hex'), now())`, unbound)
		return err
	}))

	visible := func(tenant uuid.UUID) map[uuid.UUID]bool {
		out := map[uuid.UUID]bool{}
		run := func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT device_id FROM devices.devices`)
			if err != nil {
				return err
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			for _, id := range ids {
				out[id] = true
			}
			return err
		}
		if tenant == uuid.Nil {
			// И-1 tenant-isolation.md: выборка без контекста организации.
			require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleBinder, run))
		} else {
			// И-1 tenant-isolation.md: выборка с контекстом организации.
			require.NoError(t, e.pool.InSystemTenantTx(ctx, pg.RoleBinder, tenant, run))
		}
		return out
	}
	// TC-FR14-03: под alveola_binder видны непривязанные строки (и
	// строки организации контекста — по ним считается предел устройств),
	// но не устройства чужой организации.
	withA := visible(e.tenants.A.ID)
	assert.True(t, withA[unbound], "TC-FR14-03: непривязанное устройство видно роли привязки")
	assert.True(t, withA[e.tenants.A.DeviceIDs[0]], "устройство организации контекста видно")
	assert.False(t, withA[e.tenants.B.DeviceIDs[0]], "TC-FR14-03: роль привязки видит устройство чужой организации")
	withoutContext := visible(uuid.Nil)
	assert.True(t, withoutContext[unbound])
	assert.False(t, withoutContext[e.tenants.A.DeviceIDs[0]], "TC-FR14-03: без контекста видны только непривязанные")
	assert.False(t, withoutContext[e.tenants.B.DeviceIDs[0]], "TC-FR14-03: без контекста видны только непривязанные")

	bind := func(to uuid.UUID, device uuid.UUID) (int64, error) {
		var n int64
		// И-1 tenant-isolation.md: привязка непривязанного устройства.
		err := e.pool.InSystemTenantTx(ctx, pg.RoleBinder, e.tenants.A.ID, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `
				UPDATE devices.devices SET tenant_id = $1, status = 'BOUND', tenant_status = 'TRIAL',
				       retention_days = 14, bound_at = now(), binding_generation = binding_generation + 1
				WHERE device_id = $2`, to, device)
			n = tag.RowsAffected()
			return err
		})
		return n, err
	}
	_, err := bind(e.tenants.B.ID, unbound)
	assert.Equal(t, "42501", pgCode(err), "TC-FR14-03: присвоение организации, отличной от контекста, отвергается")
	n, err := bind(e.tenants.A.ID, e.tenants.B.DeviceIDs[0])
	require.NoError(t, err)
	assert.Zero(t, n, "привязанное к другой организации устройство не изменяется")
	n, err = bind(e.tenants.A.ID, unbound)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "непривязанное устройство привязывается к организации контекста")

	for _, stmt := range []string{
		`INSERT INTO devices.devices (device_id, serial_number, status, tenant_id) VALUES (gen_random_uuid(), 'binder-x1', 'BOUND', gen_random_uuid())`,
		`INSERT INTO devices.devices (device_id, serial_number, status) VALUES (gen_random_uuid(), 'binder-x2', 'BOUND')`,
		`INSERT INTO devices.devices (device_id, serial_number, status, room) VALUES (gen_random_uuid(), 'binder-x3', 'PROVISIONED', 'x')`,
		`SELECT room FROM devices.devices`,
		`SELECT site_id FROM devices.devices`,
		`SELECT * FROM devices.devices`,
		`UPDATE devices.devices SET serial_number = 'x'`,
		`UPDATE devices.devices SET site_id = gen_random_uuid()`,
		`DELETE FROM devices.devices`,
		`UPDATE devices.device_claims SET device_id = gen_random_uuid()`,
		`DELETE FROM devices.device_claims`,
		`SELECT count(*) FROM devices.outbox`,
		`DELETE FROM devices.device_crl`,
		// Выпуски не изменяются и не удаляются (запрет понижения сверяет с
		// каждым опубликованным), группа выката только пополняется.
		`UPDATE devices.firmware_releases SET secure_version = 0`,
		`DELETE FROM devices.firmware_releases`,
		`UPDATE devices.firmware_rollouts SET release_id = gen_random_uuid()`,
		`DELETE FROM devices.firmware_rollout_devices`,
		`DELETE FROM devices.device_firmware`,
	} {
		// И-1 tenant-isolation.md: операция за пределами прав роли привязки.
		err := e.pool.InSystemTx(ctx, pg.RoleBinder, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "И-1: роли привязки доступно: %s", stmt)
	}

	// Код привязки: сверка и погашение.
	// И-1 tenant-isolation.md: чтение и погашение кода привязки.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleBinder, func(tx pgx.Tx) error {
		var hmac []byte
		if err := tx.QueryRow(ctx, `SELECT claim_code_hmac FROM devices.device_claims WHERE device_id = $1`, unbound).Scan(&hmac); err != nil {
			return err
		}
		assert.Len(t, hmac, 32)
		_, err := tx.Exec(ctx, `UPDATE devices.device_claims SET claim_code_hmac = NULL, failed_attempts = 0 WHERE device_id = $1`, unbound)
		return err
	}))

	for priv, want := range map[string][]string{
		"INSERT": {"device_id", "serial_number", "status", "provisioned_at"},
		"SELECT": {"device_id", "tenant_id", "serial_number", "status", "binding_generation"},
		"UPDATE": {"tenant_id", "status", "tenant_status", "retention_days", "room", "bound_at", "binding_generation"},
	} {
		rows, err := e.admin.Query(ctx, `
			SELECT column_name FROM information_schema.column_privileges
			WHERE grantee = 'alveola_binder' AND table_schema = 'devices' AND table_name = 'devices'
			  AND privilege_type = $1`, priv)
		require.NoError(t, err)
		columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		assert.ElementsMatch(t, want, columns, "И-1: колоночные права роли привязки, %s", priv)
	}
}

// checkPlatformAdmin — И-2 (R0.5.4; TC-FR34-02): отвязка — только
// функцией devices.unbind (перепривязка — devices.rebind, R1.4.5;
// блокировка — devices.block, R1.6.2) и только под ролью
// alveola_platform_admin.
// Вызов под рабочей ролью приложения отклоняется; с неверной ожидаемой
// организацией — пустой результат без изменения строки; с контекстом
// организации, отличным от ожидаемой, — отказ. Прав на таблицы у роли
// нет: читать и менять устройства она может только через функцию.
func checkPlatformAdmin(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()
	// Своё устройство строки: устройства фикстуры проверяют другие строки
	// реестра, и отвязывать их нельзя.
	device := uuid.New()
	_, err := e.admin.Exec(ctx, `
		INSERT INTO devices.devices (device_id, tenant_id, serial_number, status, tenant_status, retention_days,
		                             binding_generation, bound_at)
		VALUES ($1, $2, 'platform-admin-device-1', 'BOUND', 'TRIAL', 14, 1, now())`, device, e.tenants.A.ID)
	require.NoError(t, err)
	hmac := make([]byte, 32)
	unbind := func(tx pgx.Tx, expected uuid.UUID) (int, error) {
		rows, err := tx.Query(ctx, `SELECT device_id FROM devices.unbind($1, $2, $3, now())`, device, expected, hmac)
		if err != nil {
			return 0, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return len(ids), err
	}
	status := func() string {
		var s string
		require.NoError(t, e.admin.QueryRow(ctx, `SELECT status FROM devices.devices WHERE device_id = $1`, device).Scan(&s))
		return s
	}

	// TC-FR34-02: под рабочей ролью приложения функция недоступна.
	err = e.pool.InTenantTx(ctx, e.tenants.A.ID, func(tx pgx.Tx) error {
		_, err := unbind(tx, e.tenants.A.ID)
		return err
	})
	assert.Equal(t, "42501", pgCode(err), "И-2: рабочая роль выполняет devices.unbind")

	// TC-FR34-02: неверная ожидаемая организация — отказ без изменения строки.
	// И-2 tenant-isolation.md: вызов функции отвязки ролью поддержки.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RolePlatformAdmin, func(tx pgx.Tx) error {
		n, err := unbind(tx, e.tenants.B.ID)
		assert.Zero(t, n, "TC-FR34-02: чужая ожидаемая организация")
		return err
	}))
	assert.Equal(t, "BOUND", status(), "строка не изменилась")

	// Контекст организации транзакции, отличный от ожидаемой, — отказ.
	// И-2 tenant-isolation.md: отвязка от имени администратора организации.
	err = e.pool.InSystemTenantTx(ctx, pg.RolePlatformAdmin, e.tenants.B.ID, func(tx pgx.Tx) error {
		_, err := unbind(tx, e.tenants.A.ID)
		return err
	})
	assert.Equal(t, "42501", pgCode(err), "И-2: контекст организации не совпадает с ожидаемой")
	assert.Equal(t, "BOUND", status())

	for _, stmt := range []string{
		`SELECT device_id FROM devices.devices`,
		`UPDATE devices.devices SET tenant_id = NULL`,
		`SELECT claim_code_hmac FROM devices.device_claims`,
		`SELECT count(*) FROM devices.outbox`,
		`DELETE FROM devices.device_crl`,
		// Выпуски не изменяются и не удаляются (запрет понижения сверяет с
		// каждым опубликованным), группа выката только пополняется.
		`UPDATE devices.firmware_releases SET secure_version = 0`,
		`DELETE FROM devices.firmware_releases`,
		`UPDATE devices.firmware_rollouts SET release_id = gen_random_uuid()`,
		`DELETE FROM devices.firmware_rollout_devices`,
		`DELETE FROM devices.device_firmware`,
	} {
		// И-2 tenant-isolation.md: операция за пределами прав роли поддержки.
		err := e.pool.InSystemTx(ctx, pg.RolePlatformAdmin, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "И-2: роли поддержки доступно: %s", stmt)
	}

	// Диагностический поиск по серийному номеру (R1.4.4): функция
	// devices.find_by_serial — поперёк организаций, без помещения и кода
	// привязки; рабочей роли недоступна.
	// И-2 tenant-isolation.md: поиск устройства консолью поддержки.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RolePlatformAdmin, func(tx pgx.Tx) error {
		var (
			id     uuid.UUID
			tenant *uuid.UUID
		)
		require.NoError(t, tx.QueryRow(ctx, `SELECT device_id, tenant_id FROM devices.find_by_serial(' platform-admin-device-1 ')`).
			Scan(&id, &tenant))
		assert.Equal(t, device, id)
		require.NotNil(t, tenant)
		assert.Equal(t, e.tenants.A.ID, *tenant)
		var columns []string
		rows, err := tx.Query(ctx, `SELECT * FROM devices.find_by_serial('platform-admin-device-1')`)
		require.NoError(t, err)
		for _, f := range rows.FieldDescriptions() {
			columns = append(columns, f.Name)
		}
		rows.Close()
		assert.NotContains(t, columns, "room")
		assert.NotContains(t, columns, "claim_code_hmac")
		return nil
	}))
	err = e.pool.InTenantTx(ctx, e.tenants.A.ID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT * FROM devices.find_by_serial('platform-admin-device-1')`)
		return err
	})
	assert.Equal(t, "42501", pgCode(err), "И-2: рабочая роль выполняет devices.find_by_serial")

	// Принудительная перепривязка (R1.4.5; TC-FR34-02): функция
	// devices.rebind — рабочей роли недоступна; неверная ожидаемая
	// организация — пустой результат без изменения строки; контекст
	// транзакции, отличный от целевой организации, — отказ; верный вызов —
	// устройство в целевой организации без площадки и помещения.
	moved := uuid.New()
	_, err = e.admin.Exec(ctx, `
		INSERT INTO devices.devices (device_id, tenant_id, site_id, room, serial_number, status, tenant_status,
		                             retention_days, binding_generation, bound_at)
		VALUES ($1, $2, gen_random_uuid(), 'Палата 4', 'platform-admin-device-2', 'BOUND', 'TRIAL', 14, 1, now())`,
		moved, e.tenants.A.ID)
	require.NoError(t, err)
	rebind := func(tx pgx.Tx, from, to uuid.UUID) (int, error) {
		rows, err := tx.Query(ctx, `SELECT device_id FROM devices.rebind($1, $2, $3, 'TRIAL', 14, $4, now())`, moved, from, to, hmac)
		if err != nil {
			return 0, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return len(ids), err
	}
	err = e.pool.InTenantTx(ctx, e.tenants.B.ID, func(tx pgx.Tx) error {
		_, err := rebind(tx, e.tenants.A.ID, e.tenants.B.ID)
		return err
	})
	assert.Equal(t, "42501", pgCode(err), "И-2: рабочая роль выполняет devices.rebind")
	// И-2 tenant-isolation.md: перепривязка с неверной ожидаемой организацией.
	require.NoError(t, e.pool.InSystemTenantTx(ctx, pg.RolePlatformAdmin, e.tenants.A.ID, func(tx pgx.Tx) error {
		n, err := rebind(tx, e.tenants.B.ID, e.tenants.A.ID)
		assert.Zero(t, n, "TC-FR34-02: устройство не в ожидаемой организации")
		return err
	}))
	// И-2 tenant-isolation.md: контекст транзакции не целевая организация.
	err = e.pool.InSystemTenantTx(ctx, pg.RolePlatformAdmin, e.tenants.A.ID, func(tx pgx.Tx) error {
		_, err := rebind(tx, e.tenants.A.ID, e.tenants.B.ID)
		return err
	})
	assert.Equal(t, "42501", pgCode(err), "И-2: контекст организации не совпадает с целевой")
	// И-2 tenant-isolation.md: перепривязка в контексте целевой организации.
	require.NoError(t, e.pool.InSystemTenantTx(ctx, pg.RolePlatformAdmin, e.tenants.B.ID, func(tx pgx.Tx) error {
		n, err := rebind(tx, e.tenants.A.ID, e.tenants.B.ID)
		assert.Equal(t, 1, n)
		return err
	}))
	var (
		movedTenant uuid.UUID
		movedSite   *uuid.UUID
		movedRoom   *string
	)
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT tenant_id, site_id, room FROM devices.devices WHERE device_id = $1`, moved).
		Scan(&movedTenant, &movedSite, &movedRoom))
	assert.Equal(t, e.tenants.B.ID, movedTenant)
	assert.Nil(t, movedSite, "площадка прежнего владельца очищена")
	assert.Nil(t, movedRoom)

	// Разрешённая операция: отвязка своей организацией.
	// И-2 tenant-isolation.md: отвязка с организацией из контекста.
	require.NoError(t, e.pool.InSystemTenantTx(ctx, pg.RolePlatformAdmin, e.tenants.A.ID, func(tx pgx.Tx) error {
		n, err := unbind(tx, e.tenants.A.ID)
		assert.Equal(t, 1, n)
		return err
	}))
	assert.Equal(t, "UNBOUND", status())
	var tenant *uuid.UUID
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT tenant_id FROM devices.devices WHERE device_id = $1`, device).Scan(&tenant))
	assert.Nil(t, tenant)

	// Блокировка скомпрометированного устройства (R1.6.2, T-18c): функция
	// devices.block — рабочей роли недоступна; неверная ожидаемая
	// организация — пустой результат без изменения строки; контекст
	// организации, отличный от ожидаемой, — отказ; верный вызов —
	// устройство без организации в статусе BLOCKED.
	compromised := uuid.New()
	_, err = e.admin.Exec(ctx, `
		INSERT INTO devices.devices (device_id, tenant_id, serial_number, status, tenant_status, retention_days,
		                             binding_generation, bound_at)
		VALUES ($1, $2, 'platform-admin-device-3', 'BOUND', 'TRIAL', 14, 1, now())`, compromised, e.tenants.A.ID)
	require.NoError(t, err)
	block := func(tx pgx.Tx, expected uuid.UUID) (int, error) {
		rows, err := tx.Query(ctx, `SELECT device_id FROM devices.block($1, $2, now())`, compromised, expected)
		if err != nil {
			return 0, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return len(ids), err
	}
	compromisedStatus := func() string {
		var s string
		require.NoError(t, e.admin.QueryRow(ctx, `SELECT status FROM devices.devices WHERE device_id = $1`, compromised).Scan(&s))
		return s
	}
	err = e.pool.InTenantTx(ctx, e.tenants.A.ID, func(tx pgx.Tx) error {
		_, err := block(tx, e.tenants.A.ID)
		return err
	})
	assert.Equal(t, "42501", pgCode(err), "И-2: рабочая роль выполняет devices.block")
	// И-2 tenant-isolation.md: блокировка с неверной ожидаемой организацией.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RolePlatformAdmin, func(tx pgx.Tx) error {
		n, err := block(tx, e.tenants.B.ID)
		assert.Zero(t, n, "устройство не в ожидаемой организации")
		return err
	}))
	assert.Equal(t, "BOUND", compromisedStatus(), "строка не изменилась")
	// И-2 tenant-isolation.md: контекст организации не совпадает с ожидаемой.
	err = e.pool.InSystemTenantTx(ctx, pg.RolePlatformAdmin, e.tenants.B.ID, func(tx pgx.Tx) error {
		_, err := block(tx, e.tenants.A.ID)
		return err
	})
	assert.Equal(t, "42501", pgCode(err), "И-2: контекст организации не совпадает с ожидаемой")
	// И-2 tenant-isolation.md: блокировка с организацией события отзыва.
	require.NoError(t, e.pool.InSystemTenantTx(ctx, pg.RolePlatformAdmin, e.tenants.A.ID, func(tx pgx.Tx) error {
		n, err := block(tx, e.tenants.A.ID)
		assert.Equal(t, 1, n)
		return err
	}))
	assert.Equal(t, "BLOCKED", compromisedStatus())
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT tenant_id FROM devices.devices WHERE device_id = $1`, compromised).Scan(&tenant))
	assert.Nil(t, tenant, "заблокированное устройство без организации")
}

// checkDLQReader — И-11 (R1.4.4): роль чтения отказов обработки видит
// ключ, топик, класс и момент сообщений очереди неразобранных — и ни
// полезную нагрузку, ни текст ошибки, ни заголовки, ни организацию; не
// пишет и не удаляет; рабочей роли таблица по-прежнему недоступна.
// Строка вставляется с организацией: счёт строк без организации — у
// проверки И-7.
func checkDLQReader(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()
	key := "dlq-reader-" + uuid.NewString()
	_, err := e.admin.Exec(ctx, `
		INSERT INTO platform.failed_messages (id, tenant_id, original_topic, original_partition, original_offset,
		    original_key, original_payload, original_headers, failure_class, failure_message, replayable,
		    consumer_group, failed_at)
		VALUES (gen_random_uuid(), $1, 'telemetry.raw.v1', 0, 1, $2::text::bytea, '\x01', '{}', 'SCHEMA_INVALID',
		        'поле co2_ppm', false, 'telemetry.ingestion', now())`, e.tenants.A.ID, key)
	require.NoError(t, err)

	// И-11 tenant-isolation.md: классы отказов по ключу сообщения.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleDLQReader, func(tx pgx.Tx) error {
		var class, topic string
		require.NoError(t, tx.QueryRow(ctx, `
			SELECT failure_class, original_topic FROM platform.failed_messages
			WHERE original_key = $1::text::bytea AND failed_at > now() - interval '1 hour'`, key).Scan(&class, &topic))
		assert.Equal(t, "SCHEMA_INVALID", class)
		assert.Equal(t, "telemetry.raw.v1", topic)
		return nil
	}))

	for _, stmt := range []string{
		`SELECT original_payload FROM platform.failed_messages`,
		`SELECT failure_message FROM platform.failed_messages`,
		`SELECT original_headers FROM platform.failed_messages`,
		`SELECT tenant_id FROM platform.failed_messages`,
		`SELECT * FROM platform.failed_messages`,
		`DELETE FROM platform.failed_messages`,
		`UPDATE platform.failed_messages SET replayable = true`,
		`INSERT INTO platform.failed_messages (id, original_topic, original_partition, original_offset, original_payload,
		     original_headers, failure_class, failure_message, replayable, consumer_group, failed_at)
		 VALUES (gen_random_uuid(), 'x', 0, 0, '\x00', '{}', 'OTHER', 'x', false, 'x', now())`,
		`SELECT count(*) FROM tenants.users`,
	} {
		// И-11 tenant-isolation.md: операция за пределами прав роли чтения отказов.
		err := e.pool.InSystemTx(ctx, pg.RoleDLQReader, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "И-11: роли чтения отказов доступно: %s", stmt)
	}
	err = e.pool.InTenantTx(ctx, e.tenants.A.ID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT failure_class FROM platform.failed_messages`)
		return err
	})
	assert.Equal(t, "42501", pgCode(err), "рабочая роль читает очередь неразобранных")
}

// checkLivenessSeeder — И-8 (R0.5.5; TC-NFR-PERF3-02): роль засева индекса
// обхода читает привязанные устройства всех организаций — и только их, и
// только четыре колонки; непривязанные устройства, метаданные (room,
// serial_number), запись и чужие таблицы ей недоступны.
func checkLivenessSeeder(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()
	unbound := uuid.New()
	_, err := e.admin.Exec(ctx, `
		INSERT INTO devices.devices (device_id, serial_number, status) VALUES ($1, 'seeder-unbound-1', 'PROVISIONED')`, unbound)
	require.NoError(t, err)

	// И-8 tenant-isolation.md: привязанные устройства всех организаций.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleLivenessSeeder, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT device_id, tenant_id FROM devices.devices`)
		if err != nil {
			return err
		}
		got := map[uuid.UUID]uuid.UUID{}
		for rows.Next() {
			var id, tenant uuid.UUID
			if err := rows.Scan(&id, &tenant); err != nil {
				return err
			}
			got[id] = tenant
		}
		require.NoError(t, rows.Err())
		assert.Equal(t, e.tenants.A.ID, got[e.tenants.A.DeviceIDs[0]], "И-8: устройство tenant-A видно роли засева")
		assert.Equal(t, e.tenants.B.ID, got[e.tenants.B.DeviceIDs[0]], "И-8: устройство tenant-B видно роли засева")
		_, seen := got[unbound]
		assert.False(t, seen, "TC-NFR-PERF3-02: роли засева видно непривязанное устройство")
		return nil
	}))

	for _, stmt := range []string{
		`SELECT room FROM devices.devices`,
		`SELECT serial_number FROM devices.devices`,
		`SELECT * FROM devices.devices`,
		`UPDATE devices.devices SET status = 'BLOCKED'`,
		`INSERT INTO devices.devices (device_id, serial_number, status) VALUES (gen_random_uuid(), 'x', 'PROVISIONED')`,
		`SELECT count(*) FROM devices.device_claims`,
		`SELECT count(*) FROM runtime.outbox`,
		// Команды Device Runtime — И-22 (R2.5.5).
		`SELECT device_id FROM runtime.device_commands`,
	} {
		// И-8 tenant-isolation.md: операция за пределами прав роли засева.
		err := e.pool.InSystemTx(ctx, pg.RoleLivenessSeeder, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "И-8: роли засева доступно: %s", stmt)
	}

	rows, err := e.admin.Query(ctx, `
		SELECT column_name FROM information_schema.column_privileges
		WHERE grantee = 'alveola_liveness_seeder' AND table_schema = 'devices' AND table_name = 'devices'
		  AND privilege_type = 'SELECT'`)
	require.NoError(t, err)
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"device_id", "tenant_id", "site_id", "status"}, columns, "И-8: колоночные права роли засева")
}

// checkRuntimeSeeder — И-22 (R1.2.3, R2.5.5): роль засева отметок
// недоставленных команд Device Runtime читает три колонки команд всех
// организаций — устройства с принятой командой видны, закрытая команда —
// нет; остальные колонки, запись и реестр устройств ей недоступны.
func checkRuntimeSeeder(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()
	_, err := e.admin.Exec(ctx, `UPDATE runtime.device_commands SET state = 'APPLIED' WHERE command_id = $1`,
		e.tenants.B.CommandIDs[0])
	require.NoError(t, err)
	// И-22 tenant-isolation.md: устройства с недоставленными командами.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleRuntimeSeeder, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT device_id FROM runtime.device_commands WHERE expires_at > now()`)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		require.NoError(t, err)
		assert.Contains(t, ids, e.tenants.A.DeviceIDs[0], "И-22: принятая команда tenant-A видна роли засева")
		assert.NotContains(t, ids, e.tenants.B.DeviceIDs[0], "И-22: закрытая команда роли засева не видна")
		return nil
	}))
	for _, stmt := range []string{
		`SELECT tenant_id FROM runtime.device_commands`,
		`SELECT telemetry_interval_sec FROM runtime.device_commands`,
		`UPDATE runtime.device_commands SET state = 'EXPIRED'`,
		`SELECT device_id FROM devices.devices`,
		`SELECT count(*) FROM runtime.outbox`,
	} {
		// И-22 tenant-isolation.md: операция за пределами прав роли засева.
		err := e.pool.InSystemTx(ctx, pg.RoleRuntimeSeeder, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "И-22: роли засева доступно: %s", stmt)
	}
	rows, err := e.admin.Query(ctx, `
		SELECT column_name FROM information_schema.column_privileges
		WHERE grantee = 'alveola_runtime_seeder' AND table_schema = 'runtime' AND table_name = 'device_commands'
		  AND privilege_type = 'SELECT'`)
	require.NoError(t, err)
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"device_id", "state", "expires_at"}, columns, "И-22: колоночные права на команды")
}

// checkProvisioner — И-10 (R1.1.3, R1.1.5, R1.2.1): роль выпуска сертификатов
// читает четыре колонки реестра устройств любой организации (выпуск идёт
// без контекста: устройство может быть ещё не привязано) и пишет только
// реестр сертификатов — вставка выпущенного и отметка отзыва, — список
// отзыва devices.device_crl и таблицы обновления прошивки (выпуски только
// добавляются, выкаты меняют состояние и долю, группа только
// пополняется, состояние устройства — вставка и изменение). Метаданные
// устройства, его изменение, коды привязки, исходящая таблица и прочие
// колонки сертификата ей недоступны; рабочей роли реестр сертификатов
// недоступен вовсе.
func checkProvisioner(t *testing.T, e *env) {
	t.Helper()
	ctx := t.Context()
	device := e.tenants.A.DeviceIDs[0]
	certID := uuid.New()

	// И-10 tenant-isolation.md: устройства обеих организаций и запись реестра.
	require.NoError(t, e.pool.InSystemTx(ctx, pg.RoleProvisioner, func(tx pgx.Tx) error {
		for _, tenant := range []testkit.Tenant{e.tenants.A, e.tenants.B} {
			var got uuid.UUID
			require.NoError(t, tx.QueryRow(ctx, `
				SELECT tenant_id FROM devices.devices WHERE device_id = $1`, tenant.DeviceIDs[0]).Scan(&got))
			assert.Equal(t, tenant.ID, got, "организация устройства %s", tenant.Name)
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO devices.device_certificates (certificate_id, device_id, serial_hex, fingerprint_sha256,
			    public_key_sha256, certificate_pem, status, issued_at, expires_at)
			VALUES ($1, $2, 'abc1', repeat('a', 64), repeat('b', 64), 'PEM', 'ISSUED', now(), now() + interval '1 day')`,
			certID, device)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `
			UPDATE devices.device_certificates SET status = 'REVOKED', revocation_reason = 'SUPERSEDED', revoked_at = now()
			WHERE certificate_id = $1`, certID)
		require.NoError(t, err)
		// Ротация (R1.1.6): отметка ожидания замещения.
		_, err = tx.Exec(ctx, `
			UPDATE devices.device_certificates SET superseded_by = $1, supersede_deadline = now()
			WHERE certificate_id = $1`, certID)
		require.NoError(t, err)
		// Точка публикации списка отзыва (R1.1.5): запись и чтение списка.
		_, err = tx.Exec(ctx, `
			INSERT INTO devices.device_crl (id, crl_der, crl_number, this_update, next_update, fetched_at)
			VALUES (1, '\x30', 1, now(), now() + interval '1 day', now())
			ON CONFLICT (id) DO UPDATE SET fetched_at = now()`)
		require.NoError(t, err)
		var n int
		require.NoError(t, tx.QueryRow(ctx, `SELECT count(*) FROM devices.device_crl`).Scan(&n))
		// Обновление прошивки (R1.2.1): выпуск, выкат с явной группой из
		// устройства организации A и состояние обновления устройства
		// организации B — без контекста организации.
		release, rollout := uuid.New(), uuid.New()
		_, err = tx.Exec(ctx, `
			INSERT INTO devices.firmware_releases (release_id, version, version_major, version_minor, version_patch,
			    secure_version, sha256, size_bytes, object_key, signer_key_digest, idf_version, published_at)
			VALUES ($1, '0.3.0', 0, 3, 0, 1, repeat('a', 64), 1024, 'firmware/0.3.0/a.bin', repeat('b', 64), 'v5.5.5', now())`,
			release)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `
			INSERT INTO devices.firmware_rollouts (rollout_id, release_id, state, percent, max_failures, created_at, updated_at)
			VALUES ($1, $2, 'RUNNING', 0, 1, now(), now())`, rollout, release)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `UPDATE devices.firmware_rollouts SET percent = 10, updated_at = now() WHERE rollout_id = $1`, rollout)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `INSERT INTO devices.firmware_rollout_devices (rollout_id, device_id) VALUES ($1, $2)`,
			rollout, device)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `
			INSERT INTO devices.device_firmware (device_id, reported_version, reported_at, updated_at)
			VALUES ($1, '0.2.0', now(), now())`, e.tenants.B.DeviceIDs[0])
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `
			UPDATE devices.device_firmware SET rollout_id = $2, state = 'OFFERED', attempts = 1, updated_at = now()
			WHERE device_id = $1`, e.tenants.B.DeviceIDs[0], rollout)
		require.NoError(t, err)
		return nil
	}))

	for _, stmt := range []string{
		`SELECT room FROM devices.devices`,
		`SELECT retention_days FROM devices.devices`,
		`SELECT * FROM devices.devices`,
		`UPDATE devices.devices SET status = 'BLOCKED'`,
		`INSERT INTO devices.devices (device_id, serial_number, status) VALUES (gen_random_uuid(), 'x', 'PROVISIONED')`,
		`UPDATE devices.device_certificates SET certificate_pem = 'x'`,
		`DELETE FROM devices.device_certificates`,
		`SELECT count(*) FROM devices.device_claims`,
		`SELECT count(*) FROM devices.outbox`,
		`DELETE FROM devices.device_crl`,
		// Выпуски не изменяются и не удаляются (запрет понижения сверяет с
		// каждым опубликованным), группа выката только пополняется.
		`UPDATE devices.firmware_releases SET secure_version = 0`,
		`DELETE FROM devices.firmware_releases`,
		`UPDATE devices.firmware_rollouts SET release_id = gen_random_uuid()`,
		`DELETE FROM devices.firmware_rollout_devices`,
		`DELETE FROM devices.device_firmware`,
	} {
		// И-10 tenant-isolation.md: операция за пределами прав роли выпуска.
		err := e.pool.InSystemTx(ctx, pg.RoleProvisioner, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "И-10: роли выпуска доступно: %s", stmt)
	}

	// Рабочая роль реестр сертификатов не видит вовсе.
	err := e.pool.InTenantTx(ctx, e.tenants.A.ID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT count(*) FROM devices.device_certificates`)
		return err
	})
	assert.Equal(t, "42501", pgCode(err), "рабочей роли доступен реестр сертификатов")
	err = e.pool.InTenantTx(ctx, e.tenants.A.ID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT count(*) FROM devices.device_crl`)
		return err
	})
	assert.Equal(t, "42501", pgCode(err), "рабочей роли доступен список отзыва")
	for _, table := range []string{"devices.firmware_releases", "devices.firmware_rollouts",
		"devices.firmware_rollout_devices", "devices.device_firmware"} {
		err = e.pool.InTenantTx(ctx, e.tenants.A.ID, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `SELECT count(*) FROM `+table)
			return err
		})
		assert.Equal(t, "42501", pgCode(err), "рабочей роли доступна %s", table)
	}

	rows, err := e.admin.Query(ctx, `
		SELECT column_name FROM information_schema.column_privileges
		WHERE grantee = 'alveola_provisioner' AND table_schema = 'devices' AND table_name = 'devices'
		  AND privilege_type = 'SELECT'`)
	require.NoError(t, err)
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"device_id", "serial_number", "status", "tenant_id"}, columns,
		"И-10: колоночные права роли выпуска")

	var cmd string
	require.NoError(t, e.admin.QueryRow(ctx, `
		SELECT polcmd::text FROM pg_policy
		WHERE polrelid = 'devices.devices'::regclass AND 'alveola_provisioner'::regrole = ANY (polroles)`).Scan(&cmd))
	assert.Equal(t, "r", cmd, "И-10: политика роли выпуска — FOR SELECT")
}
