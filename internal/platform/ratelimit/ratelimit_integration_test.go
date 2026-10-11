//go:build integration

package ratelimit

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

var t0 = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

func newLimiter(t *testing.T) (*Limiter, *clock.Fake, redis.UniversalClient) {
	t.Helper()
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	clk := clock.NewFake(t0)
	return New(rdb, clk), clk, rdb
}

// Фиксированное окно без блокировки: Max попыток в окне разрешены, со
// следующей — отказ до конца окна (Retry-After — сколько осталось); с
// концом окна счёт заново.
func TestTake_Window(t *testing.T) {
	t.Parallel()
	l, clk, _ := newLimiter(t)
	k := Key{Name: "test:window", Limit: Limit{Max: 3, Window: time.Minute}}
	for i := range 3 {
		d, err := l.Take(t.Context(), k)
		require.NoError(t, err)
		require.True(t, d.Allowed, i)
		assert.Equal(t, 2-i, d.Remaining)
		assert.Equal(t, 3, d.Limit)
		assert.Equal(t, t0.Add(time.Minute), d.ResetAt, "окно — от первой попытки")
	}
	clk.Advance(20 * time.Second)
	d, err := l.Take(t.Context(), k)
	require.NoError(t, err)
	assert.False(t, d.Allowed)
	assert.Equal(t, 40*time.Second, d.RetryAfter)
	assert.Equal(t, "test:window", d.Exceeded)
	assert.Zero(t, d.Remaining)

	clk.Advance(40 * time.Second)
	d, err = l.Take(t.Context(), k)
	require.NoError(t, err)
	assert.True(t, d.Allowed, "окно истекло")
	assert.Equal(t, 2, d.Remaining)
}

// Блокировка по времени (FR-14a): попытка, которой счётчик достиг
// предела, разрешена; следующие — отказ на всё время блокировки от неё,
// попытки во время блокировки её не продлевают; по истечении — новый
// счёт.
func TestTake_Lockout(t *testing.T) {
	t.Parallel()
	l, clk, _ := newLimiter(t)
	k := Key{Name: "test:lockout", Limit: Limit{Max: 5, Window: 15 * time.Minute, Lockout: 15 * time.Minute}}
	for i := range 5 {
		clk.Advance(time.Minute)
		d, err := l.Take(t.Context(), k)
		require.NoError(t, err)
		require.True(t, d.Allowed, "попытка %d", i+1)
	}
	lockedAt := clk.Now()
	for range 3 {
		clk.Advance(4 * time.Minute)
		d, err := l.Take(t.Context(), k)
		require.NoError(t, err)
		require.False(t, d.Allowed, "шестая и следующие — отказ")
		assert.Equal(t, lockedAt.Add(15*time.Minute), d.ResetAt, "попытки во время блокировки её не продлевают")
	}
	clk.Set(lockedAt.Add(15 * time.Minute))
	d, err := l.Take(t.Context(), k)
	require.NoError(t, err)
	assert.True(t, d.Allowed, "блокировка снята по времени")
	assert.Equal(t, 4, d.Remaining, "счёт заново")
}

// Несколько ключей — одна операция: отказ по одному ключу не учитывает
// попытку ни в одном; разрешённая попытка учитывается во всех, а
// заголовки — по самому строгому.
func TestTake_MultiKeyAtomic(t *testing.T) {
	t.Parallel()
	l, _, rdb := newLimiter(t)
	strict := Key{Name: "test:strict", Limit: Limit{Max: 1, Window: time.Hour}}
	loose := Key{Name: "test:loose", Limit: Limit{Max: 10, Window: time.Hour}}
	d, err := l.Take(t.Context(), loose, strict)
	require.NoError(t, err)
	require.True(t, d.Allowed)
	assert.Equal(t, 1, d.Limit, "заголовки — по самому строгому ключу")
	assert.Zero(t, d.Remaining)

	d, err = l.Take(t.Context(), loose, strict)
	require.NoError(t, err)
	assert.False(t, d.Allowed)
	assert.Equal(t, "test:strict", d.Exceeded)
	count, err := rdb.HGet(t.Context(), prefix+"test:loose", "count").Int()
	require.NoError(t, err)
	assert.Equal(t, 1, count, "отклонённая попытка не учтена и в разрешающем ключе")

	require.NoError(t, l.Reset(t.Context(), "test:strict"))
	d, err = l.Take(t.Context(), loose, strict)
	require.NoError(t, err)
	assert.True(t, d.Allowed, "после сброса — снова разрешено")
}

// Параллельные попытки: счёт атомарен — из двадцати одновременных
// разрешены ровно Max (10f/07: «прочитать, увеличить, записать» отстаёт
// на число параллельных попыток).
func TestTake_Concurrent(t *testing.T) {
	t.Parallel()
	l, _, _ := newLimiter(t)
	k := Key{Name: "test:concurrent", Limit: Limit{Max: 5, Window: time.Hour, Lockout: time.Hour}}
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		allowed int
	)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := l.Take(context.Background(), k)
			assert.NoError(t, err)
			if d.Allowed {
				mu.Lock()
				allowed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, 5, allowed)
}

func TestTake_InvalidInput(t *testing.T) {
	t.Parallel()
	l, _, _ := newLimiter(t)
	_, err := l.Take(t.Context())
	require.ErrorIs(t, err, ErrNoKeys)
	_, err = l.Take(t.Context(), Key{Name: "x", Limit: Limit{Max: 0, Window: time.Second}})
	require.ErrorContains(t, err, "неверный предел")
	require.NoError(t, l.Reset(t.Context()))
}
