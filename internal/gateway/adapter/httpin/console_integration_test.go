//go:build integration

package httpin_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	adminport "alveola/internal/admin/port"
	adminmocks "alveola/internal/admin/port/mocks"
	"alveola/internal/gateway/adapter/consoleui"
	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/adapter/oidcclient"
	"alveola/internal/gateway/adapter/sessionstore"
	"alveola/internal/gateway/app/session"
	"alveola/internal/gateway/app/staff"
	"alveola/internal/gateway/app/support"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/testkit"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

// consoleEnv — слушатель консоли поддержки с входом через BFF против
// настоящих Keycloak (область alveola-platform из deploy/keycloak) и
// Redis: тот же набор функций, что собирает cmd/alveola
// (newConsoleSessions, newSupportServer).
type consoleEnv struct {
	kc      testkit.KeycloakServer
	srv     *httptest.Server
	tenants *tenantmocks.Tenant
}

func newConsoleEnv(t *testing.T) *consoleEnv {
	t.Helper()
	kc := testkit.Keycloak(t)
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	redirect := srv.URL + httpin.BaseURL + "/auth/callback"
	kc.Admin().AllowRedirect(t, testkit.KeycloakPlatformRealm, testkit.KeycloakSupportClient, redirect)
	cfg := config.OIDC{
		PlatformIssuerURL: kc.Issuer(testkit.KeycloakPlatformRealm), PlatformClientID: testkit.KeycloakSupportClient,
		PlatformClientSecret: config.Secret(kc.SupportClientSecret), PlatformRedirectURL: redirect,
	}
	a, err := authn.New(cfg)
	require.NoError(t, err)
	exchanger, err := oidcclient.NewConsole(cfg, nil)
	require.NoError(t, err)
	cipher, err := crypto.New([]byte("0123456789abcdef0123456789abcdef"))
	require.NoError(t, err)
	logger := slog.New(slog.DiscardHandler)
	pw := problem.New(logger)
	m := session.NewManager(sessionstore.New(rdb, cipher), exchanger, a, clock.System{}, time.Hour, logger,
		session.WithRealm(authn.RealmPlatform))
	cookies := session.NewConsoleCookies(config.Session{CookieName: "__Host-sid", TTL: time.Hour, Secure: true})
	tenants := tenantmocks.NewTenant(t)
	// Журнал операторов (R1.4.2) — мок: запись чтений и отказов проверяют
	// модульные тесты Gateway и интеграционные тесты модуля admin.
	audit := adminmocks.NewPlatformAdmin(t)
	audit.EXPECT().RecordAdminAction(mock.Anything, mock.Anything).Return(adminport.RecordAdminActionResponse{}, nil).Maybe()
	console := support.New(support.Deps{Tenants: tenants, Audit: audit, Logger: logger})
	bff := httpin.NewBFF(m, cookies, pw)
	httpin.Register(mux, httpin.NewServer(httpin.Deps{Support: console}), pw, logger,
		httpin.Options{
			Auth: staff.Middleware(a, clock.System{}, pw, staff.WithSessions(m, cookies, session.ConsoleOrigins(config.Config{OIDC: cfg})),
				staff.WithRefusals(console.RecordRefusal)),
			Public:  bff.Public(),
			Custom:  bff.Custom(),
			Include: httpin.IsConsole,
		})
	mux.Handle("GET /", consoleui.Handler())
	return &consoleEnv{kc: kc, srv: srv, tenants: tenants}
}

// staffUser заводит сотрудника области alveola-platform с одноразовым
// кодом и ролями roles.
func (e *consoleEnv) staffUser(t *testing.T, roles ...string) testkit.Credentials {
	t.Helper()
	const password = "Пароль-сотрудника-14" //nolint:gosec // пароль учётной записи тестового Keycloak
	c := testkit.Credentials{
		Email: "staff-" + uuid.NewString()[:8] + "@example.test", Password: password, OTPSecret: "otp-" + uuid.NewString(),
	}
	e.kc.Admin().CreateUser(t, testkit.KeycloakPlatformRealm, testkit.KeycloakUser{
		Email: c.Email, Password: c.Password, EmailVerified: true, OTPSecret: c.OTPSecret, RealmRoles: roles,
	})
	return c
}

// login — вход в консоль: /auth/login слушателя консоли → страницы
// Keycloak (пароль и одноразовый код) → /auth/callback. Возвращает первую
// страницу Keycloak и ответ на возврат.
func (e *consoleEnv) login(t *testing.T, b *testkit.Browser, c testkit.Credentials) (testkit.Page, testkit.Page) {
	t.Helper()
	start := b.Get(t, e.srv.URL+httpin.BaseURL+"/auth/login?returnTo=%2F")
	require.Equal(t, http.StatusFound, start.StatusCode, start.Body)
	loc := start.Location()
	require.True(t, strings.HasPrefix(loc, e.kc.Issuer(testkit.KeycloakPlatformRealm)+"/protocol/openid-connect/auth?"), loc)
	assert.Contains(t, loc, "prompt=login", "каждый вход в консоль — свежий")
	assert.Contains(t, loc, "acr_values=mfa")
	first := b.Get(t, loc)
	back := b.Login(t, e.kc, first, c)
	require.True(t, strings.HasPrefix(back.Location(), e.srv.URL+httpin.BaseURL+"/auth/callback?"), back.Location())
	return first, b.Get(t, back.Location())
}

