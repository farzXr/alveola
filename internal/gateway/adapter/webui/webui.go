// Package webui — раздача собранного веб-клиента (SPA и PWA, R0.9) с
// того же источника, что клиентский API и BFF (R0.10.5).
//
// SPA и Gateway обязаны быть на одном источнике: сессия — кука
// __Host-sid без домена, и CORS не нужен вовсе (13a-technology-stack.md,
// раздел 9.2; C4 L4 10a/03). Поэтому сборку apps/web/dist раздаёт сам
// процесс serve на клиентском слушателе, а не отдельный сервер: образ —
// один артефакт, и переключение синего-зелёного развёртывания меняет
// клиент и API вместе (веб-клиент не встретит API другой версии).
//
// Заголовки — по требованиям PWA (R0.9.7):
//   - sw.js и всё, что не лежит в assets/, — Cache-Control: no-cache:
//     браузер перепроверяет файл при каждом обращении, и новая версия
//     сервис-воркера и index.html доходит до пользователя без ожидания
//     срока кэша;
//   - assets/ — имена с хешем содержимого (Vite): public, max-age на год,
//     immutable;
//   - manifest.webmanifest — application/manifest+json (иначе браузер не
//     признаёт манифест, и установка на домашний экран недоступна);
//   - CSP, nosniff, запрет встраивания во фрейм — на каждом ответе.
//
// Путь без расширения, которого нет среди файлов, — маршрут клиента
// (/devices/…, /invitations/:token): отдаётся index.html. Путь с
// расширением, которого нет, — 404: иначе сервис-воркер закэшировал бы
// index.html под именем скрипта. Пути /api/ сюда не попадают никогда —
// неизвестная операция API остаётся 404, а не страницей клиента.
package webui

import (
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"
)

// IndexFile — точка входа SPA в каталоге сборки.
const IndexFile = "index.html"

// CSP — политика содержимого страниц клиента: только свой источник;
// inline-стили допускаются (атрибуты style компонентов Mantine и uPlot),
// inline-скриптов нет. Вход и выход — переходы браузера на Keycloak, их
// CSP не ограничивает.
const CSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; font-src 'self'; connect-src 'self'; worker-src 'self'; manifest-src 'self'; " +
	"object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

const (
	cacheRevalidate = "no-cache"
	cacheImmutable  = "public, max-age=31536000, immutable"
)

// contentTypes — типы по расширению. Явная таблица, а не
// mime.TypeByExtension: тот зависит от таблиц ОС (в distroless их нет), и
// .webmanifest в нём не значится.
var contentTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".json":        "application/json",
	".webmanifest": "application/manifest+json",
	".png":         "image/png",
	".svg":         "image/svg+xml",
	".ico":         "image/x-icon",
	".woff2":       "font/woff2",
	".txt":         "text/plain; charset=utf-8",
	".map":         "application/json",
}

// Handler раздаёт файлы fsys (корень — каталог сборки apps/web/dist).
func Handler(fsys fs.FS, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		clean := path.Clean("/" + r.URL.Path)
		if clean == "/api" || strings.HasPrefix(clean, "/api/") {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(clean, "/")
		if name == "" {
			name = IndexFile
		}
		f, info, err := open(fsys, name)
		if err != nil && path.Ext(name) == "" {
			// Маршрут клиента: страницу строит SPA.
			name = IndexFile
			f, info, err = open(fsys, name)
		}
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer func() {
			if err := f.Close(); err != nil {
				logger.WarnContext(r.Context(), "webui: файл сборки не закрылся", "file", name, "err", err)
			}
		}()
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", CSP)
		if strings.HasPrefix(name, "assets/") {
			h.Set("Cache-Control", cacheImmutable)
		} else {
			h.Set("Cache-Control", cacheRevalidate)
		}
		if ct, ok := contentTypes[path.Ext(name)]; ok {
			h.Set("Content-Type", ct)
		}
		rs, ok := f.(io.ReadSeeker)
		if !ok {
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		http.ServeContent(w, r, name, info.ModTime().Truncate(time.Second), rs)
	})
}

// open открывает обычный файл; каталог — как отсутствующий файл.
func open(fsys fs.FS, name string) (fs.File, fs.FileInfo, error) {
	f, err := fsys.Open(name)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		return nil, nil, errors.Join(err, f.Close())
	}
	if info.IsDir() {
		return nil, nil, errors.Join(fs.ErrNotExist, f.Close())
	}
	return f, info, nil
}

// Check проверяет каталог сборки при запуске (fail-fast, 11-cicd, раздел
// 5.1): без index.html клиент не откроется, и лучше не подняться, чем
// отдавать 404 на главной странице.
func Check(fsys fs.FS) error {
	if _, err := fs.Stat(fsys, IndexFile); err != nil {
		return errors.New("webui: в каталоге сборки нет " + IndexFile + ": " + err.Error())
	}
	return nil
}
