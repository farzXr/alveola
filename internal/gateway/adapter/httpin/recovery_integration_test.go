//go:build integration

package httpin_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
	identityport "alveola/internal/identity/port"
	identitymocks "alveola/internal/identity/port/mocks"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/ratelimit"
	"alveola/internal/platform/testkit"
)

// Восстановление доступа с ограничением частоты (R0.5.3): с одного адреса
// — не больше 10 запросов за 15 минут, сверх — 429 rate-limited с
// Retry-After и X-RateLimit-* (контракт, ответ TooManyRequests); соседний
// адрес той же подсети не затронут до предела подсети. На один адрес почты
// — не больше 3 писем в час: сверх — тот же 202, но запроса к Identity
// нет (ни отказа по чужому адресу, ни засорения ящика).
func TestRequestPasswordReset_RateLimits(t *testing.T) {
	t.Parallel()
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	clk := clock.NewFake(time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC))
	identity := identitymocks.NewIdentity(t)
	pw := problem.New(slog.New(slog.DiscardHandler))
	h := httpin.NewRecovery(identity, pw, ratelimit.New(rdb, clk), nil).Public()["POST /api/v1/auth/password-reset"]
	h = httpx.ClientIP(nil)(h)

	send := func(addr, email string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/auth/password-reset",
			strings.NewReader(`{"email":"`+email+`"}`))
		req.RemoteAddr = addr + ":40000"
		h.ServeHTTP(rec, req)
		return rec
	}

	// Предел адреса почты: три письма, четвёртый запрос — 202 без вызова.
	identity.EXPECT().RequestPasswordReset(mock.Anything, identityport.RequestPasswordResetRequest{Email: "victim@example.test"}).
		Return(identityport.RequestPasswordResetResponse{}, nil).Times(3)
	for i := range 4 {
		resp := send("198.51.100."+strconv.Itoa(10+i), "victim@example.test")
		assert.Equal(t, http.StatusAccepted, resp.Code, i)
	}

	// Предел адреса обратившегося: десять запросов, одиннадцатый — 429.
	identity.EXPECT().RequestPasswordReset(mock.Anything, mock.Anything).Return(identityport.RequestPasswordResetResponse{}, nil)
	for i := range 10 {
		resp := send("203.0.113.7", "user"+strconv.Itoa(i)+"@example.test")
		require.Equal(t, http.StatusAccepted, resp.Code, i)
	}
	clk.Advance(5 * time.Minute)
	resp := send("203.0.113.7", "other@example.test")
	require.Equal(t, http.StatusTooManyRequests, resp.Code)
	assert.Contains(t, resp.Body.String(), `"type":"https://api.alveola.ru/problems/rate-limited"`)
	assert.Equal(t, "600", resp.Header().Get("Retry-After"), "до конца окна — 10 минут")
	assert.Equal(t, "10", resp.Header().Get("X-RateLimit-Limit"))
	assert.Equal(t, "0", resp.Header().Get("X-RateLimit-Remaining"))
	assert.Equal(t, strconv.FormatInt(clk.Now().Add(10*time.Minute).Unix(), 10), resp.Header().Get("X-RateLimit-Reset"))

	assert.Equal(t, http.StatusAccepted, send("203.0.113.8", "neighbour@example.test").Code,
		"соседний адрес подсети — свой предел адреса")

	clk.Advance(10 * time.Minute)
	assert.Equal(t, http.StatusAccepted, send("203.0.113.7", "later@example.test").Code, "окно истекло")
}
