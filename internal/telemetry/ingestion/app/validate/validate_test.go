package validate_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	devicemocks "alveola/internal/device/identity/port/mocks"
	"alveola/internal/telemetry/ingestion/app/validate"
)

// mapCache — кэш в памяти без чтения пачкой; batchCache — с ним.
type mapCache struct {
	mu      sync.Mutex
	entries map[uuid.UUID]validate.Resolution
	many    int
}

func newMapCache() *mapCache { return &mapCache{entries: map[uuid.UUID]validate.Resolution{}} }

func (c *mapCache) Get(_ context.Context, id uuid.UUID) (validate.Resolution, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.entries[id]
	return r, ok, nil
}

func (c *mapCache) Put(_ context.Context, id uuid.UUID, r validate.Resolution) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[id] = r
	return true, nil
}

type batchCache struct{ *mapCache }

func (c batchCache) GetMany(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]validate.Resolution, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.many++
	out := map[uuid.UUID]validate.Resolution{}
	for _, id := range ids {
		if r, ok := c.entries[id]; ok {
			out[id] = r
		}
	}
	return out, nil
}

func resolved(req deviceport.ResolveDevicesRequest) deviceport.ResolveDevicesResponse {
	out := deviceport.ResolveDevicesResponse{}
	for range req.Devices {
		out.Results = append(out.Results, deviceport.ResolveDeviceResponse{Valid: true, TenantID: uuid.New(),
			BindingGeneration: 1, CacheTTLSeconds: 60})
	}
	return out
}

// Промахи выборки — одним вызовом ResolveDevices без повторов и без уже
// закэшированных; Validate после этого реестр не вызывает.
func TestPrefetch_ResolvesMissesOnce(t *testing.T) {
	t.Parallel()
	for name, wrap := range map[string]func(*mapCache) validate.Cache{
		"Get":     func(c *mapCache) validate.Cache { return c },
		"GetMany": func(c *mapCache) validate.Cache { return batchCache{c} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			registry := devicemocks.NewDeviceRegistry(t)
			c := newMapCache()
			cached, a, b := uuid.New(), uuid.New(), uuid.New()
			c.entries[cached] = validate.Resolution{Valid: true, BindingGeneration: 1}
			registry.EXPECT().ResolveDevices(mock.Anything, mock.MatchedBy(func(r deviceport.ResolveDevicesRequest) bool {
				return assert.Equal(t, []deviceport.ResolveDeviceRequest{{DeviceID: a}, {DeviceID: b}}, r.Devices)
			})).RunAndReturn(func(_ context.Context, r deviceport.ResolveDevicesRequest) (deviceport.ResolveDevicesResponse, error) {
				return resolved(r), nil
			}).Once()

			v, err := validate.New(registry, validate.Options{Cache: wrap(c)})
			require.NoError(t, err)
			v.Prefetch(t.Context(), []uuid.UUID{a, cached, a, uuid.Nil, b, b})
			for _, id := range []uuid.UUID{a, b, cached} {
				res, err := v.Validate(t.Context(), id)
				require.NoError(t, err)
				assert.True(t, res.Valid)
			}
			if name == "GetMany" {
				assert.Equal(t, 1, c.many, "одно чтение кэша на выборку")
			}
		})
	}
}

// Больше MaxResolveDevices промахов — несколько вызовов по пределу.
func TestPrefetch_Chunks(t *testing.T) {
	t.Parallel()
	registry := devicemocks.NewDeviceRegistry(t)
	var sizes []int
	registry.EXPECT().ResolveDevices(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, r deviceport.ResolveDevicesRequest) (deviceport.ResolveDevicesResponse, error) {
			sizes = append(sizes, len(r.Devices))
			return resolved(r), nil
		})
	v, err := validate.New(registry, validate.Options{Cache: newMapCache()})
	require.NoError(t, err)
	ids := make([]uuid.UUID, deviceport.MaxResolveDevices+5)
	for i := range ids {
		ids[i] = uuid.New()
	}
	v.Prefetch(t.Context(), ids)
	assert.Equal(t, []int{deviceport.MaxResolveDevices, 5}, sizes)
}

// Отказ реестра и ответ не того размера в кэш ничего не пишут: разрешение
// остаётся за Validate по одному. Без кэша и для одного сообщения
// Prefetch реестр не вызывает.
func TestPrefetch_FailuresAndNoop(t *testing.T) {
	t.Parallel()
	registry := devicemocks.NewDeviceRegistry(t)
	c := newMapCache()
	registry.EXPECT().ResolveDevices(mock.Anything, mock.Anything).
		Return(deviceport.ResolveDevicesResponse{}, errors.New("нет соединения")).Once()
	registry.EXPECT().ResolveDevices(mock.Anything, mock.Anything).
		Return(deviceport.ResolveDevicesResponse{Results: []deviceport.ResolveDeviceResponse{{Valid: true}}}, nil).Once()
	v, err := validate.New(registry, validate.Options{Cache: c})
	require.NoError(t, err)
	v.Prefetch(t.Context(), []uuid.UUID{uuid.New(), uuid.New()})
	v.Prefetch(t.Context(), []uuid.UUID{uuid.New(), uuid.New()})
	assert.Empty(t, c.entries)

	v.Prefetch(t.Context(), []uuid.UUID{uuid.New()})
	nocache, err := validate.New(registry, validate.Options{})
	require.NoError(t, err)
	nocache.Prefetch(t.Context(), []uuid.UUID{uuid.New(), uuid.New()})
}
