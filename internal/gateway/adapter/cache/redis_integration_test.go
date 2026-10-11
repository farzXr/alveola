//go:build integration

package cache_test

import (
	"context"
	"log/slog"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"alveola/internal/gateway/adapter/cache"
	"alveola/internal/gateway/app/scope"
	"alveola/internal/platform/authz"
	authzmocks "alveola/internal/platform/authz/mocks"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

func newRedis(t *testing.T) redis.UniversalClient {
	t.Helper()
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	return rdb
}

// Положительное решение живёт AllowTTL (25 с — выведено из окна отзыва
// 30 с) и сбрасывается по субъекту, ресурсу и организации; решения другой
// организации и другого субъекта сброс не задевает.
func TestRedisCache_PutAndInvalidate(t *testing.T) {
	t.Parallel()
	rdb := newRedis(t)
	c := cache.New(rdb)
	ctx := t.Context()
	tenant, other, user, user2, dev := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	k := scope.Key{TenantID: tenant, UserID: user, Permission: authz.PermView, Resource: authz.Device(dev)}
	k2 := scope.Key{TenantID: tenant, UserID: user2, Permission: authz.PermView, Resource: authz.Device(dev)}
	kOther := scope.Key{TenantID: other, UserID: user, Permission: authz.PermView, Resource: authz.Device(dev)}

	hit, err := c.Get(ctx, k)
	require.NoError(t, err)
	assert.False(t, hit)
	for _, key := range []scope.Key{k, k2, kOther} {
		require.NoError(t, c.PutAllow(ctx, key))
	}
	hit, err = c.Get(ctx, k)
	require.NoError(t, err)
	assert.True(t, hit)
	keys, err := rdb.Keys(ctx, "gateway:authz:allow:"+tenant.String()+":"+user.String()+":*").Result()
	require.NoError(t, err)
	require.Len(t, keys, 1)
	ttl, err := rdb.TTL(ctx, keys[0]).Result()
	require.NoError(t, err)
	assert.LessOrEqual(t, ttl, cache.AllowTTL)
	assert.Greater(t, ttl, cache.AllowTTL-5*time.Second)

	require.NoError(t, c.InvalidateSubject(ctx, tenant, user))
	assertHit(t, c, k, false)
	assertHit(t, c, k2, true)
	assertHit(t, c, kOther, true)

	require.NoError(t, c.InvalidateResource(ctx, tenant, authz.Device(dev)))
	assertHit(t, c, k2, false)
	assertHit(t, c, kOther, true, "ключ решения включает организацию")

	require.NoError(t, c.InvalidateTenant(ctx, other))
	assertHit(t, c, kOther, false)
}

func assertHit(t *testing.T, c *cache.RedisCache, k scope.Key, want bool, msg ...any) {
	t.Helper()
	hit, err := c.Get(t.Context(), k)
	require.NoError(t, err)
	assert.Equal(t, want, hit, msg...)
}

// cachedEmbedded — scope.Cached над встроенной реализацией, роль которой
// задаёт тест через role.
func cachedEmbedded(t *testing.T, rdb redis.UniversalClient, role *atomic.Value, calls *atomic.Int32) *scope.Cached {
	t.Helper()
	roles := authzmocks.NewRoleSource(t)
	roles.EXPECT().Roles(mock.Anything, mock.Anything, mock.Anything).RunAndReturn(
		func(context.Context, uuid.UUID, uuid.UUID) (authz.Roles, error) {
			calls.Add(1)
			r, _ := role.Load().(authz.OrgRole) //nolint:errcheck // значение задаёт тест
			return authz.Roles{Org: r}, nil
		}).Maybe()
	c, err := scope.NewCached(authz.NewEmbedded(roles, authz.Locators{}), cache.New(rdb),
		slog.New(slog.DiscardHandler), sdkmetric.NewMeterProvider())
	require.NoError(t, err)
	return c
}

// TC-NFR-SEC7-03: положительное решение кэшируется, отказ — нет; после
// сброса по субъекту (событие ROLE_CHANGED, gateway.members) пониженная
// роль действует на следующий же запрос, а не через 25 с.
func TestCached_TC_NFR_SEC7_03(t *testing.T) {
	t.Parallel()
	rdb := newRedis(t)
	var role atomic.Value
	var calls atomic.Int32
	role.Store(authz.OrgRole(""))
	a := cachedEmbedded(t, rdb, &role, &calls)
	ctx := t.Context()
	s := authz.Subject{TenantID: uuid.New(), UserID: uuid.New()}
	org := authz.Organization(s.TenantID)

	ok, err := a.Check(ctx, s, authz.PermAdminister, org)
	require.NoError(t, err)
	assert.False(t, ok)
	role.Store(authz.OrgAdmin)
	ok, err = a.Check(ctx, s, authz.PermAdminister, org)
	require.NoError(t, err)
	assert.True(t, ok, "отказ не кэшируется: выданное право действует сразу")

	before := calls.Load()
	role.Store(authz.OrgViewer)
	ok, err = a.Check(ctx, s, authz.PermAdminister, org)
	require.NoError(t, err)
	assert.True(t, ok, "до сброса — положительное решение из кэша (окно ≤ 25 с)")
	assert.Equal(t, before, calls.Load(), "источник ролей не спрашивался")

	require.NoError(t, cache.New(rdb).InvalidateSubject(ctx, s.TenantID, s.UserID))
	ok, err = a.Check(ctx, s, authz.PermAdminister, org)
	require.NoError(t, err)
	assert.False(t, ok, "после сброса — новая роль")
}

// Недоступный кэш — промах: решение принимает реализация, а не кэш
// (кэш — оптимизация, на корректность он не влияет).
func TestCached_CacheDownFallsBackToEngine(t *testing.T) {
	t.Parallel()
	broken := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 200 * time.Millisecond})
	t.Cleanup(func() { assert.NoError(t, broken.Close()) })
	var role atomic.Value
	var calls atomic.Int32
	role.Store(authz.OrgOwner)
	a := cachedEmbedded(t, broken, &role, &calls)
	s := authz.Subject{TenantID: uuid.New(), UserID: uuid.New()}
	ok, err := a.Check(t.Context(), s, authz.PermManageBilling, authz.Organization(s.TenantID))
	require.NoError(t, err)
	assert.True(t, ok)
	role.Store(authz.OrgViewer)
	ok, err = a.Check(t.Context(), s, authz.PermManageBilling, authz.Organization(s.TenantID))
	require.NoError(t, err)
	assert.False(t, ok, "без кэша каждое решение — у реализации")
}

