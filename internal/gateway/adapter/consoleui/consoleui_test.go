package consoleui_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/gateway/adapter/consoleui"
)

// reply — ответ обработчика: код, заголовки и тело.
type reply struct {
	StatusCode int
	Header     http.Header
}

func get(t *testing.T, method, path string) (reply, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	consoleui.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, path, http.NoBody))
	body, err := io.ReadAll(rec.Body)
	require.NoError(t, err)
	return reply{StatusCode: rec.Code, Header: rec.Header()}, string(body)
}

// Страница консоли: «/» — index.html со строгой политикой содержимого,
// без кэширования и встраивания во фрейм; сценарии и стили — свои файлы.
func TestHandler_ServesConsole(t *testing.T) {
	t.Parallel()
	resp, body := get(t, http.MethodGet, "/")
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/html; charset=utf-8", resp.Header.Get("Content-Type"))
	assert.Equal(t, consoleui.CSP, resp.Header.Get("Content-Security-Policy"))
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	assert.Equal(t, "DENY", resp.Header.Get("X-Frame-Options"))
	assert.Contains(t, body, "Консоль поддержки")
	for _, src := range regexp.MustCompile(`(?:src|href)="(/[^"]+)"`).FindAllStringSubmatch(body, -1) {
		r, _ := get(t, http.MethodGet, src[1])
		assert.Equal(t, http.StatusOK, r.StatusCode, "файл страницы %s раздаётся", src[1])
	}
	js, _ := get(t, http.MethodGet, "/console.js")
	assert.Equal(t, "text/javascript; charset=utf-8", js.Header.Get("Content-Type"))
	head, rest := get(t, http.MethodHead, "/")
	assert.Equal(t, http.StatusOK, head.StatusCode)
	assert.Empty(t, rest)
}

// Политика содержимого исполняет только сценарии своего источника, и
// страница её не нарушает: ни встроенных сценариев, ни обработчиков в
// атрибутах, ни встроенных стилей.
func TestHandler_NoInlineCode(t *testing.T) {
	t.Parallel()
	assert.Contains(t, consoleui.CSP, "script-src 'self'")
	assert.NotContains(t, consoleui.CSP, "unsafe-inline")
	_, body := get(t, http.MethodGet, "/")
	assert.NotRegexp(t, `<script>`, body)
	assert.NotRegexp(t, `\son[a-z]+=`, body)
	assert.NotContains(t, body, "style=")
	for _, name := range []string{"/console.js", "/orgs.js", "/audit.js", "/devices.js", "/rebind.js"} {
		_, js := get(t, http.MethodGet, name)
		assert.NotContains(t, js, "innerHTML", "%s: данные организаций — только textContent", name)
	}
}

// Неизвестные файлы, пути API и чужие расширения — 404; изменяющие
// методы — 405.
func TestHandler_NotFound(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/nope.js", "/api/v1/support/organizations", "/static/index.html", "/../go.mod", "/embed.go"} {
		resp, _ := get(t, http.MethodGet, path)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode, path)
	}
	resp, _ := get(t, http.MethodPost, "/")
	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
	assert.True(t, strings.Contains(resp.Header.Get("Allow"), "GET"))
}
