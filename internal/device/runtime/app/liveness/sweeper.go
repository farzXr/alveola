package liveness

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/device/runtime/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
)

// claimBatch — устройств за одну операцию отбора шарда (10h/04,
// sweepAlgorithm).
const claimBatch = 500

// Sweeper — обход индекса (10h/04, Timeout Sweeper) и засев индекса из
// реестра (10h/03, seedRule).
//
// Шарды распределяет координатор (10h/05, R2.5.4): без него каждая реплика
// обходит все шарды. Правильность обеспечивает атомарность отбора в
// хранилище, а не координатор: две реплики, отобравшие одно устройство,
// получат переход ровно одна (TestSweep_ConcurrentClaimsOnce).
type Sweeper struct {
	store     Store
	producer  Producer
	pool      *pg.Pool
	lister    BoundLister
	clock     clock.Clock
	interval  time.Duration
	logger    *slog.Logger
	afterSeed func(context.Context) error
	detection metric.Float64Histogram
	coord     *Coordinator
}

// WithCoordinator — обход только своих шардов (10h/05).
func (s *Sweeper) WithCoordinator(c *Coordinator) *Sweeper {
	s.coord = c
	return s
}

// DetectionMetric — задержка обнаружения потери связи (R1.7.3): от
// последнего признака живости до фиксации перехода в «нет связи» обходом
// (07-slo-catalog.md, раздел 9: P95 ≤ 90 с, NFR-PERF-3; оповещение
// AL-OFFLINE-DETECT, плейбук 13-runbook.md, 4.32).
const DetectionMetric = "alveola_runtime_offline_detection"

// detectionBuckets — плотные корзины у порога: обнаружение складывается из
// порога ожидания (85 с) и периода обхода (5 с), и оценка P95 у нормы 90 с
// бессодержательна при широкой корзине (как у сквозных задержек, R0.3.8).
var detectionBuckets = []float64{60, 80, 85, 86, 87, 88, 89, 90, 91, 92, 95, 100, 120, 180, 300}

// WithMetrics подключает гистограмму задержки обнаружения и возвращает
// обход.
func (s *Sweeper) WithMetrics(mp metric.MeterProvider) (*Sweeper, error) {
	h, err := mp.Meter("alveola/internal/device/runtime").Float64Histogram(DetectionMetric,
		metric.WithUnit("s"),
		metric.WithDescription("Задержка обнаружения потери связи: от последнего признака живости до перехода в «нет связи»"),
		metric.WithExplicitBucketBoundaries(detectionBuckets...))
	if err != nil {
		return nil, err
	}
	s.detection = h
	return s, nil
}

// OnSeed — действие после засева индекса (до запуска обхода): засев
// отметок недоставленных команд (R1.2.3, commands.RestoreMarks) — они
// живут в том же хранилище и утрачиваются вместе с ним.
func (s *Sweeper) OnSeed(f func(context.Context) error) { s.afterSeed = f }

// NewSweeper возвращает обход. pool и lister — засев индекса из реестра
// под ролью alveola_liveness_seeder (И-8).
func NewSweeper(store Store, producer Producer, pool *pg.Pool, lister BoundLister, clk clock.Clock, logger *slog.Logger) *Sweeper {
	if logger == nil {
		logger = slog.Default()
	}
	return &Sweeper{store: store, producer: producer, pool: pool, lister: lister, clock: clk,
		interval: domain.SweepInterval, logger: logger}
}

// Run обходит индекс каждые 5 с до отмены ctx. Отказ хранилища или базы
// не останавливает приложение: обход повторяется на следующем шаге, а в
// журнал пишется ошибка.
func (s *Sweeper) Run(ctx context.Context) error {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		if _, err := s.SweepOnce(ctx); err != nil && ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "runtime: обход индекса присутствия", "err", err)
		}
		select {
		case <-ctx.Done():
			s.leave(ctx)
			return nil
		case <-ticker.C:
		}
	}
}

// leave выводит реплику из состава при остановке: ctx уже отменён, выход
// идёт под своим сроком.
func (s *Sweeper) leave(parent context.Context) {
	if s.coord == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 2*time.Second)
	defer cancel()
	if err := s.coord.Leave(ctx); err != nil {
		s.logger.WarnContext(ctx, "runtime: выход из состава обхода", "err", err)
	}
}

