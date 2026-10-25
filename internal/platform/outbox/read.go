package outbox

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/pg"
)

// ReadPublished возвращает опубликованные записи таблицы t с
// идентификаторами ids в порядке seq — для повторной доставки событий
// подписчику после восстановления его хранилища из копии (R2.1.3;
// 12-deployment-plan.md, раздел 4.1: msgbus/inproc.Replay). Запись, уже
// удалённая очисткой (OutboxRetention, 7 суток) или ещё не опубликованная,
// в ответ не попадает: неопубликованную шина доставит сама.
//
// Чтение — от роли публикатора (И-3 tenant-isolation.md: записи всех
// организаций), без аренды и без отметок: таблица не меняется.
func ReadPublished(ctx context.Context, pool *pg.Pool, t Table, ids []uuid.UUID) ([]Message, error) {
	if err := t.validate(); err != nil {
		return nil, err
	}
	var msgs []Message
	err := pool.InSystemTx(ctx, pg.RoleOutboxPublisher, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, tenant_id, relation_key, kind, op, priority, topic,
			       event_type, payload, traceparent, created_at, seq, attempts
			FROM `+t.ident()+`
			WHERE id = ANY($1) AND published_at IS NOT NULL
			ORDER BY seq`, ids)
		if err != nil {
			return err
		}
		msgs, err = pgx.CollectRows(rows, scanMessage)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("outbox: чтение опубликованных %s: %w", t, err)
	}
	return msgs, nil
}
