//go:build isolation

package isolation

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// env — база с фикстурой двух организаций, пул приложения и соединение
// суперпользователя для чтения каталога.
type env struct {
	db      testkit.PostgresDB
	pool    *pg.Pool
	tenants testkit.Tenants
	admin   *pgx.Conn
}

func newEnv(t *testing.T, maxConns int32) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	tenants := testkit.TwoTenants(t, db)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: maxConns})
	require.NoError(t, err)
	t.Cleanup(closePool)
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	return &env{db: db, pool: pool, tenants: tenants, admin: admin}
}

// tenantTable — таблица с колонкой tenant_id.
type tenantTable struct {
	schema, name string
	rls, force   bool
	appPolicy    bool
}

func (tt tenantTable) String() string { return tt.schema + "." + tt.name }

func (tt tenantTable) ident() string { return pgx.Identifier{tt.schema, tt.name}.Sanitize() }

// tenantTables находит по каталогу все таблицы приложения с колонкой
// tenant_id: новая таблица попадает в проверки без правки набора.
func (e *env) tenantTables(t *testing.T) []tenantTable {
	t.Helper()
	return catalogTenantTables(t, e.admin)
}

// catalogQuerier — соединение, по которому читается каталог: база теста
// (суперпользователь) либо развёрнутая база (verify_test.go, R1.8.2).
type catalogQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// catalogTenantTables — таблицы с колонкой tenant_id и признаки защиты по
// каталогу PostgreSQL. Каталог (pg_class, pg_policy) читает любая роль.
func catalogTenantTables(t *testing.T, q catalogQuerier) []tenantTable {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		SELECT n.nspname, c.relname, c.relrowsecurity, c.relforcerowsecurity,
		       EXISTS (SELECT 1 FROM pg_policy p
		               WHERE p.polrelid = c.oid
		                 AND 'alveola_app'::regrole = ANY (p.polroles))
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'tenant_id' AND NOT a.attisdropped
		WHERE c.relkind IN ('r', 'p')
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		ORDER BY 1, 2`)
	require.NoError(t, err)
	tables, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (tenantTable, error) {
		var tt tenantTable
		err := r.Scan(&tt.schema, &tt.name, &tt.rls, &tt.force, &tt.appPolicy)
		return tt, err
	})
	require.NoError(t, err)
	require.NotEmpty(t, tables, "в базе нет ни одной таблицы организации — набор ничего не проверяет")
	return tables
}

func pgCode(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}
