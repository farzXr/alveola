package repo

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/scheduler/app/cleanup"
)

// OutboxPurger — удаление опубликованных записей исходящих таблиц
// модулей под ролью alveola_outbox_cleaner (строка И-12 реестра
// служебных доступов, 1050103_platform_outbox_cleaner.sql): записи всех
// организаций, без контекста организации, и только опубликованные —
// политика роли не пропускает неопубликованную запись ни к чтению, ни к
// удалению, а тело записи (payload) ей недоступно правами на колонки.
type OutboxPurger struct {
	pool *pg.Pool
}

var _ cleanup.Purger = (*OutboxPurger)(nil)

// NewOutboxPurger — очистка над пулом приложения.
func NewOutboxPurger(pool *pg.Pool) *OutboxPurger { return &OutboxPurger{pool: pool} }

// DeletePublished — cleanup.Purger. Выборка пакета идёт по частичному
// индексу outbox_published_idx (1050104_outbox_published_idx.sql) в
// порядке публикации: без него каждый пакет сканировал бы таблицу целиком.
func (p *OutboxPurger) DeletePublished(ctx context.Context, t outbox.Table, before time.Time, limit int) (int64, error) {
	ident := pgx.Identifier{string(t), "outbox"}.Sanitize()
	var n int64
	// И-12 tenant-isolation.md: очистка опубликованных записей outbox.
	err := p.pool.InSystemTx(ctx, pg.RoleOutboxCleaner, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			DELETE FROM `+ident+`
			WHERE id IN (
			    SELECT id FROM `+ident+`
			    WHERE published_at IS NOT NULL AND published_at < $1
			    ORDER BY published_at
			    LIMIT $2)`, before.UTC(), limit)
		if err != nil {
			return err
		}
		n = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("%s: удаление опубликованных записей: %w", t, err)
	}
	return n, nil
}
