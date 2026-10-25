//go:build isolation

package isolation

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestVerify_DeployedCatalog — шаг 5 набора изоляции по каталогу
// развёрнутой базы (R1.8.2; сверка R0.10.6, G6-29): после восстановления
// из копии и до возобновления приёма (12-deployment-plan.md, раздел 6,
// шаг 9; 13-runbook.md, 4.42, шаг 6) проверить, что у каждой таблицы с
// tenant_id включены ENABLE и FORCE ROW LEVEL SECURITY и есть политика
// alveola_app, ни у одной роли нет BYPASSRLS, а экспортёру метрик
// CloudNativePG не доступна ни одна таблица, а пользователь alveola
// наследует только alveola_app (R1.8.6: служебные роли — без
// наследования и после согласования managed.roles оператором). Остальной набор поднимает
// собственные контейнеры и восстановленное окружение не проверяет.
//
// DSN — переменная ISOLATION_VERIFY_DSN (make verify-isolation,
// deploy/staging/restore.sh); без неё тест пропускается, поэтому в
// make test-isolation он ничего не делает. Роль — любая с входом в базу
// alveola: каталог читается без особых прав.
func TestVerify_DeployedCatalog(t *testing.T) {
	dsn := os.Getenv("ISOLATION_VERIFY_DSN")
	if dsn == "" {
		t.Skip("ISOLATION_VERIFY_DSN не задан: проверка развёрнутой базы — make verify-isolation")
	}
	conn, err := pgx.Connect(t.Context(), dsn)
	require.NoError(t, err, "подключение к проверяемой базе")
	t.Cleanup(func() { assert.NoError(t, conn.Close(context.Background())) })

	tables := catalogTenantTables(t, conn)
	assertTablesProtected(t, tables)
	assert.Empty(t, bypassRoles(t, conn), "роли с BYPASSRLS")
	assert.Empty(t, exporterTables(t, conn), "таблицы, доступные экспортёру метрик cnpg_metrics_exporter")
	assertOnlyAppInherited(t, appMemberships(t, conn))
	t.Logf("проверено таблиц с tenant_id: %d", len(tables))
}

// exporterTables — таблицы и представления схем приложения, на которые у
// экспортёра метрик CloudNativePG есть хоть одно право. Миграция 1070301
// (R1.7.3) выдаёт ему только CONNECT к базе: метрики сервера он читает
// через pg_monitor, данные организаций — нет. Роли нет (dev, тесты) —
// пустой перечень.
func exporterTables(t *testing.T, conn *pgx.Conn) []string {
	t.Helper()
	rows, err := conn.Query(t.Context(), `
		SELECT n.nspname || '.' || c.relname
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'cnpg_metrics_exporter')
		  AND c.relkind IN ('r', 'p', 'v', 'm')
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND n.nspname NOT LIKE 'pg\_toast%'
		  AND has_table_privilege('cnpg_metrics_exporter', c.oid,
		      'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')
		ORDER BY 1`)
	require.NoError(t, err)
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return names
}