// Окно отзыва прав (R1.3.11; authorization-model.md, раздел 6.1): метка
// отзыва ставится однажды (повторная сохраняет первый момент), первый
// отказ субъекту забирает её и даёт наблюдение
// alveola_authz_revocation_effective_seconds от момента отзыва; второй
// отказ наблюдения не даёт; разрешение метку не трогает.
func TestCached_RevocationWindow(t *testing.T) {
	t.Parallel()
	rdb := newRedis(t)
	c := cache.New(rdb)
	ctx := t.Context()
	s := authz.Subject{TenantID: uuid.New(), UserID: uuid.New()}

	roles := authzmocks.NewRoleSource(t)
	var role atomic.Value
	role.Store(authz.OrgAdmin)
	roles.EXPECT().Roles(mock.Anything, mock.Anything, mock.Anything).RunAndReturn(
		func(context.Context, uuid.UUID, uuid.UUID) (authz.Roles, error) {
			r, _ := role.Load().(authz.OrgRole) //nolint:errcheck // значение задаёт тест
			return authz.Roles{Org: r}, nil
		}).Maybe()
	reader := sdkmetric.NewManualReader()
	a, err := scope.NewCached(authz.NewEmbedded(roles, authz.Locators{}), c, slog.New(slog.DiscardHandler),
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	require.NoError(t, err)
	a.TrackRevocations(c)

	revokedAt := time.Now().Add(-3 * time.Second)
	require.NoError(t, c.MarkRevoked(ctx, s.TenantID, s.UserID, revokedAt))
	require.NoError(t, c.MarkRevoked(ctx, s.TenantID, s.UserID, time.Now()), "повторная метка не сдвигает момент")
	ok, err := a.Check(ctx, s, authz.PermView, authz.Organization(s.TenantID))
	require.NoError(t, err)
	require.True(t, ok, "разрешение метку не забирает")

	role.Store(authz.OrgRole(""))
	require.NoError(t, c.InvalidateSubject(ctx, s.TenantID, s.UserID))
	for range 2 {
		ok, err = a.Check(ctx, s, authz.PermAdminister, authz.Organization(s.TenantID))
		require.NoError(t, err)
		assert.False(t, ok)
	}
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &rm))
	var hist *metricdata.HistogramDataPoint[float64]
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if h, ok := m.Data.(metricdata.Histogram[float64]); ok && m.Name == scope.RevocationMetric {
				hist = &h.DataPoints[0]
			}
		}
	}
	require.NotNil(t, hist, "наблюдение окна отзыва")
	assert.Equal(t, uint64(1), hist.Count, "одно наблюдение на отзыв")
	assert.InDelta(t, 3, hist.Sum, 1, "окно — от момента отзыва до первого отказа")
	_, found, err := c.TakeRevoked(ctx, s.TenantID, s.UserID)
	require.NoError(t, err)
	assert.False(t, found, "метка снята первым отказом")
}