// US-701 (вход): сотрудник поддержки входит в консоль на её слушателе
// паролем и одноразовым кодом через BFF — кука сессии консоли, токена в
// браузере нет — и видит перечень организаций со статусом и тарифом.
// Повторный вход в том же браузере снова спрашивает пароль и код
// (prompt=login), изменяющий запрос без X-CSRF-Token отвергается, выход
// завершает сессию.
func TestConsole_US701_LoginWithMFA(t *testing.T) {
	t.Parallel()
	e := newConsoleEnv(t)
	org := uuid.New()
	e.tenants.EXPECT().ListTenants(mock.Anything, mock.Anything).Return(tenantport.ListTenantsResponse{
		Result: tenantport.TenantPage{Tenants: []tenantport.TenantInfo{
			{TenantID: org, Name: "Школа № 42", Plan: tenantport.PlanBasic, Status: tenantport.StatusActive, CreatedAt: time.Now()},
		}},
	}, nil)
	e.tenants.EXPECT().GetUsageReport(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetUsageReportRequest) (tenantport.GetUsageReportResponse, error) {
			return tenantport.GetUsageReportResponse{Usage: tenantport.UsageReport{TenantID: req.TenantID,
				Devices: tenantport.Usage{Current: 4, Limit: 10}, Users: tenantport.Usage{Current: 2, Limit: 5}}}, nil
		})
	creds := e.staffUser(t, authn.PlatformSupport)
	b := testkit.NewBrowser(t)

	// Страница консоли — до входа: файлы раздаются без сессии, данные —
	// только с ней.
	page := b.Get(t, e.srv.URL+"/")
	require.Equal(t, http.StatusOK, page.StatusCode)
	assert.Contains(t, page.Body, "Консоль поддержки")
	anon := b.Get(t, e.srv.URL+httpin.BaseURL+"/support/organizations")
	assert.Equal(t, http.StatusUnauthorized, anon.StatusCode)

	_, cb := e.login(t, b, creds)
	require.Equal(t, http.StatusFound, cb.StatusCode, cb.Body)
	assert.Equal(t, e.srv.URL+"/", cb.Location())
	sid := cookieValue(t, b, e.srv.URL, "__Host-support-sid")
	require.Len(t, sid, 43, "случайные 256 бит, а не токен")
	assert.Empty(t, cookieValue(t, b, e.srv.URL, "__Host-sid"), "кука веб-клиента не затронута")
	assert.NotContains(t, cb.Body+strings.Join(cb.Header.Values("Set-Cookie"), "\n"), "eyJ", "токен (JWT) в ответе")

	list := b.Get(t, e.srv.URL+httpin.BaseURL+"/support/organizations")
	require.Equal(t, http.StatusOK, list.StatusCode, list.Body)
	assert.Contains(t, list.Body, `"name":"Школа № 42"`)
	assert.Contains(t, list.Body, `"plan":"basic"`)
	assert.Contains(t, list.Body, `"status":"active"`)
	assert.Contains(t, list.Body, `"deviceCount":4`)

	// Повторный вход — снова пароль и код, а не молчаливое
	// переиспользование сессии Keycloak.
	again, cb2 := e.login(t, b, creds)
	assert.Contains(t, again.Body, `name="password"`, "Keycloak спрашивает пароль снова")
	require.Equal(t, http.StatusFound, cb2.StatusCode)
	assert.NotEqual(t, sid, cookieValue(t, b, e.srv.URL, "__Host-support-sid"), "новый вход — новая сессия")

	logout := func(withCSRF bool) testkit.Page {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.srv.URL+httpin.BaseURL+"/auth/logout", http.NoBody)
		require.NoError(t, err)
		req.Header.Set("Origin", e.srv.URL)
		if withCSRF {
			req.Header.Set(session.CSRFHeader, cookieValue(t, b, e.srv.URL, "__Host-support-csrf"))
		}
		return b.Do(t, req)
	}
	assert.Equal(t, http.StatusForbidden, logout(false).StatusCode, "без X-CSRF-Token")
	out := logout(true)
	require.Equal(t, http.StatusNoContent, out.StatusCode, out.Body)
	after := b.Get(t, e.srv.URL+httpin.BaseURL+"/support/organizations")
	assert.Equal(t, http.StatusUnauthorized, after.StatusCode, "после выхода — снова вход")
}

// Сотрудник области alveola-platform без роли platform:support входит
// (пароль и код), но перечня организаций не получает — 403; порт
// организаций не вызывается.
func TestConsole_StaffWithoutRoleForbidden(t *testing.T) {
	t.Parallel()
	e := newConsoleEnv(t)
	creds := e.staffUser(t)
	b := testkit.NewBrowser(t)
	_, cb := e.login(t, b, creds)
	require.Equal(t, http.StatusFound, cb.StatusCode, cb.Body)
	list := b.Get(t, e.srv.URL+httpin.BaseURL+"/support/organizations")
	assert.Equal(t, http.StatusForbidden, list.StatusCode, list.Body)
}
