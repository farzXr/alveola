package pg

import (
	"github.com/jackc/pgx/v5"
	"github.com/stephenafamo/bob"
	bobpgx "github.com/stephenafamo/bob/drivers/pgx"
)

// Bob возвращает исполнитель запросов Bob поверх транзакции единицы
// работы (13a-technology-stack.md, раздел 3.5). Запросы моделей Bob
// выполняются в той же транзакции, что и set_config контекста
// организации, поэтому подчиняются RLS:
//
//	err := pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
//		devices, err := models.Devices.Query(
//			models.SelectWhere.Devices.SiteID.EQ(siteID),
//		).All(ctx, pg.Bob(tx))
//		...
//	})
//
// Фиксацией и откатом управляет InTenantTx: у возвращаемого значения
// Commit и Rollback не вызываются.
func Bob(tx pgx.Tx) bob.Executor {
	return bobpgx.NewTx(tx, nil)
}
