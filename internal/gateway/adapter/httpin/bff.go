package httpin

import (
	"errors"
	"net/http"

	"alveola/internal/gateway/app/session"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/httpx"
)

// BFF — вход и выход веб-клиента (startLogin, completeLogin, logout;
// FR-2, US-103). Обработчики — вне строгого сервера: строгий ответ 302 не
// выражает заголовок Set-Cookie, а вход до аутентификации не должен
// проходить через неё (security: [] контракта).
type BFF struct {
	m       *session.Manager
	cookies session.Cookies
	pw      httpx.ProblemWriter
}

// NewBFF возвращает обработчики входа. m == nil — вход через BFF не
// настроен (oidc.redirect_url пуст): операции входа отвечают 404, как
// нереализованные.
func NewBFF(m *session.Manager, cookies session.Cookies, pw httpx.ProblemWriter) *BFF {
	return &BFF{m: m, cookies: cookies, pw: pw}
}

// Public — операции без аутентификации (Options.Public).
func (b *BFF) Public() map[string]http.Handler {
	return map[string]http.Handler{
		http.MethodGet + " " + BaseURL + "/auth/login":    http.HandlerFunc(b.startLogin),
		http.MethodGet + " " + BaseURL + "/auth/callback": http.HandlerFunc(b.completeLogin),
	}
}

// Custom — операции с аутентификацией и кукой в ответе (Options.Custom).
func (b *BFF) Custom() map[string]http.Handler {
	return map[string]http.Handler{
		http.MethodPost + " " + BaseURL + "/auth/logout": http.HandlerFunc(b.logout),
	}
}

// Возврат на страницу входа веб-клиента при отказе во входе через
// корпоративного провайдера (R1.8.3): параметр error страницы /login.
const (
	LoginErrorPath = "/login?error="
	// SSOUnavailable — вход через провайдера организации недоступен
	// (признак выключен, тариф, провайдер не настроен или выключен).
	SSOUnavailable = "sso_unavailable"
	// SSODenied — провайдер вернул пользователя, но вход не допущен.
	SSODenied = "sso_denied"
)

var (
	errBFFDisabled = errors.New("httpin: вход через BFF не настроен (oidc.redirect_url)")
	errNoCode      = errors.New("httpin: в возврате нет code или state")
)

// startLogin — GET /auth/login: перенаправление на страницу входа
// Keycloak. state, nonce и проверочный код PKCE остаются на сервере
// (session.Manager.BeginLogin).
func (b *BFF) startLogin(w http.ResponseWriter, r *http.Request) {
	if b.m == nil {
		b.pw.Write(w, r, apperr.Wrap(apperr.NotFound, errBFFDisabled))
		return
	}
	q := r.URL.Query()
	target, err := b.m.BeginLogin(r.Context(), q.Get("returnTo"), q.Get("idpAlias"))
	if apperr.Is(err, apperr.Forbidden) {
		// Вход через провайдера организации не допущен (R1.8.3): браузер
		// пришёл сюда переходом, а не запросом клиента, — тело problem+json
		// он показал бы как есть. Возврат на страницу входа с причиной; чья
		// организация и почему — не раскрывается.
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, LoginErrorPath+SSOUnavailable, http.StatusFound)
		return
	}
	if err != nil {
		b.pw.Write(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	// #nosec G710 -- адрес строит сервер из документа обнаружения Keycloak; от запроса — только параметры state и hint
	http.Redirect(w, r, target, http.StatusFound)
}

// completeLogin — GET /auth/callback: обмен кода внутри периметра,
// новая сессия, кука __Host-sid и перенаправление на returnTo. Токен в
// браузер не передаётся.
func (b *BFF) completeLogin(w http.ResponseWriter, r *http.Request) {
	if b.m == nil {
		b.pw.Write(w, r, apperr.Wrap(apperr.NotFound, errBFFDisabled))
		return
	}
	q := r.URL.Query()
	code, state := q.Get("code"), q.Get("state")
	if code == "" || state == "" {
		b.pw.Write(w, r, apperr.Wrap(apperr.BadRequest, errNoCode))
		return
	}
	s, _, returnTo, err := b.m.CompleteLogin(r.Context(), code, state)
	if apperr.Is(err, apperr.Forbidden) {
		// Вход через провайдера вернулся, но не допущен (адрес не из
		// доменов организации, учётная запись другой организации,
		// федерация выключена, R1.8.3): сессии нет, сессия Keycloak
		// завершена.
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, LoginErrorPath+SSODenied, http.StatusFound)
		return
	}
	if err != nil {
		b.pw.Write(w, r, err)
		return
	}
	// Прежняя сессия этого браузера (вход поверх входа) больше не нужна:
	// новая заменяет её, а старый идентификатор не должен оставаться
	// действительным (фиксация сессии).
	if old, ok := b.cookies.SessionID(r); ok && old != s.ID {
		b.m.Discard(r.Context(), old)
	}
	b.cookies.Set(w, s)
	w.Header().Set("Cache-Control", "no-store")
	// #nosec G710 -- returnTo проверен при startLogin: только относительный путь своего источника
	http.Redirect(w, r, returnTo, http.StatusFound)
}

// logout — POST /auth/logout (после аутентификации и проверки CSRF):
// серверная сессия удаляется, куки очищаются, сессия Keycloak
// завершается. Запрос с токеном в заголовке серверной сессии не имеет —
// ответ тот же 204: токен клиент удаляет сам.
func (b *BFF) logout(w http.ResponseWriter, r *http.Request) {
	if s, ok := session.FromContext(r.Context()); ok && b.m != nil {
		if err := b.m.End(r.Context(), s); err != nil {
			b.pw.Write(w, r, err)
			return
		}
		b.cookies.Clear(w)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
