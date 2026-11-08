package liveness

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"go.opentelemetry.io/otel/metric"

	"alveola/internal/device/runtime/domain"
	"alveola/internal/platform/clock"
)

// ErrStaleFence — ограждающий номер обхода меньше виденного хранилищем по
// шарду (10h/05, fencingRule): шард уже обходит владелец более новой
// перебалансировки.
var ErrStaleFence = errors.New("runtime: шард передан другой реплике")

// Сроки координатора (10h/05).
const (
	// LeaseTTL — срок аренды участника: три периода обхода. Реплика,
	// пропустившая три обновления подряд, выбывает из состава остальных.
	LeaseTTL = 3 * domain.SweepInterval
	// HandoverGrace — сколько реплика продолжает обходить отданные шарды
	// после перебалансировки (gracePeriod).
	HandoverGrace = 10 * time.Second
)

// Membership — состав участников обхода и номер перебалансировки, при
// котором он прочитан.
type Membership struct {
	Epoch   int64
	Members []string
}

// LeaseStore — членство реплик обхода (исходящий порт; реализация —
// internal/device/runtime/adapter/cache.RedisLease; 10h/05, LeaseStore).
type LeaseStore interface {
	// Renew продлевает аренду узла до now + ttl, снимает истёкших
	// участников и возвращает состав с номером: номер растёт при любой
	// смене состава.
	Renew(ctx context.Context, node string, now time.Time, ttl time.Duration) (Membership, error)
	// Leave выводит узел из состава (остановка процесса).
	Leave(ctx context.Context, node string, now time.Time) error
}

// Coordinator — распределение шардов индекса обхода между репликами
// (10h/05, PartitionCoordinator): детерминированно по отсортированному
// составу, без выбора лидера, — шард s у участника с индексом
// s mod len(состав).
//
// Координатор экономит работу, а не обеспечивает правильность (whyNeeded):
// отбор просроченных атомарен в хранилище. Поэтому отказ координатора не
// останавливает обход: без прочитанного состава реплика обходит все шарды
// без ограждающего номера.
//
// Решение реализации, льготный период (gracePeriod). Описание L4 называет
// его паузой перед первым обходом новых шардов, а цель — «шард обходится
// дважды, а не ни разу». Пауза у нового владельца даёт обратное: 10 с
// шард не обходит никто. Здесь новый владелец обходит шард сразу, а
// прежний продолжает обходить отданный шард ещё HandoverGrace. Двойной
// обход безвреден: отбор атомарен, а у обоих один номер.
//
// Решение реализации, номер. Ограждающий номер — номер перебалансировки
// хранилища (растёт при смене состава), а не счётчик, который
// увеличивает каждая реплика: иначе две реплики с одним составом получили
// бы разные номера и отклоняли бы обходы друг друга.
type Coordinator struct {
	lease  LeaseStore
	node   string
	clock  clock.Clock
	logger *slog.Logger

	mu        sync.Mutex
	known     bool
	epoch     int64
	owned     []int
	releasing map[int]time.Time
	lost      map[int]bool
}

// NewCoordinator возвращает координатор узла node (имя пода).
func NewCoordinator(lease LeaseStore, node string, clk clock.Clock, logger *slog.Logger) *Coordinator {
	if logger == nil {
		logger = slog.Default()
	}
	return &Coordinator{lease: lease, node: node, clock: clk, logger: logger, releasing: map[int]time.Time{}}
}

// Assign — шарды участника node при составе members (assignment).
// Участника нет в составе — шардов нет.
func Assign(members []string, node string) []int {
	sorted := slices.Clone(members)
	slices.Sort(sorted)
	i := slices.Index(sorted, node)
	if i < 0 {
		return nil
	}
	var out []int
	for s := range domain.ShardCount {
		if s%len(sorted) == i {
			out = append(out, s)
		}
	}
	return out
}

// Refresh продлевает аренду и пересчитывает свои шарды. Отказ хранилища
// оставляет прежнее распределение: следующий шаг обхода повторит.
func (c *Coordinator) Refresh(ctx context.Context) error {
	now := c.clock.Now()
	m, err := c.lease.Renew(ctx, c.node, now, LeaseTTL)
	if err != nil {
		return err
	}
	owned := Assign(m.Members, c.node)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.known && m.Epoch != c.epoch {
		for _, s := range c.owned {
			if !slices.Contains(owned, s) {
				c.releasing[s] = now.Add(HandoverGrace)
			}
		}
		c.logger.InfoContext(ctx, "runtime: шарды обхода перераспределены",
			"node", c.node, "epoch", m.Epoch, "members", len(m.Members), "shards", len(owned))
	}
	for s, until := range c.releasing {
		if !now.Before(until) || slices.Contains(owned, s) {
			delete(c.releasing, s)
		}
	}
	c.known, c.epoch, c.owned, c.lost = true, m.Epoch, owned, nil
	return nil
}

// Shards — шарды для обхода сейчас и ограждающий номер. До первого
// прочитанного состава — все шарды и номер 0 (без проверки).
func (c *Coordinator) Shards() ([]int, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.known {
		all := make([]int, domain.ShardCount)
		for i := range all {
			all[i] = i
		}
		return all, 0
	}
	now := c.clock.Now()
	out := make([]int, 0, len(c.owned)+len(c.releasing))
	for _, s := range c.owned {
		if !c.lost[s] {
			out = append(out, s)
		}
	}
	for s, until := range c.releasing {
		if now.Before(until) && !c.lost[s] {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out, c.epoch
}

// Lost — хранилище отклонило обход шарда с текущим номером: шард
// снимается до следующего Refresh, который прочитает новый состав.
func (c *Coordinator) Lost(shard int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lost == nil {
		c.lost = map[int]bool{}
	}
	c.lost[shard] = true
}

// Leave выводит узел из состава при остановке: остальные реплики забирают
// его шарды на следующем шаге, не дожидаясь истечения аренды.
func (c *Coordinator) Leave(ctx context.Context) error {
	return c.lease.Leave(ctx, c.node, c.clock.Now())
}

// OwnedMetric — число шардов, которые реплика обходит сейчас.
const OwnedMetric = "alveola_runtime_sweep_shards"

// WithMetrics регистрирует наблюдаемую величину OwnedMetric.
func (c *Coordinator) WithMetrics(mp metric.MeterProvider) error {
	_, err := mp.Meter("alveola/internal/device/runtime").Int64ObservableGauge(OwnedMetric,
		metric.WithDescription("Шарды индекса присутствия, которые обходит эта реплика"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			shards, _ := c.Shards()
			o.Observe(int64(len(shards)))
			return nil
		}))
	return err
}
