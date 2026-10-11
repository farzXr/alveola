// Package consoleui — страница консоли поддержки (R1.4): минимальный
// веб-интерфейс сотрудника платформы на слушателе консоли
// (http.support_addr), отдельный от веб-клиента организаций.
//
// Почему отдельная страница, а не раздел SPA apps/web: консоль — другой
// периметр (T-71, M-69). Сборка клиента раздаётся с клиентского
// слушателя и кэшируется сервис-воркером на устройствах пользователей
// организаций; код консоли в ней означал бы, что описание
// административных операций уходит каждому клиенту, а ошибка маршрутизации
// SPA открывает их на публичном хосте. Здесь — несколько статических
// файлов без сборки и сторонних библиотек, встроенных в бинарь (embed):
// их меньше, чем зависимостей одного компонента UI, и консоль не зависит
// от конвейера pnpm.
//
// Страница работает только через API консоли того же источника
// (/api/v1/support/**, вход — /api/v1/auth/* слушателя консоли) с
// сессией BFF: токен сотрудника в браузер не попадает.
package consoleui

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed static
var static embed.FS

// CSP — политика содержимого страницы консоли: только свой источник, без
// inline-скриптов и inline-стилей, без встраивания во фрейм. Вход —
// переход браузера на Keycloak, его CSP не ограничивает.
const CSP = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; " +
	"base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// contentTypes — типы файлов страницы (явная таблица: в distroless нет
// таблиц MIME ОС).
var contentTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".css":  "text/css; charset=utf-8",
}

// Handler раздаёт страницу консоли: «/» — index.html, остальные пути —
// файлы каталога static. Неизвестный файл и пути /api/ — 404 (операции
// API регистрирует httpin.Register, шаблон «GET /» их не затеняет).
// Кэширование выключено: консоль обновляется вместе с процессом, а
// устаревший сценарий вызывал бы операции прежней версии API.
func Handler() http.Handler {
	files, err := fs.Sub(static, "static")
	if err != nil {
		// Каталог встроен при сборке: его отсутствие — ошибка программы.
		panic(err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			name = "index.html"
		}
		ct, ok := contentTypes[path.Ext(name)]
		if !ok || strings.HasPrefix(name, "api/") {
			http.NotFound(w, r)
			return
		}
		body, err := fs.ReadFile(files, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", ct)
		h.Set("Content-Security-Policy", CSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		if r.Method == http.MethodHead {
			return
		}
		// #nosec G705 -- тело — встроенный в бинарь файл страницы, а не данные запроса
		_, _ = w.Write(body) //nolint:errcheck // клиент закрыл соединение — сообщить некому
	})
}
