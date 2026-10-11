package pg

import (
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

// RiverDriver возвращает драйвер river поверх пула приложения
// (13a-technology-stack.md, раздел 5): клиент river выполняет свои
// запросы сам — выборку заданий, выбор лидера, очистку, — вне InTenantTx.
// Таблицы очереди не содержат tenant_id и RLS не подлежат; права на них
// выданы рабочей роли миграцией river (migrations/postgres/river.go).
//
// Задание, которое ставится в одной транзакции с доменным изменением,
// вставляется клиентом river в транзакцию InTenantTx (InsertTx): драйвер
// принимает любую pgx.Tx.
//
// Отдельный метод, а не доступ к пулу: пул pgxpool не экспортируется
// (doc.go), и единственный, кому он нужен целиком, — river.
func (p *Pool) RiverDriver() *riverpgxv5.Driver {
	return riverpgxv5.New(p.pool)
}
