//go:build integration

package httpin_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/adapter/oidcclient"
	"alveola/internal/gateway/adapter/sessionstore"
	"alveola/internal/gateway/app/session"
	"alveola/internal/gateway/app/tenantctx"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/testkit"
	aggmocks "alveola/internal/telemetry/aggregation/port/mocks"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// bffEnv — клиентский API с входом через BFF против настоящих Keycloak
// (области deploy/keycloak) и Redis: тот же набор функций, что собирает
// cmd/alveola (newSessions, newPublicServer).
type bffEnv struct {
	kc    testkit.KeycloakServer
	srv   *httptest.Server
	redis *redis.Client
}

func newBFFEnv(t *testing.T) *bffEnv {
	t.Helper()
	kc := testkit.Keycloak(t)
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	redirect := srv.URL + httpin.BaseURL + "/auth/callback"
	kc.Admin().AllowRedirect(t, testkit.KeycloakClientRealm, testkit.KeycloakBFFClient, redirect)
	cfg := config.OIDC{
		IssuerURL: kc.Issuer(testkit.KeycloakClientRealm), ClientID: testkit.KeycloakBFFClient,
		ClientSecret: config.Secret(kc.BFFClientSecret), RedirectURL: redirect,
	}
	a, err := authn.New(cfg)
	require.NoError(t, err)
	exchanger, err := oidcclient.New(cfg, nil)
	require.NoError(t, err)
	cipher, err := crypto.New([]byte("0123456789abcdef0123456789abcdef"))
	require.NoError(t, err)
	logger := slog.New(slog.DiscardHandler)
	pw := problem.New(logger)
	m := session.NewManager(sessionstore.New(rdb, cipher), exchanger, a, clock.System{}, time.Hour, logger)
	cookies := session.NewCookies(config.Session{CookieName: "__Host-sid", TTL: time.Hour, Secure: true})
	tenants := tenantmocks.NewTenant(t)
	tenants.EXPECT().GetTenant(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetTenantRequest) (tenantport.GetTenantResponse, error) {
			return tenantport.GetTenantResponse{Tenant: tenantport.TenantInfo{TenantID: req.TenantID, Name: "Школа", Status: tenantport.StatusTrial}}, nil
		}).Maybe()
	bff := httpin.NewBFF(m, cookies, pw)
	httpin.Register(mux, httpin.NewServer(httpin.Deps{Telemetry: aggmocks.NewTelemetryAggregation(t), Tenants: tenants, Sessions: m}), pw, logger, httpin.Options{
		Auth:   session.Middleware(m, cookies, []string{srv.URL}, authn.Middleware(a, pw, authn.RealmClient), pw),
		Tenant: tenantctx.NewBinder(tenants, clock.System{}, time.Minute, logger).Middleware(pw),
		Public: bff.Public(),
		Custom: bff.Custom(),
	})
	return &bffEnv{kc: kc, srv: srv, redis: rdb}
}

// login проходит вход: /auth/login → страница Keycloak → /auth/callback.
// Возвращает ответ на возврат (перенаправление на returnTo с куками).
func (e *bffEnv) login(t *testing.T, b *testkit.Browser, c testkit.Credentials, returnTo string) testkit.Page {
	t.Helper()
	start := b.Get(t, e.srv.URL+httpin.BaseURL+"/auth/login?returnTo="+url.QueryEscape(returnTo))
	require.Equal(t, http.StatusFound, start.StatusCode, start.Body)
	require.True(t, strings.HasPrefix(start.Location(), e.kc.Issuer(testkit.KeycloakClientRealm)+"/protocol/openid-connect/auth?"))
	assert.Contains(t, start.Location(), "code_challenge_method=S256", "PKCE")
	back := b.Login(t, e.kc, start, c)
	require.True(t, strings.HasPrefix(back.Location(), e.srv.URL+httpin.BaseURL+"/auth/callback?"), back.Location())
	return b.Get(t, back.Location())
}

