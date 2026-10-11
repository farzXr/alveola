//go:build integration

package cache

import (
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

func newRedis(t *testing.T) redis.UniversalClient {
	t.Helper()
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	return rdb
}

// Первое сообщение неизвестного устройства открывает окно на час,
// повторы внутри окна подавляются; окно у каждого устройства своё.
func TestUnknownDevices_OncePerWindow(t *testing.T) {
	t.Parallel()
	rdb := newRedis(t)
	u := NewUnknownDevices(rdb, nil)
	ctx := t.Context()
	a, b := uuid.New(), uuid.New()

	assert.True(t, u.First(ctx, a), "первое сообщение — в очередь")
	assert.False(t, u.First(ctx, a), "повтор в окне — подавлен")
	assert.True(t, u.First(ctx, b), "у другого устройства своё окно")

	ttl, err := rdb.TTL(ctx, unknownKey(a)).Result()
	require.NoError(t, err)
	assert.InDelta(t, UnknownWindow.Seconds(), ttl.Seconds(), 5, "окно — час")

	// Окно истекло — следующее сообщение снова попадает в очередь.
	require.NoError(t, rdb.Del(ctx, unknownKey(a)).Err())
	assert.True(t, u.First(ctx, a))
}

// Отказ Redis не подавляет: сообщение уходит в очередь (лишняя запись
// безвредна, потеря сведений — нет).
func TestUnknownDevices_RedisDown(t *testing.T) {
	t.Parallel()
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 200 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	u := NewUnknownDevices(rdb, nil)
	id := uuid.New()
	assert.True(t, u.First(t.Context(), id))
	assert.True(t, u.First(t.Context(), id))
}
