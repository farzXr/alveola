//go:build integration

package cache

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	devicemocks "alveola/internal/device/identity/port/mocks"
	"alveola/internal/platform/msgbus"
	"alveola/internal/telemetry/ingestion/app/validate"
)

func valid(tenant uuid.UUID, gen int64) validate.Resolution {
	return validate.Resolution{Valid: true, TenantID: tenant, SiteID: uuid.New(), Room: "Класс 5А",
		RetentionDays: 14, BindingGeneration: gen, CacheTTL: time.Minute}
}

// Запись читается со всеми полями; отрицательный результат — тоже, но на
// 10 с, а не на срок владельца данных.
func TestResolutions_RoundTripAndTTL(t *testing.T) {
	t.Parallel()
	rdb := newRedis(t)
	c := NewResolutions(rdb)
	ctx := t.Context()
	id, tenant := uuid.New(), uuid.New()

	_, ok, err := c.Get(ctx, id)
	require.NoError(t, err)
	assert.False(t, ok, "пусто — промах")

	want := valid(tenant, 3)
	put, err := c.Put(ctx, id, want)
	require.NoError(t, err)
	require.True(t, put)
	got, ok, err := c.Get(ctx, id)
	require.NoError(t, err)
	require.True(t, ok)
	want.CacheTTL = 0
	assert.Equal(t, want, got)
	ttl, err := rdb.PTTL(ctx, resolutionKey(id)).Result()
	require.NoError(t, err)
	assert.InDelta(t, time.Minute.Seconds(), ttl.Seconds(), 2)

	neg := uuid.New()
	_, err = c.Put(ctx, neg, validate.Resolution{Failure: msgbus.FailureDeviceUnbound, BindingGeneration: 1, CacheTTL: time.Minute})
	require.NoError(t, err)
	got, ok, err = c.Get(ctx, neg)
	require.NoError(t, err)
	require.True(t, ok)
	assert.False(t, got.Valid)
	assert.Equal(t, msgbus.FailureDeviceUnbound, got.Failure)
	ttl, err = rdb.PTTL(ctx, resolutionKey(neg)).Result()
	require.NoError(t, err)
	assert.InDelta(t, NegativeTTL.Seconds(), ttl.Seconds(), 1, "отрицательный — 10 с")
}

// Запись с меньшим номером привязки отвергается (10b/04, generationRule);
// с тем же или большим — принимается.
func TestResolutions_GenerationGuard(t *testing.T) {
	t.Parallel()
	c := NewResolutions(newRedis(t))
	ctx := t.Context()
	id, a, b := uuid.New(), uuid.New(), uuid.New()

	put, err := c.Put(ctx, id, valid(b, 5))
	require.NoError(t, err)
	require.True(t, put)
	put, err = c.Put(ctx, id, valid(a, 4))
	require.NoError(t, err)
	assert.False(t, put, "прежняя организация с меньшим номером — отвергнута")
	got, _, err := c.Get(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, b, got.TenantID)

	put, err = c.Put(ctx, id, valid(b, 5))
	require.NoError(t, err)
	assert.True(t, put, "тот же номер — то же состояние привязки")
}