func cookieValue(t *testing.T, b *testkit.Browser, rawURL, name string) string {
	t.Helper()
	for _, c := range b.Cookies(t, rawURL) {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

func (e *bffEnv) mutate(t *testing.T, b *testkit.Browser, path string, csrf bool) testkit.Page {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.srv.URL+path, http.NoBody)
	require.NoError(t, err)
	req.Header.Set("Origin", e.srv.URL)
	if csrf {
		req.Header.Set(session.CSRFHeader, cookieValue(t, b, e.srv.URL, "__Host-csrf"))
	}
	return b.Do(t, req)
}

// US-103: вход создаёт серверную сессию, токен в браузер не передаётся;
// выход удаляет сессию (и сессию Keycloak), повторное обращение требует
// входа заново.
func TestBFF_US103_LoginLogout(t *testing.T) {
	t.Parallel()
	e := newBFFEnv(t)
	email := "user-" + uuid.NewString()[:8] + "@example.test"
	const password = "Пароль-пользователя-1" //nolint:gosec // пароль учётной записи тестового Keycloak
	sub := e.kc.Admin().CreateUser(t, testkit.KeycloakClientRealm, testkit.KeycloakUser{
		Email: email, Password: password, EmailVerified: true, FirstName: "Анна", LastName: "Смирнова",
	})
	b := testkit.NewBrowser(t)
	cb := e.login(t, b, testkit.Credentials{Email: email, Password: password}, "/devices")

	// Вход: перенаправление на returnTo, куки сессии и CSRF, токенов нет
	// ни в теле, ни в куках, ни в заголовках.
	require.Equal(t, http.StatusFound, cb.StatusCode, cb.Body)
	assert.Equal(t, e.srv.URL+"/devices", cb.Location())
	assert.Equal(t, "no-store", cb.Header.Get("Cache-Control"))
	cookies := b.Cookies(t, e.srv.URL)
	require.Len(t, cookies, 2, "только __Host-sid и __Host-csrf")
	sid := cookieValue(t, b, e.srv.URL, "__Host-sid")
	require.Len(t, sid, 43, "случайные 256 бит, а не токен")
	assert.NotContains(t, sid, ".", "не JWT")
	setCookie := strings.Join(cb.Header.Values("Set-Cookie"), "\n")
	assert.Contains(t, setCookie, "__Host-sid="+sid+"; Path=/; Max-Age=3600; HttpOnly; Secure; SameSite=Lax")
	assert.NotContains(t, cb.Body+setCookie, "eyJ", "токен (JWT) в ответе")

	// Сессия действует: /me — субъект из сессии.
	me := b.Get(t, e.srv.URL+httpin.BaseURL+"/me")
	require.Equal(t, http.StatusOK, me.StatusCode, me.Body)
	assert.Contains(t, me.Body, `"userId":"`+sub+`"`)
	assert.Contains(t, me.Body, `"email":"`+email+`"`)
	assert.Contains(t, me.Body, `"displayName":"Анна Смирнова"`)
	assert.NotContains(t, me.Body, "eyJ")
	assert.Len(t, kcSessions(t, e.kc, sub), 1, "сессия Keycloak открыта")

	// Изменяющий запрос без X-CSRF-Token отвергается и сессию не трогает.
	forged := e.mutate(t, b, httpin.BaseURL+"/auth/logout", false)
	assert.Equal(t, http.StatusForbidden, forged.StatusCode)

	// Выход: 204, куки очищены, сессия удалена в Redis и в Keycloak.
	out := e.mutate(t, b, httpin.BaseURL+"/auth/logout", true)
	require.Equal(t, http.StatusNoContent, out.StatusCode, out.Body)
	assert.Contains(t, strings.Join(out.Header.Values("Set-Cookie"), "\n"), "__Host-sid=; Path=/; Max-Age=0")
	n, err := e.redis.Exists(t.Context(), "alveola:session:"+sid).Result()
	require.NoError(t, err)
	assert.Zero(t, n, "серверная сессия удалена")
	assert.Empty(t, kcSessions(t, e.kc, sub), "сессия Keycloak завершена")

	// Повторное обращение требует входа заново — и с прежней кукой тоже.
	me = b.Get(t, e.srv.URL+httpin.BaseURL+"/me")
	assert.Equal(t, http.StatusUnauthorized, me.StatusCode)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.srv.URL+httpin.BaseURL+"/me", http.NoBody)
	require.NoError(t, err)
	req.AddCookie(&http.Cookie{Name: "__Host-sid", Value: sid}) //nolint:gosec // кука запроса, а не ответа
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "старый идентификатор сессии недействителен")
}

// Возврат с уже использованным state отвергается (одноразовый запрос
// авторизации), новый вход выдаёт новый идентификатор сессии (защита от
// фиксации), путь возврата — только относительный.
func TestBFF_StateReplayAndFixation(t *testing.T) {
	t.Parallel()
	e := newBFFEnv(t)
	email := "user-" + uuid.NewString()[:8] + "@example.test"
	const password = "Пароль-пользователя-2" //nolint:gosec // пароль учётной записи тестового Keycloak
	e.kc.Admin().CreateUser(t, testkit.KeycloakClientRealm, testkit.KeycloakUser{Email: email, Password: password, EmailVerified: true})
	creds := testkit.Credentials{Email: email, Password: password}
	b := testkit.NewBrowser(t)

	start := b.Get(t, e.srv.URL+httpin.BaseURL+"/auth/login")
	back := b.Login(t, e.kc, start, creds)
	first := b.Get(t, back.Location())
	require.Equal(t, http.StatusFound, first.StatusCode)
	assert.Equal(t, e.srv.URL+"/", first.Location(), "returnTo по умолчанию")
	sid1 := cookieValue(t, b, e.srv.URL, "__Host-sid")

	replay := b.Get(t, back.Location())
	assert.Equal(t, http.StatusBadRequest, replay.StatusCode, "повторный возврат с тем же state")

	// Повторный вход в том же браузере (сессия Keycloak жива — без формы).
	second := e.login(t, b, creds, "/alerts")
	require.Equal(t, http.StatusFound, second.StatusCode)
	sid2 := cookieValue(t, b, e.srv.URL, "__Host-sid")
	assert.NotEqual(t, sid1, sid2, "новый идентификатор после входа")
	n, err := e.redis.Exists(t.Context(), "alveola:session:"+sid1).Result()
	require.NoError(t, err)
	assert.Zero(t, n, "прежняя сессия браузера удалена")

	for _, rt := range []string{"https://evil.example/", "//evil.example"} {
		p := b.Get(t, e.srv.URL+httpin.BaseURL+"/auth/login?returnTo="+url.QueryEscape(rt))
		assert.Equal(t, http.StatusBadRequest, p.StatusCode, rt)
	}
}

// kcSessions — сессии пользователя в Keycloak (административный API).
func kcSessions(t *testing.T, kc testkit.KeycloakServer, userID string) []map[string]any {
	t.Helper()
	resp := kc.Token(t, "master", url.Values{
		"grant_type": {"password"}, "client_id": {"admin-cli"},
		"username": {kc.AdminUser}, "password": {kc.AdminPassword},
	})
	token, _ := resp["access_token"].(string) //nolint:errcheck // пустой токен уронит запрос ниже
	var out []map[string]any
	testkit.KeycloakRequest(t, kc.BaseURL, token, http.MethodGet,
		"/admin/realms/"+testkit.KeycloakClientRealm+"/users/"+userID+"/sessions", nil, http.StatusOK).Decode(t, &out)
	return out
}
