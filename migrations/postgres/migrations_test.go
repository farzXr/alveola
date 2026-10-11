package postgres_test

import (
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pgmigrations "alveola/migrations/postgres"
)

// badOwnerDSN не разбирается: порт не число. Маскировка паролей в ошибке
// pgx обрывает значение на экранированном пробеле, а пользователя и узел
// не скрывает вовсе.
const badOwnerDSN = `host=db.internal user=schema_owner password=first\ tail port=x`

func assertNoDSN(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	for _, part := range []string{"db.internal", "schema_owner", "first", "tail"} {
		assert.NotContains(t, err.Error(), part)
	}
}

// Ошибка уходит в журнал задачи миграций: строка подключения владельца
// схем в неё не попадает (как в pg.New, TestNew_BadDSNDoesNotLeakSecret).
func TestRun_BadDSNDoesNotLeakSecret(t *testing.T) {
	t.Parallel()
	assertNoDSN(t, pgmigrations.Run(t.Context(), badOwnerDSN, pgmigrations.CommandStatus, io.Discard))
}

// R0.2.11: то же для схем очереди в тестах.
func TestMigrateRiverSchema_BadDSNDoesNotLeakSecret(t *testing.T) {
	t.Parallel()
	assertNoDSN(t, pgmigrations.MigrateRiverSchema(t.Context(), badOwnerDSN, "jobs"))
}
