//go:build isolation

package isolation

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/pg"
)

// managedRole — роль spec.managed.roles кластера CloudNativePG.
type managedRole struct {
	Inherit bool
	InRoles []string
}

// TestStep9_ManagedRolesManifest — членство пользователя alveola в
// манифесте кластера staging и prod (deploy/staging/postgres.yaml) и в
// базе после всех миграций (R1.8.6). Оператор CloudNativePG сверяет
// членство каждой роли managed.roles с её inRoles и отзывает лишнее:
//   - inRoles alveola — ровно роли, которые выдают миграции: роль,
//     выданная миграцией и забытая в манифесте, — попытка REVOKE в каждом
//     цикле согласования; роль в манифесте без миграции — GRANT от
//     оператора с его умолчаниями;
//   - inherit: false — умолчание для членства, которое выдаст оператор
//     (GRANT без WITH): служебная роль без наследования (отказ), а не
//     тихое наследование её прав (00-conventions.md, раздел 10.1);
//   - владельца alveola_owner в managed.roles нет: его членство в
//     созданных им ролях (ADMIN OPTION, PostgreSQL 16+) выдаёт сам
//     PostgreSQL, и сверка с пустым inRoles давала REVOKE с отказом
//     «dependent privileges exist».
func TestStep9_ManagedRolesManifest(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1)

	roles := managedRoles(t, filepath.Join("..", "..", "deploy", "staging", "postgres.yaml"))
	assert.NotContains(t, roles, "alveola_owner", "владелец базы в managed.roles")
	app, ok := roles["alveola"]
	require.True(t, ok, "пользователь alveola в managed.roles")
	assert.False(t, app.Inherit, "inherit пользователя alveola")

	got := appMemberships(t, e.admin)
	var granted []string
	for role := range got {
		// Членством в этих ролях управляет migrate service-access (R2.5.2):
		// в inRoles они вернули бы отозванное.
		if !slices.Contains(pg.ServiceAccessRoles, role) {
			granted = append(granted, role)
		}
	}
	assert.ElementsMatch(t, granted, app.InRoles,
		"inRoles пользователя alveola (deploy/staging/postgres.yaml) — роли, которые выдают миграции")
	assertOnlyAppInherited(t, got)

	// Пользователи сервисов (R2.5.1, R2.5.3–R2.5.6): тот же уговор — наследуется
	// только рабочая группа сервиса, служебные роли — только SET ROLE.
	for _, user := range []string{pg.NotificationsUser, pg.IngestionUser, pg.MonitoringUser, pg.RuntimeUser, pg.DevicesUser,
		pg.TenantUser, pg.IdentityUser, pg.AdminUser, pg.SchedulerUser, pg.GatewayUser} {
		svc, ok := roles[user]
		require.True(t, ok, "пользователь %s в managed.roles", user)
		assert.False(t, svc.Inherit, "inherit пользователя %s", user)
		granted = granted[:0]
		for role := range userMemberships(t, e.admin, user) {
			granted = append(granted, role)
		}
		assert.ElementsMatch(t, granted, svc.InRoles,
			"inRoles пользователя %s (deploy/staging/postgres.yaml) — роли, которые выдают миграции", user)
	}
}

// assertOnlyAppInherited — из ролей пользователя alveola наследуется
// только рабочая alveola_app; служебные — только SET ROLE в системной
// транзакции (pg.Pool.InSystemTx).
func assertOnlyAppInherited(t *testing.T, memberships map[string]bool) {
	t.Helper()
	assert.True(t, memberships[pg.AppRole], "alveola наследует %s", pg.AppRole)
	for role, inherit := range memberships {
		if role != pg.AppRole && !slices.Contains(pg.ServiceGroups, role) {
			assert.False(t, inherit, "alveola наследует служебную роль %s", role)
		}
	}
}

// appMemberships — роли, членом которых является пользователь alveola, и
// наследует ли он их. PostgreSQL 16+ хранит выдачу каждого grantor
// отдельной строкой (миграция — от alveola_owner, оператор CloudNativePG —
// от суперпользователя), а наследование есть, если его даёт хоть одна.
func appMemberships(t *testing.T, q catalogQuerier) map[string]bool {
	t.Helper()
	return userMemberships(t, q, "alveola")
}

// userMemberships — роли, членом которых является пользователь user, и
// наследует ли он их.
func userMemberships(t *testing.T, q catalogQuerier, user string) map[string]bool {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		SELECT r.rolname, bool_or(m.inherit_option)
		FROM pg_auth_members m JOIN pg_roles r ON r.oid = m.roleid
		WHERE m.member = $1::regrole
		GROUP BY r.rolname`, user)
	require.NoError(t, err)
	out := map[string]bool{}
	var (
		role    string
		inherit bool
	)
	_, err = pgx.ForEachRow(rows, []any{&role, &inherit}, func() error {
		out[role] = inherit
		return nil
	})
	require.NoError(t, err)
	return out
}

// managedRoles — spec.managed.roles ресурса Cluster из многодокументного
// манифеста path.
func managedRoles(t *testing.T, path string) map[string]managedRole {
	t.Helper()
	raw, err := os.ReadFile(path) // #nosec G304 -- путь — константа теста
	require.NoError(t, err)
	out := map[string]managedRole{}
	found := false
	for doc := range strings.SplitSeq(string(raw), "\n---\n") {
		m, err := yaml.Parser().Unmarshal([]byte(doc))
		require.NoError(t, err)
		if m["kind"] != "Cluster" {
			continue
		}
		found = true
		managed := field[map[string]any](field[map[string]any](m, "spec"), "managed")
		for _, item := range field[[]any](managed, "roles") {
			r, _ := item.(map[string]any) //nolint:errcheck // не объект — роль без полей, сверка ниже её отвергнет
			var in []string
			for _, v := range field[[]any](r, "inRoles") {
				s, _ := v.(string) //nolint:errcheck // не строка — пустое имя, сверка ниже его отвергнет
				in = append(in, s)
			}
			out[field[string](r, "name")] = managedRole{Inherit: field[bool](r, "inherit"), InRoles: in}
		}
	}
	require.True(t, found, "%s: нет ресурса Cluster", path)
	return out
}

// field — значение ключа k объекта YAML нужного типа; нет ключа или
// другой тип — нулевое значение.
func field[T any](m map[string]any, k string) T {
	v, _ := m[k].(T) //nolint:errcheck // нулевое значение и есть ответ на отсутствие
	return v
}
