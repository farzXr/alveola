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

// down откатывает одну последнюю миграцию, up применяет её снова.
func TestRun_DownThenUp(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)
	var out bytes.Buffer

	require.NoError(t, pgmigrations.Run(t.Context(), db.OwnerDSN, pgmigrations.CommandDown, &out))
	assert.Contains(t, out.String(), "down")
	require.NoError(t, pgmigrations.Run(t.Context(), db.OwnerDSN, pgmigrations.CommandStatus, &out))
	assert.Contains(t, out.String(), "не применена", "последняя миграция откачена")

	out.Reset()
	require.NoError(t, pgmigrations.Run(t.Context(), db.OwnerDSN, pgmigrations.CommandUp, &out))
	assert.Contains(t, out.String(), "up")
	assert.NotContains(t, out.String(), "ошибка")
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
