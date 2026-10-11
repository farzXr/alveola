package httpin_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/testkit"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

// Консоль поддержки и клиентский API — на разных слушателях (T-71):
// клиентская регистрация операций /support/** не содержит, регистрация
// консоли — только их.
func TestRegister_IncludeSeparatesSupport(t *testing.T) {
	t.Parallel()
	pw := problem.New(slog.New(slog.DiscardHandler))
	pass := func(next http.Handler) http.Handler { return next }
	client, support := http.NewServeMux(), http.NewServeMux()
	httpin.Register(client, httpin.NewServer(httpin.Deps{}), pw, slog.New(slog.DiscardHandler), httpin.Options{
		Auth: pass, Include: func(p string) bool { return !httpin.IsSupport(p) && !httpin.IsDevice(p) },
	})
	httpin.Register(support, httpin.NewServer(httpin.Deps{}), pw, slog.New(slog.DiscardHandler), httpin.Options{
		Auth: pass, Include: httpin.IsSupport,
	})
	route := func(mux *http.ServeMux, method, path string) string {
		_, pattern := mux.Handler(httptest.NewRequestWithContext(t.Context(), method, path, http.NoBody))
		return pattern
	}
	assert.Empty(t, route(client, http.MethodGet, "/api/v1/support/organizations"), "консоли нет на клиентском слушателе")
	assert.Equal(t, "GET /api/v1/support/organizations", route(support, http.MethodGet, "/api/v1/support/organizations"))
	assert.Equal(t, "GET /api/v1/me", route(client, http.MethodGet, "/api/v1/me"))
	assert.Empty(t, route(support, http.MethodGet, "/api/v1/me"), "клиентского API нет на слушателе консоли")
	assert.True(t, httpin.IsSupport("POST /api/v1/support/organizations/{orgId}/block"))
	assert.False(t, httpin.IsSupport("GET /api/v1/organizations/{orgId}/devices"))
	// Операции сервера device — на точке входа устройств (R1.1.2).
	assert.Empty(t, route(client, http.MethodPost, "/api/v1/devices/bootstrap"), "bootstrap — не на клиентском слушателе")
	assert.Empty(t, route(client, http.MethodPost, "/api/v1/devices/certificate/rotate"))
	assert.True(t, httpin.IsDevice("POST /api/v1/devices/bootstrap"))
	assert.True(t, httpin.IsDevice("POST /api/v1/devices/certificate/rotate"))
	assert.True(t, httpin.IsDevice("GET /api/v1/devices/firmware/update"))
	assert.True(t, httpin.IsDevice("GET /api/v1/devices/firmware/{releaseId}/image"))
	assert.True(t, httpin.IsDevice("POST /api/v1/devices/firmware/report"))
	assert.False(t, httpin.IsDevice("GET /api/v1/organizations/{orgId}/devices"))
}

// FR-2a на клиентском API: операция с необратимыми последствиями
// получает проверку второго фактора (Options.StepUp, authn.RequireStepUp)
// — без подтверждения клиент получает параметры повторной
// аутентификации, а не отказ; с подтверждением запрос доходит до
// обработчика. На R0 таких операций нет: удаление данных организации и
// профиля, смена владельца — R1.5; механизм — здесь.
func TestRegister_StepUp(t *testing.T) {
	t.Parallel()
	idp := testkit.OIDC(t)
	a, err := authn.New(idp.Config())
	require.NoError(t, err)
	pw := problem.New(slog.New(slog.DiscardHandler))
	mux := http.NewServeMux()
	// Обработчик за обёрткой — заявка субъекта (R1.5.5); порт отвечает
	// 404, как пользователю без организации.
	tenants := tenantmocks.NewTenant(t)
	tenants.EXPECT().RequestSubjectDeletion(mock.Anything, mock.Anything).
		Return(tenantport.RequestSubjectResponse{}, apperr.New(apperr.NotFound, "нет организации")).Maybe()
	httpin.Register(mux, httpin.NewServer(httpin.Deps{Tenants: tenants}), pw, slog.New(slog.DiscardHandler), httpin.Options{
		Auth:   authn.Middleware(a, pw, authn.RealmClient),
		StepUp: map[string]httpx.Middleware{"DELETE /api/v1/me": authn.RequireStepUp(authn.StaffPolicy, clock.System{}, pw)},
	})
	call := func(acr string) *httptest.ResponseRecorder {
		now := time.Now()
		token := idp.Sign(t, map[string]any{
			"iss": idp.Issuer(testkit.OIDCClientRealm), "sub": uuid.NewString(), "aud": testkit.OIDCClientID,
			"exp": now.Add(5 * time.Minute).Unix(), "auth_time": now.Unix(), "tenant_id": uuid.NewString(), "acr": acr,
		})
		r := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/me", http.NoBody)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Idempotency-Key", uuid.NewString())
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec
	}
	rec := call("1")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Contains(t, rec.Header().Get("WWW-Authenticate"), `error="insufficient_user_authentication"`)
	assert.Equal(t, http.StatusNotFound, call("mfa").Code, "подтверждение есть — до обработчика")
}
