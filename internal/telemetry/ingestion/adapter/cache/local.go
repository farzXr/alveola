package cache

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"alveola/internal/telemetry/ingestion/app/validate"
)

// Процессный уровень кэша разрешения (10b/04, LocalCache; G4-22, R2.5.3).
const (
	// LocalTTL — срок записи процессного уровня.
	LocalTTL = 5 * time.Second
	// LocalMaxEntries — предел записей: без него карта растёт по числу
	// разных device_id, включая неизвестные из потока сломанной прошивки.
	LocalMaxEntries = 50_000
)

type localEntry struct {
	res        validate.Resolution
	generation int64
	tomb       bool
	expiresAt  time.Time
}

// Local — процессный уровень кэша разрешения. Вытеснение при пределе —
// сначала истёкшие записи, затем произвольные (порядок обхода карты), а
// не LRU 10b/04: при сроке 5 с разница несущественна, а зависимость не
// нужна. Номер привязки действует, как в Redis: запись с номером меньше
// сохранённого (в том числе маркера инвалидации) не принимается.
type Local struct {
	mu      sync.Mutex
	entries map[uuid.UUID]localEntry
	ttl     time.Duration
	max     int
	now     func() time.Time
}

// NewLocal — процессный уровень со сроком ttl и пределом max записей.
func NewLocal(ttl time.Duration, maxEntries int) *Local {
	return &Local{entries: make(map[uuid.UUID]localEntry), ttl: ttl, max: maxEntries, now: time.Now}
}

// Get — запись устройства; маркер и истёкшая запись — промах.
func (l *Local) Get(id uuid.UUID) (validate.Resolution, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[id]
	if !ok || e.tomb || !l.now().Before(e.expiresAt) {
		return validate.Resolution{}, false
	}
	return e.res, true
}

// Put — запись разрешения на min(ttl, срок владельца данных). false —
// отвергнута номером привязки.
func (l *Local) Put(id uuid.UUID, res validate.Resolution) bool {
	ttl := l.ttl
	if res.CacheTTL > 0 {
		ttl = min(ttl, res.CacheTTL)
	}
	return l.store(id, localEntry{res: res, generation: res.BindingGeneration, expiresAt: l.now().Add(ttl)})
}

// Invalidate заменяет запись маркером с номером generation на
// TombstoneTTL: результат, прочитанный до смены привязки и записанный
// после события, отвергается.
func (l *Local) Invalidate(id uuid.UUID, generation int64) bool {
	return l.store(id, localEntry{generation: generation, tomb: true, expiresAt: l.now().Add(TombstoneTTL)})
}

func (l *Local) store(id uuid.UUID, e localEntry) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if old, ok := l.entries[id]; ok && now.Before(old.expiresAt) && e.generation < old.generation {
		return false
	}
	if _, ok := l.entries[id]; !ok && len(l.entries) >= l.max {
		l.evict(now)
	}
	l.entries[id] = e
	return true
}

// evict освобождает место: истёкшие записи, при их отсутствии — десятая
// часть предела.
func (l *Local) evict(now time.Time) {
	for id, e := range l.entries {
		if !now.Before(e.expiresAt) {
			delete(l.entries, id)
		}
	}
	for id := range l.entries {
		if len(l.entries) < l.max-l.max/10 {
			return
		}
		delete(l.entries, id)
	}
}

// Len — число записей (для теста предела).
func (l *Local) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

// Tiered — кэш разрешения из двух уровней (10b/04, TieredCache):
// процессный (Local, 5 с) перед общим (Resolutions, Redis). Реализует
// validate.Cache и validate.BatchCache.
//
// Инвалидация уровней разделена между подписчиками device.binding.changed:
// общий уровень сбрасывает потребитель группы (bus.Bindings, одна реплика
// на событие), процессный — широковещательная подписка
// (bus.LocalBindings, каждая реплика).
type Tiered struct {
	l1 *Local
	l2 *Resolutions
}

var (
	_ validate.Cache      = (*Tiered)(nil)
	_ validate.BatchCache = (*Tiered)(nil)
)

// NewTiered — кэш из процессного уровня l1 и общего l2.
func NewTiered(l1 *Local, l2 *Resolutions) *Tiered { return &Tiered{l1: l1, l2: l2} }

// Get — процессный уровень, при промахе — общий; найденное в общем
// переносится в процессный.
func (t *Tiered) Get(ctx context.Context, id uuid.UUID) (validate.Resolution, bool, error) {
	if res, ok := t.l1.Get(id); ok {
		return res, true, nil
	}
	res, ok, err := t.l2.Get(ctx, id)
	if err != nil || !ok {
		return res, ok, err
	}
	t.l1.Put(id, res)
	return res, true, nil
}

// GetMany — Get нескольких устройств: промахи процессного уровня читаются
// из Redis одним конвейером команд.
func (t *Tiered) GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]validate.Resolution, error) {
	out := make(map[uuid.UUID]validate.Resolution, len(ids))
	rest := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if res, ok := t.l1.Get(id); ok {
			out[id] = res
		} else {
			rest = append(rest, id)
		}
	}
	if len(rest) == 0 {
		return out, nil
	}
	found, err := t.l2.GetMany(ctx, rest)
	if err != nil {
		return out, err
	}
	for id, res := range found {
		t.l1.Put(id, res)
		out[id] = res
	}
	return out, nil
}

// Put — запись в общий уровень, затем в процессный. Отвергнутая общим
// уровнем запись в процессный не попадает; при недоступном Redis
// процессный уровень всё же записывается: номер привязки защищает его
// так же.
func (t *Tiered) Put(ctx context.Context, id uuid.UUID, res validate.Resolution) (bool, error) {
	ok, err := t.l2.Put(ctx, id, res)
	if err != nil || ok {
		t.l1.Put(id, res)
	}
	return ok, err
}

// GetMany — записи нескольких устройств одним конвейером команд Redis;
// маркеры, отсутствующие записи и записи другого формата — промах.
func (r *Resolutions) GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]validate.Resolution, error) {
	cmds := make([]*redis.MapStringStringCmd, len(ids))
	_, err := r.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for i, id := range ids {
			cmds[i] = p.HGetAll(ctx, resolutionKey(id))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]validate.Resolution, len(ids))
	for i, c := range cmds {
		h := c.Val()
		if len(h) == 0 || h["tomb"] == "1" {
			continue
		}
		if res, err := decode(h); err == nil {
			out[ids[i]] = res
		}
	}
	return out, nil
}
