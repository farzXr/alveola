//go:build isolation

package pg

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// UnsafeRawConnForIsolationTest выдаёт соединение пула В ОБХОД
// InTenantTx. Существует только в сборке с тегом isolation — набору
// изоляции (test/isolation) — и в бинарь приложения не попадает.
//
// Нужно шагу 8 набора (10-test-strategy.md, раздел 5; tenant-isolation.md,
// раздел 6, шаг 7): утечка контекста организации обнаруживается только
// запросом в обход транзакционной обёртки по соединению, которое уже
// использовала другая организация. При MaxConns = 1 соединение — то же.
func (p *Pool) UnsafeRawConnForIsolationTest(ctx context.Context, fn func(*pgx.Conn) error) error {
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return fn(conn.Conn())
}
