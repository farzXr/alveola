package session

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"alveola/internal/platform/config"
)

// Cookies — куки сессии и защиты от подделки запроса (10a/03,
// CookieCodec; схема bffSession контракта).
//
// Кука сессии: HttpOnly, Secure, SameSite=Lax, Path=/, префикс __Host- —
// браузер не принимает её с атрибутом Domain, то есть её нельзя
// установить с поддомена. Режим Lax, а не Strict: строгий режим не
// отправляет куку при переходе по внешней ссылке, и пользователь,
// открывший ссылку из письма об оповещении, попадал бы на страницу входа.
//
// Кука CSRF — не HttpOnly: веб-клиент читает её и повторяет значение в
// заголовке X-CSRF-Token изменяющих запросов (двойная отправка). Сторонняя
// страница прочитать куку чужого источника не может.
type Cookies struct {
	// SessionName — имя куки сессии (session.cookie_name, __Host-sid).
	SessionName string
	// CSRFName — __Host-csrf; без Secure (только dev) — csrf: браузер
	// отбрасывает куку __Host- без атрибута Secure.
	CSRFName string
	Secure   bool
	// MaxAge — срок кук, равный сроку сессии.
	MaxAge time.Duration
}

// CSRFHeader — заголовок с токеном двойной отправки.
const CSRFHeader = "X-CSRF-Token"

// NewCookies — куки по разделу конфигурации session.
func NewCookies(cfg config.Session) Cookies {
	csrf := "__Host-csrf"
	if !cfg.Secure {
		csrf = "csrf"
	}
	return Cookies{SessionName: cfg.CookieName, CSRFName: csrf, Secure: cfg.Secure, MaxAge: cfg.TTL}
}

// NewConsoleCookies — куки сессии консоли поддержки (R1.4.1):
// __Host-support-sid и __Host-support-csrf (без Secure, только dev, —
// support-sid и support-csrf). Имена другие, чем у веб-клиента: куки не
// различают порт, и в dev (http://localhost:5173 и :8001) — как и в
// кластере, где консоль открывается через kubectl port-forward на
// localhost, — одинаковое имя дало бы одну куку на оба входа: вход в
// консоль завершал бы сессию веб-клиента и наоборот.
func NewConsoleCookies(cfg config.Session) Cookies {
	c := Cookies{SessionName: "__Host-support-sid", CSRFName: "__Host-support-csrf", Secure: cfg.Secure, MaxAge: cfg.TTL}
	if !cfg.Secure {
		c.SessionName, c.CSRFName = "support-sid", "support-csrf"
	}
	return c
}

// Set выставляет куки новой сессии.
func (c Cookies) Set(w http.ResponseWriter, s Session) {
	http.SetCookie(w, c.cookie(c.SessionName, s.ID, true, int(c.MaxAge/time.Second)))
	http.SetCookie(w, c.cookie(c.CSRFName, s.CSRFToken, false, int(c.MaxAge/time.Second)))
}

// Clear удаляет куки (выход, отвергнутая сессия).
func (c Cookies) Clear(w http.ResponseWriter) {
	http.SetCookie(w, c.cookie(c.SessionName, "", true, -1))
	http.SetCookie(w, c.cookie(c.CSRFName, "", false, -1))
}

func (c Cookies) cookie(name, value string, httpOnly bool, maxAge int) *http.Cookie {
	// #nosec G124 -- Secure из session.secure (false — только dev, crossRules); HttpOnly у куки CSRF снят намеренно
	return &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: httpOnly, Secure: c.Secure, SameSite: http.SameSiteLaxMode,
	}
}

// SessionID — идентификатор сессии из куки запроса.
func (c Cookies) SessionID(r *http.Request) (string, bool) {
	ck, err := r.Cookie(c.SessionName)
	if err != nil || ck.Value == "" {
		return "", false
	}
	return ck.Value, true
}

// Ошибки проверки CSRF. Наружу — 403 без подробностей.
var (
	errOrigin    = errors.New("session: источник изменяющего запроса не из разрешённых")
	errCSRFToken = errors.New("session: X-CSRF-Token не совпадает с токеном сессии")
)

// safeMethods — методы без изменения состояния: проверка CSRF к ним не
// применяется.
var safeMethods = map[string]bool{http.MethodGet: true, http.MethodHead: true, http.MethodOptions: true}

// CheckCSRF проверяет изменяющий запрос с кукой сессии s (схема
// bffSession): заголовок Origin — из разрешённых источников origins, и
// X-CSRF-Token совпадает и с кукой CSRF, и с токеном сессии. SameSite=Lax
// сам по себе от подделки не защищает: межсайтовый POST с поддомена
// собственного домена — тот же сайт. Заголовок нельзя поставить простой
// формой, а сравнение с токеном сессии (а не только с кукой) закрывает
// подстановку куки с поддомена.
func (c Cookies) CheckCSRF(r *http.Request, s Session, origins []string) error {
	if safeMethods[r.Method] {
		return nil
	}
	origin := r.Header.Get("Origin")
	allowed := false
	for _, o := range origins {
		if origin != "" && origin == o {
			allowed = true
		}
	}
	if !allowed {
		return errOrigin
	}
	header := r.Header.Get(CSRFHeader)
	ck, err := r.Cookie(c.CSRFName)
	if err != nil || header == "" ||
		subtle.ConstantTimeCompare([]byte(header), []byte(ck.Value)) != 1 ||
		subtle.ConstantTimeCompare([]byte(header), []byte(s.CSRFToken)) != 1 {
		return errCSRFToken
	}
	return nil
}

// ConsoleOrigins — разрешённые источники изменяющих запросов консоли
// поддержки с кукой сессии: источник адреса возврата входа в консоль
// (oidc.platform_redirect_url) — страница консоли раздаётся тем же
// слушателем (R1.4.1).
func ConsoleOrigins(cfg config.Config) []string {
	u, err := url.Parse(cfg.OIDC.PlatformRedirectURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil
	}
	return []string{strings.ToLower(u.Scheme + "://" + u.Host)}
}

// Origins — разрешённые источники изменяющих запросов с кукой сессии:
// источник внешнего адреса (http.public_base_url) и адреса возврата
// (oidc.redirect_url). В dev оба — http://localhost:5173 (прокси Vite).
func Origins(cfg config.Config) []string {
	var out []string
	for _, raw := range []string{cfg.HTTP.PublicBaseURL, cfg.OIDC.RedirectURL} {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme == "" || u.Host == "" {
			continue
		}
		o := strings.ToLower(u.Scheme + "://" + u.Host)
		dup := false
		for _, have := range out {
			dup = dup || have == o
		}
		if !dup {
			out = append(out, o)
		}
	}
	return out
}
