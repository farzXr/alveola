package cache

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/telemetry/ingestion/app/validate"
)

// clock — управляемое время процессного уровня.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestLocal(ttl time.Duration, maxEntries int) (*Local, *clock) {
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	l := NewLocal(ttl, maxEntries)
	l.now = c.now
	return l, c
}

func res(gen int64, ttl time.Duration) validate.Resolution {
	return validate.Resolution{Valid: true, TenantID: uuid.New(), BindingGeneration: gen, CacheTTL: ttl}
}

// Срок — меньший из своего и срока владельца данных.
func TestLocal_TTL(t *testing.T) {
	t.Parallel()
	l, c := newTestLocal(5*time.Second, 10)
	long, short := uuid.New(), uuid.New()
	require.True(t, l.Put(long, res(1, time.Minute)))
	require.True(t, l.Put(short, res(1, 2*time.Second)))

	got, ok := l.Get(long)
	require.True(t, ok)
	assert.Equal(t, int64(1), got.BindingGeneration)

	c.t = c.t.Add(2 * time.Second)
	_, ok = l.Get(short)
	assert.False(t, ok, "срок владельца данных")
	_, ok = l.Get(long)
	assert.True(t, ok)

	c.t = c.t.Add(3 * time.Second)
	_, ok = l.Get(long)
	assert.False(t, ok, "срок процессного уровня")
}

// Маркер инвалидации — промах и отказ записи со старым номером привязки;
// запись с новым номером проходит.
func TestLocal_InvalidateGeneration(t *testing.T) {
	t.Parallel()
	l, c := newTestLocal(5*time.Second, 10)
	id := uuid.New()
	require.True(t, l.Put(id, res(3, 0)))
	assert.False(t, l.Put(id, res(2, 0)), "запись старше сохранённой")

	require.True(t, l.Invalidate(id, 4))
	_, ok := l.Get(id)
	assert.False(t, ok, "маркер — промах")
	assert.False(t, l.Put(id, res(3, 0)), "результат до смены привязки")
	assert.True(t, l.Put(id, res(4, 0)), "результат после смены привязки")

	// Истёкший маркер старый номер уже не держит.
	require.True(t, l.Invalidate(id, 9))
	c.t = c.t.Add(TombstoneTTL)
	assert.True(t, l.Put(id, res(1, 0)))
}

// Предел записей: сначала уходят истёкшие, затем десятая часть предела.
func TestLocal_Bound(t *testing.T) {
	t.Parallel()
	l, c := newTestLocal(5*time.Second, 100)
	for range 100 {
		require.True(t, l.Put(uuid.New(), res(1, 0)))
	}
	assert.Equal(t, 100, l.Len())

	require.True(t, l.Put(uuid.New(), res(1, 0)))
	assert.LessOrEqual(t, l.Len(), 91, "вытеснение до 90 % предела")

	c.t = c.t.Add(5 * time.Second)
	fresh := uuid.New()
	for l.Len() < 100 {
		require.True(t, l.Put(uuid.New(), res(1, time.Hour)))
	}
	require.True(t, l.Put(fresh, res(1, 0)))
	_, ok := l.Get(fresh)
	assert.True(t, ok)
	assert.LessOrEqual(t, l.Len(), 100)
}
