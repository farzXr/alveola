package repo

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/pg"
	"alveola/internal/scheduler/app/cleanup"
)

// ActivityPurger — удаление записей журнала действий организаций
// audit.activity_log с истёкшим сроком хранения под ролью
// alveola_activity_cleaner (строка И-15 реестра служебных доступов,
// 2070101_audit_activity_log.sql): записи всех организаций, без контекста
// организации, и только истёкшие — политика роли не пропускает
// действующую запись ни к чтению, ни к удалению, а содержимое записи
// (субъект, объект) ей недоступно правами на колонки.
type ActivityPurger struct {
	pool *pg.Pool
}

var _ cleanup.ActivityPurger = (*ActivityPurger)(nil)

// NewActivityPurger — очистка журнала над пулом приложения.
func NewActivityPurger(pool *pg.Pool) *ActivityPurger { return &ActivityPurger{pool: pool} }

// DeleteExpired — cleanup.ActivityPurger. Отбор пакета — по индексу
// activity_log_expires_idx; условие срока повторяет политику роли, чтобы
// пакет не зависел от неё (политика — защита, а не отбор).
func (p *ActivityPurger) DeleteExpired(ctx context.Context, limit int) (int64, error) {
	var n int64
	// И-15 tenant-isolation.md: очистка журнала действий организаций по сроку.
	err := p.pool.InSystemTx(ctx, pg.RoleActivityCleaner, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			DELETE FROM audit.activity_log
			WHERE activity_id IN (
			    SELECT activity_id FROM audit.activity_log
			    WHERE expires_at <= now()
			    ORDER BY expires_at
			    LIMIT $1)`, limit)
		if err != nil {
			return err
		}
		n = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("журнал действий организаций: удаление истёкших записей: %w", err)
	}
	return n, nil
}
