package repo

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/scheduler/app/cleanup"
	"alveola/internal/scheduler/app/datareq"
)

// OutboxEraser — последний перед ключами шаг саги удаления (R1.5.3):
// опубликованные записи исходящих таблиц организации и её неразобранные
// сообщения platform.failed_messages, а также журнал действий
// организации audit.activity_log (R2.7.1), под ролью alveola_data_eraser
// (строка И-13 реестра служебных доступов) с контекстом организации.
// Неопубликованные доменные события шаг не удаляет и считает: событие
// отвязки устройства обязано дойти до отзыва сертификата, и пока очередь
// организации не пуста, шаг ждёт. Неопубликованные записи RELATION, не
// взятые публикатором, удаляются (политика eraser_delete): отношения
// удаляемой организации не публикуются; взятые публикатором — считаются
// ожидающими.
type OutboxEraser struct {
	pool   *pg.Pool
	tables []outbox.Table
}

var _ datareq.OutboxEraser = (*OutboxEraser)(nil)

// NewOutboxEraser — шаг над исходящими таблицами модулей (cleanup.OutboxTables).
func NewOutboxEraser(pool *pg.Pool) *OutboxEraser {
	return &OutboxEraser{pool: pool, tables: cleanup.OutboxTables}
}

// PurgeTenant — datareq.OutboxEraser: удалено записей и сколько
// неопубликованных осталось.
func (e *OutboxEraser) PurgeTenant(ctx context.Context, tenantID uuid.UUID) (deleted, pending int64, err error) {
	// И-13 tenant-isolation.md: удаление данных организации по заявке.
	err = e.pool.InSystemTenantTx(ctx, pg.RoleDataEraser, tenantID, func(tx pgx.Tx) error {
		for _, t := range e.tables {
			ident := pgx.Identifier{string(t), "outbox"}.Sanitize()
			// Политика eraser_delete пропускает опубликованные записи и не
			// взятые публикатором записи RELATION организации из контекста.
			tag, err := tx.Exec(ctx, `DELETE FROM `+ident)
			if err != nil {
				return fmt.Errorf("%s: удаление записей организации: %w", t, err)
			}
			deleted += tag.RowsAffected()
			var left int64
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+ident+` WHERE published_at IS NULL`).Scan(&left); err != nil {
				return fmt.Errorf("%s: неопубликованные записи организации: %w", t, err)
			}
			pending += left
		}
		// RLS у очереди неразобранных нет (И-7): организация — условием.
		tag, err := tx.Exec(ctx, `DELETE FROM platform.failed_messages WHERE tenant_id = $1`, tenantID)
		if err != nil {
			return fmt.Errorf("platform.failed_messages: удаление сообщений организации: %w", err)
		}
		deleted += tag.RowsAffected()
		// Журнал действий организации (R2.7.1) — данные организации, а не
		// журнал операторов: удаляется вместе с ними (06-data-contracts.md,
		// раздел 4.2). Здесь, а не отдельным шагом: шаг повторяется, пока
		// в исходящих таблицах есть неопубликованные события, а среди них
		// бывают и события журнала. Запись, доставленную потребителю после
		// шага, журнал отбрасывает сам (организация ожидает удаления).
		tag, err = tx.Exec(ctx, `DELETE FROM audit.activity_log WHERE tenant_id = $1`, tenantID)
		if err != nil {
			return fmt.Errorf("audit.activity_log: удаление журнала организации: %w", err)
		}
		deleted += tag.RowsAffected()
		return nil
	})
	return deleted, pending, err
}