// shards — шарды этого шага и ограждающий номер.
func (s *Sweeper) shards(ctx context.Context) ([]int, int64) {
	if s.coord == nil {
		all := make([]int, domain.ShardCount)
		for i := range all {
			all[i] = i
		}
		return all, 0
	}
	if err := s.coord.Refresh(ctx); err != nil && ctx.Err() == nil {
		s.logger.WarnContext(ctx, "runtime: состав обхода не прочитан, шарды прежние", "err", err)
	}
	return s.coord.Shards()
}

// SweepOnce — один обход: засев при утрате хранилища (отметки засева
// нет), затем отбор просроченных устройств всех шардов и публикация
// переходов. Возвращает число опубликованных переходов.
func (s *Sweeper) SweepOnce(ctx context.Context) (int, error) {
	seeded, err := s.store.Seeded(ctx)
	if err != nil {
		return 0, fmt.Errorf("runtime: отметка засева: %w", err)
	}
	if !seeded {
		if _, err := s.Seed(ctx); err != nil {
			return 0, err
		}
	}
	shards, fence := s.shards(ctx)
	now := s.clock.Now()
	published := 0
	var errs []error
	for _, shard := range shards {
		claimed, err := s.store.ClaimExpired(ctx, shard, now, claimBatch, fence)
		if errors.Is(err, ErrStaleFence) {
			s.coord.Lost(shard)
			s.logger.InfoContext(ctx, "runtime: шард обходит другая реплика", "shard", shard, "fence", fence)
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("шард %d: %w", shard, err))
			continue
		}
		for _, t := range claimed {
			if err := s.producer.Publish(ctx, t); err != nil {
				// Событие не записано — переход возвращается в индекс, и
				// следующий обход повторит его: тревога о потере связи не
				// теряется из-за кратковременного отказа базы.
				errs = append(errs, fmt.Errorf("устройство %s: %w", t.Ref.DeviceID, err))
				if rqErr := s.store.Requeue(ctx, t); rqErr != nil {
					errs = append(errs, fmt.Errorf("возврат %s: %w", t.Ref.DeviceID, rqErr))
				}
				continue
			}
			published++
			// Задержка обнаружения — только у потери признака живости:
			// невозврат после штатного отключения (срок — окно обслуживания,
			// R1.2.5) — не обнаружение, а устройство, засеянное из реестра и
			// ни разу не отметившееся, признака живости не имеет.
			if s.detection != nil && t.Reason == domain.ReasonHeartbeatTimeout && t.LastSeenAt.Unix() > 0 {
				s.detection.Record(ctx, t.ChangedAt.Sub(t.LastSeenAt).Seconds())
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return published, fmt.Errorf("runtime: обход: %w", err)
	}
	return published, nil
}

// Seed засевает индекс привязанными устройствами реестра со сроком
// «сейчас плюс порог» (льготный период: живые устройства успевают
// отметиться, засев сам не порождает тревог по всему парку) и отмечает
// засев. Возвращает число новых записей.
func (s *Sweeper) Seed(ctx context.Context) (int, error) {
	var refs []domain.DeviceRef
	// И-8 tenant-isolation.md: засев индекса обхода — привязанные
	// устройства всех организаций, четыре колонки.
	err := s.pool.InSystemTx(ctx, pg.RoleLivenessSeeder, func(tx pgx.Tx) (err error) {
		refs, err = s.lister.ListBound(ctx, tx)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("runtime: привязанные устройства для засева: %w", err)
	}
	n, err := s.store.Seed(ctx, refs, s.clock.Now().Add(domain.HeartbeatTimeout))
	if err != nil {
		return 0, fmt.Errorf("runtime: засев индекса: %w", err)
	}
	if s.afterSeed != nil {
		if err := s.afterSeed(ctx); err != nil {
			return 0, err
		}
	}
	if err := s.store.MarkSeeded(ctx); err != nil {
		return 0, fmt.Errorf("runtime: отметка засева: %w", err)
	}
	s.logger.InfoContext(ctx, "runtime: индекс присутствия засеян", "bound", len(refs), "new", n)
	return n, nil
}
