package ratelimit_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/app/ratelimit"
	"alveola/internal/gateway/app/tenantctx"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/httpx"
	prl "alveola/internal/platform/ratelimit"
	tenantport "alveola/internal/tenant/port"
)

// counter — общий счётчик: запоминает ключи и отвечает решением d либо
// ошибкой err.
type counter struct {
	keys []prl.Key
	d    prl.Decision
	err  error
}

func (c *counter) Take(_ context.Context, keys ...prl.Key) (prl.Decision, error) {
	c.keys = keys
	return c.d, c.err
}

func newLimiter(t *testing.T, c ratelimit.Counter, class ratelimit.Class, clk clock.Clock) *ratelimit.Limiter {
	t.Helper()
	l, err := ratelimit.New(ratelimit.Deps{Counter: c, Classify: func(string) ratelimit.Class { return class },
		Replicas: 2, Clock: clk, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	return l
}

// serve — запрос через прослойку с контекстом организации tc (нулевой —
// без него) и адресом клиента addr.
func serve(t *testing.T, l *ratelimit.Limiter, tc *tenantctx.Context, addr string) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	called := false
	h := l.Middleware(problem.New(slog.New(slog.DiscardHandler)))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		called = true
	}))
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/organizations/{orgId}/data-requests", h)
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/organizations/x/data-requests", nil)
	r.RemoteAddr = addr + ":5000"
	if tc != nil {
		r = r.WithContext(tenantctx.WithContext(r.Context(), *tc))
	}
	w := httptest.NewRecorder()
	httpx.ClientIP(nil)(mux).ServeHTTP(w, r)
	return w, called
}

// Предел организации — из тарифа: обычная операция — один ключ на
// организацию с окном в секунду; дорогая — ещё суточный ключ на
// организацию и операцию. Разрешённый запрос получает заголовки
// X-RateLimit-*.
func TestLimiter_OrganizationByPlan(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()
	reset := time.Date(2026, 10, 5, 9, 0, 1, 0, time.UTC)
	c := &counter{d: prl.Decision{Allowed: true, Limit: 300, Remaining: 299, ResetAt: reset}}
	w, called := serve(t, newLimiter(t, c, ratelimit.ClassNormal, nil),
		&tenantctx.Context{TenantID: tenant, Plan: tenantport.PlanPro}, "203.0.113.7")
	require.True(t, called)
	assert.Equal(t, []prl.Key{{Name: "api:org:" + tenant.String(), Limit: prl.Limit{Max: 300, Window: time.Second}}}, c.keys)
	assert.Equal(t, "300", w.Header().Get("X-RateLimit-Limit"))
	assert.Equal(t, "299", w.Header().Get("X-RateLimit-Remaining"))
	assert.Equal(t, "1791190801", w.Header().Get("X-RateLimit-Reset"))

	_, called = serve(t, newLimiter(t, c, ratelimit.ClassExpensive, nil),
		&tenantctx.Context{TenantID: tenant, Plan: tenantport.PlanTrial}, "203.0.113.7")
	require.True(t, called)
	require.Len(t, c.keys, 2)
	assert.Equal(t, prl.Limit{Max: 50, Window: time.Second}, c.keys[0].Limit)
	assert.Equal(t, prl.Key{Name: "api:exp:" + tenant.String() + ":GET/api/v1/organizations/{orgId}/data-requests",
		Limit: prl.Limit{Max: 2, Window: 24 * time.Hour}}, c.keys[1], "Trial — две дорогие операции в сутки")
}

