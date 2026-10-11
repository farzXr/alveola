//go:build integration

package idem_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/adapter/idem"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// env — обработчик за Guard с Redis testkit; обработчик считает вызовы и
// отвечает status (по умолчанию 201 с телом-счётчиком).
type env struct {
	h      http.Handler
	calls  atomic.Int32
	status atomic.Int32
	rdb    *redis.Client
	block  chan struct{}
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{rdb: redis.NewClient(testkit.Redis(t).Options())}
	t.Cleanup(func() { assert.NoError(t, e.rdb.Close()) })
	e.status.Store(http.StatusCreated)
	pw := problem.New(slog.New(slog.DiscardHandler))
	guard := idem.New(idem.NewRedisStore(e.rdb), pw)
	e.h = guard.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := e.calls.Add(1)
		if e.block != nil {
			<-e.block
		}
		body, _ := io.ReadAll(r.Body) //nolint:errcheck // тело запроса теста
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Location", "/api/v1/things/1")
		w.WriteHeader(int(e.status.Load()))
		_, _ = w.Write([]byte(`{"call":` + string(rune('0'+n)) + `,"echo":` + string(body) + `}`)) //nolint:errcheck // тест
	}))
	return e
}

func (e *env) do(t *testing.T, user, tenant uuid.UUID, key, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	r = r.WithContext(authn.WithPrincipal(r.Context(), authn.Principal{UserID: user, TenantID: tenant}))
	if key != "" {
		r.Header.Set(idem.Header, key)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	return rec
}

// Повтор с тем же ключом и тем же телом возвращает исходный ответ и не
// выполняет операцию второй раз (05, раздел 2.9).
func TestGuard_ReplaysSameRequest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	user, key := uuid.New(), uuid.NewString()
	first := e.do(t, user, uuid.Nil, key, http.MethodPost, "/api/v1/organizations", `{"name":"a"}`)
	second := e.do(t, user, uuid.Nil, key, http.MethodPost, "/api/v1/organizations", `{"name":"a"}`)
	assert.Equal(t, int32(1), e.calls.Load(), "операция выполнена один раз")
	assert.Equal(t, http.StatusCreated, second.Code)
	assert.Equal(t, first.Body.String(), second.Body.String())
	assert.Equal(t, "/api/v1/things/1", second.Header().Get("Location"))
	assert.Equal(t, "application/json", second.Header().Get("Content-Type"))
	assert.Equal(t, "true", second.Header().Get("Idempotent-Replayed"))
	assert.Empty(t, first.Header().Get("Idempotent-Replayed"))

	ttl, err := e.rdb.TTL(t.Context(), idem.Key{UserID: user, ClientKey: uuid.MustParse(key)}.String()).Result()
	require.NoError(t, err)
	assert.InDelta(t, (24 * time.Hour).Seconds(), ttl.Seconds(), 10, "результат хранится 24 часа")
}

// TC-IDEM-02 (10a/09, keyCompositionRule): тот же ключ с другим телом, или
// с другим путём — 409 и операция НЕ выполняется.
func TestGuard_SameKeyDifferentRequestConflicts(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	user, key := uuid.New(), uuid.NewString()
	e.do(t, user, uuid.Nil, key, http.MethodPost, "/api/v1/organizations", `{"name":"a"}`)
	other := e.do(t, user, uuid.Nil, key, http.MethodPost, "/api/v1/organizations", `{"name":"b"}`)
	assert.Equal(t, http.StatusConflict, other.Code)
	assert.Contains(t, other.Body.String(), "problems/conflict")
	path := e.do(t, user, uuid.Nil, key, http.MethodPost, "/api/v1/other", `{"name":"a"}`)
	assert.Equal(t, http.StatusConflict, path.Code)
	assert.Equal(t, int32(1), e.calls.Load())
}

// Ключ — организация, пользователь и ключ клиента: тот же ключ клиента у
// другого пользователя или в другой организации — независимая операция.
func TestGuard_KeyIncludesTenantAndUser(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	key := uuid.NewString()
	tenant := uuid.New()
	e.do(t, uuid.New(), tenant, key, http.MethodPost, "/x", `{}`)
	e.do(t, uuid.New(), tenant, key, http.MethodPost, "/x", `{}`)
	e.do(t, uuid.New(), uuid.New(), key, http.MethodPost, "/x", `{}`)
	assert.Equal(t, int32(3), e.calls.Load())
}

// Отказ 5xx не сохраняется: ключ освобождается, повтор выполняет
// операцию. Ответ 4xx сохраняется — повтор получает тот же отказ.
func TestGuard_ServerErrorReleasesKey(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	user, key := uuid.New(), uuid.NewString()
	e.status.Store(http.StatusServiceUnavailable)
	e.do(t, user, uuid.Nil, key, http.MethodPost, "/x", `{}`)
	e.status.Store(http.StatusCreated)
	retry := e.do(t, user, uuid.Nil, key, http.MethodPost, "/x", `{}`)
	assert.Equal(t, http.StatusCreated, retry.Code)
	assert.Equal(t, int32(2), e.calls.Load(), "после 5xx операция выполнена снова")

	key4 := uuid.NewString()
	e.status.Store(http.StatusConflict)
	e.do(t, user, uuid.Nil, key4, http.MethodPost, "/x", `{}`)
	again := e.do(t, user, uuid.Nil, key4, http.MethodPost, "/x", `{}`)
	assert.Equal(t, http.StatusConflict, again.Code)
	assert.Equal(t, int32(3), e.calls.Load(), "4xx отдан из хранилища")
}

// Параллельный повтор, пока первая попытка выполняется, — 409, а не
// второе выполнение и не ожидание.
func TestGuard_InFlightConflicts(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.block = make(chan struct{})
	user, key := uuid.New(), uuid.NewString()
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- e.do(t, user, uuid.Nil, key, http.MethodPost, "/x", `{}`) }()
	require.Eventually(t, func() bool { return e.calls.Load() == 1 }, 5*time.Second, 10*time.Millisecond)
	parallel := e.do(t, user, uuid.Nil, key, http.MethodPost, "/x", `{}`)
	assert.Equal(t, http.StatusConflict, parallel.Code)
	close(e.block)
	assert.Equal(t, http.StatusCreated, (<-done).Code)
	assert.Equal(t, int32(1), e.calls.Load())
}

// Без ключа, с ключом не в формате UUID и безопасный метод — мимо Guard:
// обязательность и формат заголовка проверяет разбор параметров операции.
func TestGuard_PassThrough(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	user := uuid.New()
	e.do(t, user, uuid.Nil, "", http.MethodPost, "/x", `{}`)
	e.do(t, user, uuid.Nil, "", http.MethodPost, "/x", `{}`)
	e.do(t, user, uuid.Nil, "не-uuid", http.MethodPost, "/x", `{}`)
	e.do(t, user, uuid.Nil, uuid.NewString(), http.MethodGet, "/x", ``)
	assert.Equal(t, int32(4), e.calls.Load())
}
