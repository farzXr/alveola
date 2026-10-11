//go:build integration

package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// webDist — каталог сборки веб-клиента в миниатюре (apps/web/dist).
func webDist(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"index.html":           "<!doctype html><title>Alveola</title>",
		"sw.js":                "self.addEventListener('install',()=>{})",
		"manifest.webmanifest": `{"name":"Alveola"}`,
		"assets/index-AbC.js":  "console.log(1)",
	} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}
	return dir
}

// R0.10.5: клиентский слушатель раздаёт веб-клиент с того же источника,
// что API и BFF, — с заголовками PWA; операции API и неизвестные пути
// /api/ ведут себя как прежде.
func TestServe_WebClient(t *testing.T) {
	a := setEnv(t)
	t.Setenv("ALVEOLA_HTTP__WEB_DIR", webDist(t))
	done := startRun(t, a)
	t.Cleanup(func() {
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(20 * time.Second):
			t.Error("приложение не остановилось")
		}
	})
	base := "http://" + a.public

	// fetch — код ответа, заголовки и тело (тело закрывается здесь же).
	type page struct {
		StatusCode int
		Header     http.Header
	}
	fetch := func(path string) (page, string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+path, http.NoBody)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return page{StatusCode: resp.StatusCode, Header: resp.Header}, string(b)
	}

	resp, body := fetch("/")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, body, "<title>Alveola</title>")
	assert.Equal(t, "text/html; charset=utf-8", resp.Header.Get("Content-Type"))

	resp, _ = fetch("/sw.js")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "no-cache", resp.Header.Get("Cache-Control"), "сервис-воркер перепроверяется при каждом обращении")
	assert.Equal(t, "text/javascript; charset=utf-8", resp.Header.Get("Content-Type"))

	resp, _ = fetch("/manifest.webmanifest")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "application/manifest+json", resp.Header.Get("Content-Type"))

	resp, _ = fetch("/assets/index-AbC.js")
	assert.Equal(t, "public, max-age=31536000, immutable", resp.Header.Get("Cache-Control"))

	resp, body = fetch("/devices/01a105cf-08b0-75fc-9f63-4b0ca2e64165")
	require.Equal(t, http.StatusOK, resp.StatusCode, "маршрут клиента — страница SPA")
	assert.Contains(t, body, "<title>Alveola</title>")

	resp, body = fetch("/api/v1/no-such-operation")
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	assert.NotContains(t, body, "<title>", "неизвестная операция API — не страница клиента")

	resp, _ = fetch("/api/v1/me")
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "операции API обслуживаются как прежде")
}

// Каталог без index.html — отказ запуска, а не 404 на главной странице
// (fail-fast, 11-cicd-and-environments.md, раздел 5.1).
func TestServe_WebClientWithoutIndex(t *testing.T) {
	setEnv(t)
	t.Setenv("ALVEOLA_HTTP__WEB_DIR", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	err := run(ctx, []string{"serve"}, io.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "index.html")
}
