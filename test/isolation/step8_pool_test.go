//go:build isolation

package isolation

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Шаг 8 (10-test-strategy.md, раздел 5; tenant-isolation.md, раздел 6,
// шаг 7): утечка контекста организации через пул. После InTenantTx(A)
// на ТОМ ЖЕ соединении запрос в обход InTenantTx возвращает нуль строк
// без ошибки.
//
// Мутации, которые этот шаг ловит:
//   - set_config(..., false) или SET без LOCAL — запрос вернёт строки A;
//   - current_setting(...) без NULLIF — запрос упадёт с ошибкой разбора
//     uuid (22P02): настройка вернулась к пустой строке, а не к NULL.
func TestStep8_PoolDoesNotLeakTenantContext(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 1) // одно соединение: следующий запрос — на нём же
	tables := e.tenantTables(t)

	var pidInside int32
	require.NoError(t, e.pool.InTenantTx(t.Context(), e.tenants.A.ID, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM testkit.tenant_probe`).Scan(&n); err != nil {
			return err
		}
		require.Equal(t, len(e.tenants.A.Probes), n, "в транзакции видны строки A")
		return tx.QueryRow(t.Context(), `SELECT pg_backend_pid()`).Scan(&pidInside)
	}))

	require.NoError(t, e.pool.UnsafeRawConnForIsolationTest(t.Context(), func(conn *pgx.Conn) error {
		var pid int32
		require.NoError(t, conn.QueryRow(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid))
		require.Equal(t, pidInside, pid, "запрос в обход выполняется на соединении, которым пользовалась A")

		for _, tt := range tables {
			var readable bool
			require.NoError(t, conn.QueryRow(t.Context(),
				`SELECT has_table_privilege($1, 'SELECT')`, tt.String()).Scan(&readable))
			if !readable || rlsExempt[tt.String()] {
				continue
			}
			var n int
			err := conn.QueryRow(t.Context(), `SELECT count(*) FROM `+tt.ident()).Scan(&n)
			if !assert.NoError(t, err,
				"%s: без контекста ожидалась пустая выборка, получена ошибка (SQLSTATE %s) — нет NULLIF в политике?",
				tt, pgCode(err)) {
				continue
			}
			assert.Zero(t, n, "ИЗОЛЯЦИЯ НАРУШЕНА: в обход InTenantTx видно %d строк в %s", n, tt)
		}
		return nil
	}))
}

// Шаг 8 tenant-isolation.md, раздел 6 (в 10-test-strategy.md — часть
// шага 8 и 13a, раздел 3.5): конкурентные запросы двух организаций через
// общий пул в течение нескольких секунд; ни один ответ не содержит строк
// чужой организации.
func TestStep8_ConcurrentTenantsShareNoRows(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 4)

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var queries, leaks atomic.Int64
	var wg sync.WaitGroup
	for w := range 8 {
		tenant, own := e.tenants.A.ID, len(e.tenants.A.Probes)
		if w%2 == 1 {
			tenant, own = e.tenants.B.ID, len(e.tenants.B.Probes)
		}
		wg.Go(func() {
			for ctx.Err() == nil {
				err := e.pool.InTenantTx(ctx, tenant, func(tx pgx.Tx) error {
					rows, err := tx.Query(ctx, `SELECT tenant_id FROM testkit.tenant_probe`)
					if err != nil {
						return err
					}
					ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
					if err != nil {
						return err
					}
					for _, id := range ids {
						if id != tenant {
							leaks.Add(1)
						}
					}
					if len(ids) != own {
						leaks.Add(1)
					}
					return nil
				})
				if err != nil && ctx.Err() == nil {
					t.Errorf("запрос организации %s: %v", tenant, err)
					return
				}
				queries.Add(1)
			}
		})
	}
	wg.Wait()
	assert.Zero(t, leaks.Load(), "ИЗОЛЯЦИЯ НАРУШЕНА: ответы содержат чужие строки")
	assert.Greater(t, queries.Load(), int64(100), "нагрузка достаточна для перемешивания соединений пула")
}
