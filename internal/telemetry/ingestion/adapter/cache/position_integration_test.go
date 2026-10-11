//go:build integration

package cache

import (
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func exported(t *testing.T, reader *sdkmetric.ManualReader) (int64, bool) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == PositionMetric {
				sum, ok := m.Data.(metricdata.Sum[int64])
				require.True(t, ok)
				if len(sum.DataPoints) == 0 {
					return 0, false
				}
				return sum.DataPoints[0].Value, true
			}
		}
	}
	return 0, false
}

// Позиция общая для экземпляров (Redis) и переживает перезапуск
// экземпляра: новый экземпляр отдаёт то же значение, а не ноль —
// перезапуск реплики не выглядит потерей показаний.
func TestPosition_SharedAndSurvivesRestart(t *testing.T) {
	t.Parallel()
	rdb := newRedis(t)
	readerA, readerB := sdkmetric.NewManualReader(), sdkmetric.NewManualReader()
	a, err := NewPosition(rdb, sdkmetric.NewMeterProvider(sdkmetric.WithReader(readerA)), nil)
	require.NoError(t, err)
	for range 5 {
		a.Advance(t.Context())
	}
	v, ok := exported(t, readerA)
	require.True(t, ok)
	assert.Equal(t, int64(5), v)

	// «Перезапущенный» экземпляр — новый процесс с тем же Redis.
	b, err := NewPosition(rdb, sdkmetric.NewMeterProvider(sdkmetric.WithReader(readerB)), nil)
	require.NoError(t, err)
	b.Advance(t.Context())
	v, ok = exported(t, readerB)
	require.True(t, ok)
	assert.Equal(t, int64(6), v, "позиция кластера, а не процесса")
	v, _ = exported(t, readerA)
	assert.Equal(t, int64(6), v, "оба экземпляра отдают одно значение")
}

// Redis недоступен: продвижение не останавливает приём, а опрос
// пропускает точку, а не отдаёт ноль (ноль выглядел бы сбросом счётчика).
func TestPosition_RedisDown(t *testing.T) {
	t.Parallel()
	down := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 200 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { assert.NoError(t, down.Close()) })
	reader := sdkmetric.NewManualReader()
	p, err := NewPosition(down, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), nil)
	require.NoError(t, err)
	p.Advance(t.Context())
	_, ok := exported(t, reader)
	assert.False(t, ok, "нет значения — нет точки")
}
