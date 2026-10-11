package staff_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/app/staff"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/testkit"
)

type env struct {
	idp   *testkit.OIDCProvider
	clock *clock.Fake
	h     http.Handler
}

func newEnv(t *testing.T) *env {
	t.Helper()
	idp := testkit.OIDC(t)
	a, err := authn.New(idp.Config())
	require.NoError(t, err)
	e := &env{idp: idp, clock: clock.NewFake(time.Now())}
	e.h = staff.Middleware(a, e.clock, problem.New(slog.New(slog.DiscardHandler)))(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	return e
}

// staffToken — токен сотрудника области alveola-platform с утверждениями
// claims поверх базовых.
func (e *env) staffToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	now := time.Now()
	base := map[string]any{
		"iss": e.idp.Issuer(testkit.OIDCPlatformRealm), "sub": uuid.NewString(),
		"aud": testkit.OIDCPlatformID, "exp": now.Add(5 * time.Minute).Unix(), "iat": now.Unix(),
		"auth_time":    now.Unix(),
		"realm_access": map[string]any{"roles": []string{authn.PlatformSupport}},
	}
	for k, v := range claims {
		base[k] = v
	}
	return e.idp.Sign(t, base)
}

func (e *env) do(t *testing.T, token string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/support/organizations", http.NoBody)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	return rec
}

const challenge = `Bearer error="insufficient_user_authentication", error_description="A different authentication level is required", acr_values="mfa", max_age=900`

// US-105 (уровень цепочки): сотрудник без подтверждённого второго фактора
// получает требование подтверждения (401 с параметрами повторной
// аутентификации), а не отказ; с подтверждением не старше 15 минут —
// доступ; подтверждение старше — снова требование.
func TestStaff_StepUp(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	rec := e.do(t, e.staffToken(t, map[string]any{"acr": "1", "amr": []string{"pwd"}}))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Equal(t, challenge, rec.Header().Get("WWW-Authenticate"))
	assert.Contains(t, rec.Body.String(), "Требуется подтверждение")

	assert.Equal(t, http.StatusNoContent, e.do(t, e.staffToken(t, map[string]any{"acr": "mfa"})).Code, "уровень mfa")
	assert.Equal(t, http.StatusNoContent, e.do(t, e.staffToken(t, map[string]any{"acr": "1", "amr": []string{"pwd", "otp"}})).Code,
		"amr содержит и pwd, и otp (FR-2a: acr либо amr)")

	mfa := e.staffToken(t, map[string]any{"acr": "mfa"})
	e.clock.Advance(16 * time.Minute)
	rec = e.do(t, mfa)
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "подтверждение старше 15 минут")
	assert.Equal(t, challenge, rec.Header().Get("WWW-Authenticate"))
}

// Периметр консоли: без токена и с токеном области клиентов — 401;
// сотрудник со вторым фактором, но без роли platform:support — 403.
func TestStaff_RealmAndRole(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	rec := e.do(t, "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Equal(t, "Bearer", rec.Header().Get("WWW-Authenticate"))
	assert.Equal(t, http.StatusUnauthorized, e.do(t, e.idp.Token(t, uuid.New(), uuid.New())).Code, "токен области клиентов")
	noRole := e.staffToken(t, map[string]any{"acr": "mfa", "realm_access": map[string]any{"roles": []string{"offline_access"}}})
	assert.Equal(t, http.StatusForbidden, e.do(t, noRole).Code)
	noMFAnoRole := e.staffToken(t, map[string]any{"acr": "1", "realm_access": map[string]any{"roles": []string{}}})
	assert.Equal(t, http.StatusUnauthorized, e.do(t, noMFAnoRole).Code, "без второго фактора — требование, а не «нет роли»")
}

// Выход из консоли (R1.4.1) — только по сессии или токену сотрудника:
// подтверждение второго фактора старше 15 минут и даже отсутствие роли
// выходу не мешают, а без токена выхода нет. Прочие маршруты — по полной
// цепочке.
func TestStaff_LogoutNeedsOnlyToken(t *testing.T) {
	t.Parallel()
	idp := testkit.OIDC(t)
	a, err := authn.New(idp.Config())
	require.NoError(t, err)
	e := &env{idp: idp, clock: clock.NewFake(time.Now())}
	mw := staff.Middleware(a, e.clock, problem.New(slog.New(slog.DiscardHandler)))
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux := http.NewServeMux()
	mux.Handle(staff.LogoutPattern, mw(ok))
	mux.Handle("POST /api/v1/support/organizations/{orgId}/block", mw(ok))
	post := func(path, token string) int {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, http.NoBody)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec.Code
	}
	stale := e.staffToken(t, map[string]any{"acr": "mfa"})
	e.clock.Advance(16 * time.Minute)
	assert.Equal(t, http.StatusNoContent, post("/api/v1/auth/logout", stale), "устаревшее подтверждение выходу не мешает")
	assert.Equal(t, http.StatusUnauthorized, post("/api/v1/support/organizations/"+uuid.NewString()+"/block", stale))
	noRole := e.staffToken(t, map[string]any{"acr": "1", "realm_access": map[string]any{"roles": []string{}}})
	assert.Equal(t, http.StatusNoContent, post("/api/v1/auth/logout", noRole))
	assert.Equal(t, http.StatusUnauthorized, post("/api/v1/auth/logout", ""), "без токена и сессии выхода нет")
}
