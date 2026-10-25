package inproc

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
)

// ReplayBatch — событий за одно чтение исходящей таблицы при повторе.
const ReplayBatch = 1000

// ReplayStats — итог повтора.
type ReplayStats struct {
	// Delivered — доставок подписчику, завершённых успешно с момента since.
	Delivered int
	// Replayed — событий, переданных обработчику повторно.
	Replayed int
	// Missing — доставок, событий которых в исходящей таблице уже нет
	// (удалены очисткой по сроку хранения, 7 суток): повтор неполон.
	Missing int
}

// Replay повторно передаёт обработчику handle события, доставку которых
// подписчик consumer подтвердил не раньше since, — восстановление
// хранилища подписчика из копии (R2.1.3; 12-deployment-plan.md, раздел
// 4.1): копия, снятая в момент since, не содержит записанного после неё,
// а события остаются в исходящей таблице table (outbox, 7 суток) — как в
// Kafka на R2 остаются в топике (там повтор — чтение с
// OffsetsForTimes(since)).
//
// Повторяются только завершённые доставки (PROCESSED): незавершённые шина
// доставит сама после запуска приложения, а отказавшие — в очереди
// неразобранных и повторяются оттуда. Момент подтверждения
// (bus_deliveries.finished_at) позже записи в хранилище подписчика,
// поэтому событие, подтверждённое раньше since, — уже в копии; событие,
// подтверждённое позже, — повторяется (часть из них тоже в копии:
// обработчик обязан быть идемпотентным, как и при обычной повторной
// доставке).
//
// Порядок событий при повторе не сохраняется — обработка идёт workers
// параллельными обработчиками: повтор нужен хранилищу, которому порядок
// безразличен (ReplacingMergeTree ClickHouse). Ошибка обработчика
// прерывает повтор; повтор после устранения причины безопасен.
//
// Доставки читает рабочая роль (служебная таблица платформы, как в
// Publish), события — роль публикатора outbox (outbox.ReadPublished).
func Replay(ctx context.Context, pool *pg.Pool, table outbox.Table, consumer string, since time.Time,
	workers int, handle msgbus.Handler) (ReplayStats, error) {
	var stats ReplayStats
	if handle == nil || consumer == "" {
		return stats, errors.New("msgbus: повтор без подписчика")
	}
	if workers <= 0 {
		workers = 1
	}
	var ids []uuid.UUID
	err := pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT event_id FROM platform.bus_deliveries
			WHERE consumer = $1 AND status = $2 AND finished_at >= $3
			ORDER BY delivery_seq`, consumer, statusProcessed, since)
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	if err != nil {
		return stats, fmt.Errorf("msgbus: доставки %s для повтора: %w", consumer, err)
	}
	stats.Delivered = len(ids)

	var replayed atomic.Int64
	for start := 0; start < len(ids); start += ReplayBatch {
		batch := ids[start:min(start+ReplayBatch, len(ids))]
		msgs, err := outbox.ReadPublished(ctx, pool, table, batch)
		if err != nil {
			return stats, err
		}
		stats.Missing += len(batch) - len(msgs)
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(workers)
		for _, m := range msgs {
			e := newDeliveryArgs(consumer, m).event()
			g.Go(func() error {
				if err := handle(gctx, e); err != nil {
					return fmt.Errorf("msgbus: повтор события %s: %w", e.ID, err)
				}
				replayed.Add(1)
				return nil
			})
		}
		err = g.Wait()
		stats.Replayed = int(replayed.Load())
		if err != nil {
			return stats, err
		}
	}
	return stats, nil
}
