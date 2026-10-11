//go:build integration

package postgres_test

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
	pgmigrations "alveola/migrations/postgres"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// База теста клонируется из шаблона, к которому testkit уже применил
// миграции: status показывает их применёнными, повторный up ничего не
// делает.
func TestRun_StatusAndIdempotentUp(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)

	var out bytes.Buffer
	require.NoError(t, pgmigrations.Run(t.Context(), db.OwnerDSN, pgmigrations.CommandStatus, &out))
	entries, err := pgmigrations.FS.ReadDir(".")
	require.NoError(t, err)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") {
			assert.Contains(t, out.String(), e.Name())
		}
	}
	assert.NotContains(t, out.String(), "не применена")

	out.Reset()
	require.NoError(t, pgmigrations.Run(t.Context(), db.OwnerDSN, pgmigrations.CommandUp, &out))
	assert.Contains(t, out.String(), "новых миграций нет")
}

// Миграция журнала аудита откат отвергает: down не удаляет журнал
// (NFR-AUD-1). Миграции после неё откатываются по одной, пока откат не
// дойдёт до журнала; сама она и все предшествующие остаются применёнными.
func TestRun_DownRefusedForAuditLog(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)
	var out bytes.Buffer

	var err error
	for range 100 { // больше, чем миграций: цикл кончается ошибкой отката
		if err = pgmigrations.Run(t.Context(), db.OwnerDSN, pgmigrations.CommandDown, &out); err != nil {
			break
		}
	}
	require.Error(t, err)
	assert.Contains(t, err.Error(), "журнал аудита не удаляется откатом миграции")

	out.Reset()
	require.NoError(t, pgmigrations.Run(t.Context(), db.OwnerDSN, pgmigrations.CommandStatus, &out))
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		// Номер миграции — до первого подчёркивания; номера одной длины
		// сравниваются как строки.
		if version, _, _ := strings.Cut(line, "_"); version <= "0020701" {
			assert.NotContains(t, line, "не применена", "миграция до журнала аудита включительно применена")
		}
	}
}

// Схема platform существует, её USAGE есть у рабочей роли и нет у PUBLIC;
// новая функция владельца не исполняется рабочей ролью без явного права.
func TestPlatformSchemaAndFunctionDefaults(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)
	owner, err := pgx.Connect(t.Context(), db.OwnerDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, owner.Close(context.Background())) })

	var appUsage, publicUsage bool
	require.NoError(t, owner.QueryRow(t.Context(), `
		SELECT has_schema_privilege('alveola_app', 'platform', 'USAGE'),
		       EXISTS (SELECT 1 FROM pg_namespace n, aclexplode(n.nspacl) a
		               WHERE n.nspname = 'platform' AND a.grantee = 0)`).Scan(&appUsage, &publicUsage))
	assert.True(t, appUsage)
	assert.False(t, publicUsage)

	_, err = owner.Exec(t.Context(), `CREATE FUNCTION platform.probe() RETURNS int LANGUAGE sql AS 'SELECT 1'`)
	require.NoError(t, err)
	var canExecute bool
	require.NoError(t, owner.QueryRow(t.Context(),
		`SELECT has_function_privilege('alveola', 'platform.probe()', 'EXECUTE')`).Scan(&canExecute))
	assert.False(t, canExecute, "EXECUTE не выдаётся PUBLIC по умолчанию (И-2)")
}

func TestRun_UnknownCommand(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)
	err := pgmigrations.Run(t.Context(), db.OwnerDSN, "redo", &bytes.Buffer{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `неизвестная команда миграций "redo"`)
}

// Таблицы river создаёт Go-миграция: status называет её по имени, у
// рабочей роли есть права на таблицы, последовательности и функции river
// и нет прав на остальные таблицы схемы platform, кроме журнала доставок
// и ключей организаций (R0.8.1: под RLS по tenant_id, только чтение и
// вставка).
func TestRiverMigration(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)

	var out bytes.Buffer
	require.NoError(t, pgmigrations.Run(t.Context(), db.OwnerDSN, pgmigrations.CommandStatus, &out))
	assert.Contains(t, out.String(), "0020902_platform_river.go")

	owner, err := pgx.Connect(t.Context(), db.OwnerDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, owner.Close(context.Background())) })
	var version int
	require.NoError(t, owner.QueryRow(t.Context(),
		`SELECT max(version) FROM platform.river_migration WHERE line = 'main'`).Scan(&version))
	assert.Equal(t, 8, version, "версия river закреплена миграцией")

	for _, obj := range []struct{ query, name string }{
		{`SELECT has_table_privilege('alveola_app', 'platform.river_job', 'SELECT,INSERT,UPDATE,DELETE')`, "river_job"},
		{`SELECT has_table_privilege('alveola_app', 'platform.river_leader', 'SELECT,INSERT,UPDATE,DELETE')`, "river_leader"},
		{`SELECT has_table_privilege('alveola_app', 'platform.river_queue', 'SELECT,INSERT,UPDATE,DELETE')`, "river_queue"},
		{`SELECT has_sequence_privilege('alveola_app', 'platform.river_job_id_seq', 'USAGE')`, "river_job_id_seq"},
		{`SELECT has_function_privilege('alveola_app',
		     'platform.river_job_state_in_bitmask(bit, platform.river_job_state)', 'EXECUTE')`, "river_job_state_in_bitmask"},
	} {
		var ok bool
		require.NoError(t, owner.QueryRow(t.Context(), obj.query).Scan(&ok))
		assert.True(t, ok, "права рабочей роли на %s", obj.name)
	}

	// Права выданы поимённо: прочие таблицы схемы рабочей роли недоступны.
	rows, err := owner.Query(t.Context(), `
		SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'platform' AND c.relkind = 'r'
		  AND has_table_privilege('alveola_app', c.oid, 'SELECT')
		ORDER BY 1`)
	require.NoError(t, err)
	readable, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	for _, name := range readable {
		assert.True(t, strings.HasPrefix(name, "river_") || name == "bus_deliveries" || name == "tenant_keys",
			"рабочая роль читает platform.%s", name)
	}
}