// Превышение — 429 rate-limited с Retry-After и X-RateLimit-*, обработчик
// не вызывается.
func TestLimiter_ExceededIs429(t *testing.T) {
	t.Parallel()
	c := &counter{d: prl.Decision{Allowed: false, Limit: 50, ResetAt: time.Now().Add(800 * time.Millisecond),
		RetryAfter: 800 * time.Millisecond, Exceeded: "api:org:x"}}
	w, called := serve(t, newLimiter(t, c, ratelimit.ClassNormal, nil),
		&tenantctx.Context{TenantID: uuid.New(), Plan: tenantport.PlanTrial}, "203.0.113.7")
	assert.False(t, called)
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Equal(t, "1", w.Header().Get("Retry-After"), "секунды вверх, не меньше одной")
	assert.Equal(t, "50", w.Header().Get("X-RateLimit-Limit"))
	assert.Contains(t, w.Body.String(), `"type":"https://api.alveola.ru/problems/rate-limited"`)
}

// Анонимный путь — ключи адреса и подсети /24 (у IPv6 /64); операция без
// контекста организации и без субъекта и операция вне прослойки — без
// счётчиков.
func TestLimiter_AnonymousAndPassThrough(t *testing.T) {
	t.Parallel()
	c := &counter{d: prl.Decision{Allowed: true, Limit: 10, Remaining: 9, ResetAt: time.Now().Add(time.Minute)}}
	_, called := serve(t, newLimiter(t, c, ratelimit.ClassAnonymous, nil), nil, "203.0.113.7")
	require.True(t, called)
	assert.Equal(t, []prl.Key{
		{Name: "api:anon:addr:203.0.113.7", Limit: prl.Limit{Max: 10, Window: time.Minute}},
		{Name: "api:anon:net:203.0.113.0/24", Limit: prl.Limit{Max: 30, Window: time.Minute}},
	}, c.keys)
	_, called = serve(t, newLimiter(t, c, ratelimit.ClassAnonymous, nil), nil, "[2001:db8::1]")
	require.True(t, called)
	assert.Equal(t, "api:anon:net:2001:db8::/64", c.keys[1].Name)

	c.keys = nil
	w, called := serve(t, newLimiter(t, c, ratelimit.ClassNormal, nil), nil, "203.0.113.7")
	assert.True(t, called)
	assert.Nil(t, c.keys, "без организации и без субъекта — без счётчиков")
	assert.Empty(t, w.Header().Get("X-RateLimit-Limit"))
	_, called = serve(t, newLimiter(t, c, ratelimit.ClassExempt, nil),
		&tenantctx.Context{TenantID: uuid.New(), Plan: tenantport.PlanTrial}, "203.0.113.7")
	assert.True(t, called)
	assert.Nil(t, c.keys)
}

// memCounter — счётчик в памяти с решением по пределу каждого ключа (как
// у сценария Redis: отклонённая попытка не учитывается); время не
// идёт — окно не истекает.
type memCounter struct {
	mu   sync.Mutex
	n    map[string]int
	keys []prl.Key
}

func (c *memCounter) Take(_ context.Context, keys ...prl.Key) (prl.Decision, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keys = keys
	reset := time.Now().Add(time.Hour)
	for _, k := range keys {
		if c.n[k.Name] >= k.Limit.Max {
			return prl.Decision{Allowed: false, Limit: k.Limit.Max, ResetAt: reset, RetryAfter: time.Hour,
				Exceeded: k.Name}, nil
		}
	}
	d := prl.Decision{Allowed: true, Remaining: -1, ResetAt: reset}
	for _, k := range keys {
		c.n[k.Name]++
		if rem := k.Limit.Max - c.n[k.Name]; d.Remaining < 0 || rem < d.Remaining {
			d.Limit, d.Remaining = k.Limit.Max, rem
		}
	}
	return d, nil
}

