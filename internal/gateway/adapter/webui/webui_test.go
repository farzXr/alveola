package webui_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/gateway/adapter/webui"
)

// dist — сборка веб-клиента в миниатюре: точка входа, сервис-воркер,
// манифест, иконка и файл с хешем в assets/ (R0.9.7).
func dist() fstest.MapFS {
	mod := time.Date(2026, 10, 4, 3, 0, 0, 0, time.UTC)
	file := func(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s), ModTime: mod} }
	return fstest.MapFS{
		"index.html":               file("<!doctype html><title>Alveola</title>"),
		"sw.js":                    file("self.addEventListener('install',()=>{})"),
		"manifest.webmanifest":     file(`{"name":"Alveola","start_url":"/"}`),
		"icons/icon-192.png":       file("\x89PNG\r\n\x1a\n"),
		"assets/index-AbC123.js":   file("console.log(1)"),
		"assets/vendor-AbC123.css": file("body{}"),
	}
}

func get(t *testing.T, h http.Handler, method, target string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Сервис-воркер: перепроверка при каждом обращении (иначе новая версия
// дойдёт до пользователя только по истечении срока кэша) и тип
// JavaScript — браузер не регистрирует воркер с иным типом.
func TestServiceWorkerNotCached(t *testing.T) {
	rec := get(t, webui.Handler(dist(), slog.New(slog.DiscardHandler)), http.MethodGet, "/sw.js")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "no-cache", rec.Header().Get("Cache-Control"))
	assert.Equal(t, "text/javascript; charset=utf-8", rec.Header().Get("Content-Type"))
	assert.Equal(t, "self.addEventListener('install',()=>{})", rec.Body.String())
}

// Манифест — application/manifest+json: с иным типом браузер манифест
// не признаёт, и установка на домашний экран недоступна.
func TestManifestType(t *testing.T) {
	rec := get(t, webui.Handler(dist(), slog.New(slog.DiscardHandler)), http.MethodGet, "/manifest.webmanifest")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/manifest+json", rec.Header().Get("Content-Type"))
	assert.Equal(t, "no-cache", rec.Header().Get("Cache-Control"))
}

// Файлы с хешем содержимого — кэш на год, неизменяемые; остальные —
// с перепроверкой.
func TestCachePolicy(t *testing.T) {
	h := webui.Handler(dist(), slog.New(slog.DiscardHandler))
	for path, want := range map[string]string{
		"/assets/index-AbC123.js":   "public, max-age=31536000, immutable",
		"/assets/vendor-AbC123.css": "public, max-age=31536000, immutable",
		"/icons/icon-192.png":       "no-cache",
		"/":                         "no-cache",
		"/index.html":               "no-cache",
	} {
		rec := get(t, h, http.MethodGet, path)
		require.Equal(t, http.StatusOK, rec.Code, path)
		assert.Equal(t, want, rec.Header().Get("Cache-Control"), path)
	}
	assert.Equal(t, "text/css; charset=utf-8", get(t, h, http.MethodGet, "/assets/vendor-AbC123.css").Header().Get("Content-Type"))
	assert.Equal(t, "image/png", get(t, h, http.MethodGet, "/icons/icon-192.png").Header().Get("Content-Type"))
}

// Маршрут клиента без расширения — index.html (страницу строит SPA);
// отсутствующий файл с расширением — 404, а не страница: иначе
// сервис-воркер сохранил бы HTML под именем скрипта.
func TestSPAFallback(t *testing.T) {
	h := webui.Handler(dist(), slog.New(slog.DiscardHandler))
	for _, path := range []string{"/devices/01a105cf-08b0-75fc-9f63-4b0ca2e64165", "/invitations/abc", "/alerts"} {
		rec := get(t, h, http.MethodGet, path)
		require.Equal(t, http.StatusOK, rec.Code, path)
		assert.Equal(t, "text/html; charset=utf-8", rec.Header().Get("Content-Type"), path)
		assert.Equal(t, "no-cache", rec.Header().Get("Cache-Control"), path)
		assert.Contains(t, rec.Body.String(), "<title>Alveola</title>", path)
	}
	for _, path := range []string{"/assets/index-OLD999.js", "/favicon.ico", "/icons/missing.png"} {
		assert.Equal(t, http.StatusNotFound, get(t, h, http.MethodGet, path).Code, path)
	}
}

// Пути API клиент не обслуживает: неизвестная операция — 404, а не
// страница клиента с кодом 200.
func TestAPIPathsNotServed(t *testing.T) {
	h := webui.Handler(dist(), slog.New(slog.DiscardHandler))
	for _, path := range []string{"/api", "/api/v1/unknown", "/api/v1/organizations/x/nothing"} {
		rec := get(t, h, http.MethodGet, path)
		assert.Equal(t, http.StatusNotFound, rec.Code, path)
		assert.NotContains(t, rec.Body.String(), "<title>", path)
	}
}

// Заголовки безопасности — на каждом ответе.
func TestSecurityHeaders(t *testing.T) {
	h := webui.Handler(dist(), slog.New(slog.DiscardHandler))
	for _, path := range []string{"/", "/sw.js", "/assets/index-AbC123.js", "/devices"} {
		rec := get(t, h, http.MethodGet, path)
		assert.Equal(t, webui.CSP, rec.Header().Get("Content-Security-Policy"), path)
		assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"), path)
		assert.Equal(t, "DENY", rec.Header().Get("X-Frame-Options"), path)
		assert.Equal(t, "same-origin", rec.Header().Get("Referrer-Policy"), path)
	}
	assert.Contains(t, webui.CSP, "frame-ancestors 'none'")
	assert.NotContains(t, webui.CSP, "unsafe-eval")
}

// Перепроверка: If-Modified-Since с временем файла — 304 без тела;
// HEAD — заголовки без тела; изменяющий метод — 405.
func TestConditionalHeadAndMethods(t *testing.T) {
	h := webui.Handler(dist(), slog.New(slog.DiscardHandler))
	rec := get(t, h, http.MethodGet, "/sw.js", "If-Modified-Since", "Sun, 04 Oct 2026 03:00:00 GMT")
	assert.Equal(t, http.StatusNotModified, rec.Code)
	assert.Empty(t, rec.Body.String())

	rec = get(t, h, http.MethodHead, "/manifest.webmanifest")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/manifest+json", rec.Header().Get("Content-Type"))
	assert.Empty(t, rec.Body.String())

	rec = get(t, h, http.MethodPost, "/")
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
	assert.Equal(t, "GET, HEAD", rec.Header().Get("Allow"))
}

// Выход за корень сборки невозможен: путь очищается до поиска файла.
func TestNoTraversal(t *testing.T) {
	h := webui.Handler(dist(), slog.New(slog.DiscardHandler))
	rec := get(t, h, http.MethodGet, "/../../etc/passwd")
	// Очищенный путь /etc/passwd без файла и с расширением — нет; без
	// расширения — маршрут клиента, то есть index.html, а не файл ОС.
	assert.Contains(t, rec.Body.String(), "<title>Alveola</title>")
}

func TestCheck(t *testing.T) {
	require.NoError(t, webui.Check(dist()))
	err := webui.Check(fstest.MapFS{"sw.js": &fstest.MapFile{Data: []byte("x")}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "index.html")
}