// Гонка «промах → смена привязки → запись прочитанного до смены»
// (10b/04, raceOnMissRule): инвалидация оставляет маркер с номером из
// события, и запоздалый результат с меньшим номером не записывается;
// результат после смены — записывается. Запоздавшее событие не
// сбрасывает более позднюю запись.
func TestResolutions_InvalidateRace(t *testing.T) {
	t.Parallel()
	rdb := newRedis(t)
	c := NewResolutions(rdb)
	ctx := t.Context()
	id, a, b := uuid.New(), uuid.New(), uuid.New()

	// 1. промах, реестр вернул A с номером 1; 2. событие FORCE_REBOUND с
	// номером 2 — в кэше нечего сбрасывать, но маркер остаётся.
	inv, err := c.Invalidate(ctx, id, 2)
	require.NoError(t, err)
	require.True(t, inv)
	_, ok, err := c.Get(ctx, id)
	require.NoError(t, err)
	assert.False(t, ok, "маркер — промах")
	// 3. запись результата, прочитанного до смены, — отвергнута.
	put, err := c.Put(ctx, id, valid(a, 1))
	require.NoError(t, err)
	assert.False(t, put, "результат до смены привязки в кэш не попал")
	ttl, err := rdb.PTTL(ctx, resolutionKey(id)).Result()
	require.NoError(t, err)
	assert.InDelta(t, TombstoneTTL.Seconds(), ttl.Seconds(), 2, "маркер живёт не меньше срока записи")

	put, err = c.Put(ctx, id, valid(b, 2))
	require.NoError(t, err)
	assert.True(t, put, "результат после смены — записан")

	// Запоздавшее событие с меньшим номером более позднюю запись не трогает.
	inv, err = c.Invalidate(ctx, id, 1)
	require.NoError(t, err)
	assert.False(t, inv)
	got, ok, err := c.Get(ctx, id)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, b, got.TenantID)

	// Смена площадки не меняет номер привязки, но запись сбрасывает.
	inv, err = c.Invalidate(ctx, id, 2)
	require.NoError(t, err)
	assert.True(t, inv)
	_, ok, err = c.Get(ctx, id)
	require.NoError(t, err)
	assert.False(t, ok)
}

// Проверка конвейера над кэшем: первое разрешение — из реестра, второе —
// из кэша; отказ Redis — прямой вызов реестра без ошибки (13a, раздел
// 11.5: деградация, а не отказ приёма).
func TestValidator_UsesCache(t *testing.T) {
	t.Parallel()
	registry := devicemocks.NewDeviceRegistry(t)
	id, tenant := uuid.New(), uuid.New()
	var calls atomic.Int32
	registry.EXPECT().ResolveDevice(mock.Anything, deviceport.ResolveDeviceRequest{DeviceID: id}).RunAndReturn(
		func(context.Context, deviceport.ResolveDeviceRequest) (deviceport.ResolveDeviceResponse, error) {
			calls.Add(1)
			return deviceport.ResolveDeviceResponse{Valid: true, TenantID: tenant, RetentionDays: 14,
				BindingGeneration: 1, CacheTTLSeconds: 60}, nil
		})

	v, err := validate.New(registry, validate.Options{Cache: NewResolutions(newRedis(t))})
	require.NoError(t, err)
	for range 3 {
		res, err := v.Validate(t.Context(), id)
		require.NoError(t, err)
		assert.Equal(t, tenant, res.TenantID)
	}
	assert.Equal(t, int32(1), calls.Load(), "реестр — один раз")

	down := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 200 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { assert.NoError(t, down.Close()) })
	v, err = validate.New(registry, validate.Options{Cache: NewResolutions(down)})
	require.NoError(t, err)
	res, err := v.Validate(t.Context(), id)
	require.NoError(t, err, "кэш недоступен — разрешение из реестра")
	assert.True(t, res.Valid)
	assert.Equal(t, int32(2), calls.Load())
}

// Недоступный реестр — ошибка вида Unavailable (повтор сообщения), в кэш
// ничего не пишется.
func TestValidator_RegistryDown(t *testing.T) {
	t.Parallel()
	registry := devicemocks.NewDeviceRegistry(t)
	registry.EXPECT().ResolveDevice(mock.Anything, mock.Anything).Return(deviceport.ResolveDeviceResponse{}, errors.New("нет соединения"))
	rdb := newRedis(t)
	v, err := validate.New(registry, validate.Options{Cache: NewResolutions(rdb)})
	require.NoError(t, err)
	id := uuid.New()
	_, err = v.Validate(t.Context(), id)
	require.Error(t, err)
	n, err := rdb.Exists(t.Context(), resolutionKey(id)).Result()
	require.NoError(t, err)
	assert.Zero(t, n)
}
