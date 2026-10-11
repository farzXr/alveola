package session_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/gateway/app/session"
	"alveola/internal/platform/config"
)

// reqCookie — кука запроса теста (атрибуты Secure и HttpOnly у куки
// запроса не передаются — они есть только в Set-Cookie).
func reqCookie(name, value string) *http.Cookie {
	return &http.Cookie{Name: name, Value: value} //nolint:gosec // кука запроса, а не ответа
}

func defaultCookies() session.Cookies {
	return session.NewCookies(config.Session{CookieName: "__Host-sid", TTL: 8 * time.Hour, Secure: true})
}

// Атрибуты кук — схема bffSession контракта: кука сессии HttpOnly,
// обе — Secure, SameSite=Lax, Path=/, без Domain (иначе браузер отверг
// бы префикс __Host-); кука CSRF читается сценарием веб-клиента.
func TestCookies_Set(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	defaultCookies().Set(rec, session.Session{ID: "sid-value", CSRFToken: "csrf-value"}) //nolint:gosec // значения теста
	got := map[string]*http.Cookie{}
	for _, c := range rec.Result().Cookies() { //nolint:bodyclose // у ответа рекордера тела для закрытия нет
		got[c.Name] = c
	}
	sid, csrf := got["__Host-sid"], got["__Host-csrf"]
	require.NotNil(t, sid)
	require.NotNil(t, csrf)
	assert.Equal(t, "sid-value", sid.Value)
	assert.True(t, sid.HttpOnly)
	assert.Equal(t, "csrf-value", csrf.Value)
	assert.False(t, csrf.HttpOnly, "веб-клиент читает куку CSRF")
	for _, c := range []*http.Cookie{sid, csrf} {
		assert.True(t, c.Secure, c.Name)
		assert.Equal(t, http.SameSiteLaxMode, c.SameSite, c.Name)
		assert.Equal(t, "/", c.Path, c.Name)
		assert.Empty(t, c.Domain, c.Name)
		assert.Equal(t, int((8 * time.Hour).Seconds()), c.MaxAge, c.Name)
	}
	assert.NotContains(t, strings.Join(rec.Header().Values("Set-Cookie"), "\n"), "Domain=")
}

// Без Secure (только dev) кука CSRF теряет префикс __Host-: с ним браузер
// куку без Secure не принимает.
func TestCookies_InsecureDevNames(t *testing.T) {
	t.Parallel()
	c := session.NewCookies(config.Session{CookieName: "sid", TTL: time.Hour, Secure: false})
	assert.Equal(t, "csrf", c.CSRFName)
	assert.False(t, c.Secure)
}

func TestCookies_Clear(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	defaultCookies().Clear(rec)
	for _, c := range rec.Result().Cookies() { //nolint:bodyclose // у ответа рекордера тела для закрытия нет
		assert.Empty(t, c.Value, c.Name)
		assert.Negative(t, c.MaxAge, c.Name)
	}
}

// Изменяющий запрос с кукой сессии: источник — из разрешённых, заголовок
// X-CSRF-Token — тот же, что в куке и в сессии. Безопасные методы не
// проверяются.
func TestCheckCSRF(t *testing.T) {
	t.Parallel()
	c := defaultCookies()
	s := session.Session{ID: "sid", CSRFToken: "tok"}
	origins := []string{"https://app.example"}
	req := func(method, origin, header, cookie string) *http.Request {
		r := httptest.NewRequestWithContext(t.Context(), method, "https://app.example/api/v1/auth/logout", http.NoBody)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if header != "" {
			r.Header.Set(session.CSRFHeader, header)
		}
		if cookie != "" {
			r.AddCookie(reqCookie("__Host-csrf", cookie))
		}
		return r
	}
	assert.NoError(t, c.CheckCSRF(req(http.MethodGet, "", "", ""), s, origins), "GET не проверяется")
	assert.NoError(t, c.CheckCSRF(req(http.MethodPost, "https://app.example", "tok", "tok"), s, origins))
	for name, r := range map[string]*http.Request{
		"чужой источник":         req(http.MethodPost, "https://evil.example", "tok", "tok"),
		"нет Origin":             req(http.MethodPost, "", "tok", "tok"),
		"нет заголовка":          req(http.MethodDelete, "https://app.example", "", "tok"),
		"нет куки":               req(http.MethodPut, "https://app.example", "tok", ""),
		"заголовок не как кука":  req(http.MethodPatch, "https://app.example", "tok", "other"),
		"кука подменена целиком": req(http.MethodPost, "https://app.example", "forged", "forged"),
	} {
		assert.Error(t, c.CheckCSRF(r, s, origins), name)
	}
}

// Разрешённые источники — внешний адрес и адрес возврата, без повторов.
func TestOrigins(t *testing.T) {
	t.Parallel()
	cfg := config.Config{
		HTTP: config.HTTP{PublicBaseURL: "http://localhost:5173"},
		OIDC: config.OIDC{RedirectURL: "http://localhost:5173/api/v1/auth/callback"},
	}
	assert.Equal(t, []string{"http://localhost:5173"}, session.Origins(cfg))
	cfg.OIDC.RedirectURL = "https://api.alveola.ru/api/v1/auth/callback"
	assert.Equal(t, []string{"http://localhost:5173", "https://api.alveola.ru"}, session.Origins(cfg))
}

// Куки консоли поддержки (R1.4.1) называются иначе, чем куки веб-клиента:
// куки не различают порт, и вход в консоль на том же хосте иначе затёр бы
// сессию веб-клиента. Без Secure (только dev) — имена без префикса
// __Host-.
func TestConsoleCookies(t *testing.T) {
	t.Parallel()
	c := session.NewConsoleCookies(config.Session{CookieName: "__Host-sid", TTL: 8 * time.Hour, Secure: true})
	assert.Equal(t, "__Host-support-sid", c.SessionName)
	assert.Equal(t, "__Host-support-csrf", c.CSRFName)
	assert.NotEqual(t, defaultCookies().SessionName, c.SessionName)
	assert.True(t, c.Secure)
	dev := session.NewConsoleCookies(config.Session{CookieName: "sid", TTL: time.Hour})
	assert.Equal(t, "support-sid", dev.SessionName)
	assert.Equal(t, "support-csrf", dev.CSRFName)
}

// Источник изменяющих запросов консоли — источник адреса возврата входа
// в консоль; без него — ни одного (изменяющие запросы с кукой
// отвергаются).
func TestConsoleOrigins(t *testing.T) {
	t.Parallel()
	cfg := config.Config{OIDC: config.OIDC{PlatformRedirectURL: "http://LOCALHOST:8001/api/v1/auth/callback"}}
	assert.Equal(t, []string{"http://localhost:8001"}, session.ConsoleOrigins(cfg))
	assert.Empty(t, session.ConsoleOrigins(config.Config{}))
}