// Маршрут без организации (POST /me/export — выгрузка своих данных,
// дорогая операция): контекста организации нет, ключ — пользователь из
// сессии или токена с отдельным префиксом, пределы наименьшего тарифа
// (Trial: 50 в секунду, 2 дорогие в сутки). Третья выгрузка за сутки —
// 429, обработчик не вызывается; у другого пользователя — свой счётчик.
func TestLimiter_UserWithoutOrganization(t *testing.T) {
	t.Parallel()
	c := &memCounter{n: map[string]int{}}
	l, err := ratelimit.New(ratelimit.Deps{Counter: c, Classify: func(p string) ratelimit.Class {
		if p == "POST /api/v1/me/export" {
			return ratelimit.ClassExpensive
		}
		return ratelimit.ClassNormal
	}, Replicas: 1, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	export := func(user uuid.UUID) (*httptest.ResponseRecorder, bool) {
		called := false
		mux := http.NewServeMux()
		mux.Handle("POST /api/v1/me/export", l.Middleware(problem.New(slog.New(slog.DiscardHandler)))(
			http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })))
		r := httptest.NewRequestWithContext(authn.WithPrincipal(t.Context(), authn.Principal{UserID: user}),
			http.MethodPost, "/api/v1/me/export", nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w, called
	}

	user := uuid.New()
	for i := range 2 {
		w, called := export(user)
		require.True(t, called, "выгрузка %d", i+1)
		assert.Equal(t, "2", w.Header().Get("X-RateLimit-Limit"), "суточный предел — самый строгий")
	}
	assert.Equal(t, []prl.Key{
		{Name: "api:user:" + user.String(), Limit: prl.Limit{Max: 50, Window: time.Second}},
		{Name: "api:exp:user:" + user.String() + ":POST/api/v1/me/export", Limit: prl.Limit{Max: 2, Window: 24 * time.Hour}},
	}, c.keys)
	w, called := export(user)
	assert.False(t, called, "третья дорогая операция пользователя за сутки")
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.NotEmpty(t, w.Header().Get("Retry-After"))
	assert.Contains(t, w.Body.String(), `"type":"https://api.alveola.ru/problems/rate-limited"`)

	_, called = export(uuid.New())
	assert.True(t, called, "у другого пользователя — свой счётчик")
}

// Отказ Redis — процессный счётчик реплики с пределом, делённым на число
// реплик и округлённым вверх (10a/08, storeFailureRule): Trial 2 дорогих в
// сутки на две реплики — одна на реплику; обслуживание не прекращается и
// пределы не снимаются.
func TestLimiter_StoreFailureFallsBackToProcessCounter(t *testing.T) {
	t.Parallel()
	clk := clock.NewFake(time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC))
	c := &counter{err: errors.New("redis недоступен")}
	l := newLimiter(t, c, ratelimit.ClassExpensive, clk)
	tc := &tenantctx.Context{TenantID: uuid.New(), Plan: tenantport.PlanTrial}
	w, called := serve(t, l, tc, "203.0.113.7")
	require.True(t, called, "первый запрос — в пределах процессного счётчика")
	assert.Equal(t, "1", w.Header().Get("X-RateLimit-Limit"))
	w, called = serve(t, l, tc, "203.0.113.7")
	assert.False(t, called)
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	clk.Advance(24 * time.Hour)
	_, called = serve(t, l, tc, "203.0.113.7")
	assert.True(t, called, "окно истекло")
}

// Таблица тарифов полна: у каждого тарифа — пределы в секунду и в сутки
// (раздел 2.11: Trial 50/2, Basic 100/5, Pro 300/20).
func TestPlans_Complete(t *testing.T) {
	t.Parallel()
	assert.Equal(t, ratelimit.PlanRate{PerSecond: 50, ExpensivePerDay: 2}, ratelimit.Plans[tenantport.PlanTrial])
	assert.Equal(t, ratelimit.PlanRate{PerSecond: 100, ExpensivePerDay: 5}, ratelimit.Plans[tenantport.PlanBasic])
	assert.Equal(t, ratelimit.PlanRate{PerSecond: 300, ExpensivePerDay: 20}, ratelimit.Plans[tenantport.PlanPro])
	assert.Equal(t, ratelimit.PlanRate{PerSecond: 300, ExpensivePerDay: 20}, ratelimit.Plans[tenantport.PlanEnterprise])
}
