// Package staff — аутентификация сотрудников платформы на слушателе
// консоли поддержки (http.support_addr; FR-4, FR-2a, US-105): отдельный
// периметр с первого релиза (T-71; 00-conventions.md, раздел 14).
package staff

import (
	"net/http"

	"alveola/internal/gateway/app/session"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/httpx"
)

// Option — необязательный параметр Middleware.
type Option func(*options)

type options struct {
	sessions *session.Manager
	cookies  session.Cookies
	origins  []string
}

// WithSessions включает вход в консоль через BFF (R1.4.1): кроме токена
// сотрудника в заголовке Authorization принимается кука сессии консоли
// (session.NewConsoleCookies), разрешаемая менеджером m области
// сотрудников (session.WithRealm(authn.RealmPlatform)); изменяющий запрос
// с кукой проходит проверку источника origins и X-CSRF-Token
// (session.Middleware). m == nil — только токен в заголовке.
func WithSessions(m *session.Manager, cookies session.Cookies, origins []string) Option {
	return func(o *options) { o.sessions, o.cookies, o.origins = m, cookies, origins }
}

// Middleware — цепочка проверки сотрудника для операций консоли поддержки:
//
//  1. токен области alveola-platform — в заголовке (authn.Middleware с
//     RealmPlatform) либо из сессии консоли (WithSessions): токен области
//     клиентов консоли не годится — иначе преобразователь
//     федерированного IdP клиента открыл бы консоль (13a, раздел 6.1);
//  2. второй фактор по политике сотрудников (authn.StaffPolicy: acr =
//     "mfa" либо amr ⊇ {pwd, otp}, не старше 15 минут): без него и при
//     устаревшем подтверждении — 401 с параметрами повторной
//     аутентификации (WWW-Authenticate по RFC 9470), а не отказ в доступе
//     (FR-2a, US-105). Проверка выполняется здесь, на шлюзе, где
//     принимается решение о доступе (10g/06): в отдельном сервисе она
//     была бы второй точкой решения;
//  3. роль platform:support (x-required-permission операций /support/**):
//     сотрудник без неё — 403.
//
// Порядок 2 → 3 намеренный: сотрудник без второго фактора получает
// требование подтверждения, а не отказ, — даже если роли у него нет:
// различие «нет роли» и «нужен второй фактор» до подтверждения было бы
// сведением для атакующего с украденным паролем.
func Middleware(a *authn.Authenticator, clk clock.Clock, pw httpx.ProblemWriter, opts ...Option) httpx.Middleware {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	token := authn.Middleware(a, pw, authn.RealmPlatform)
	if o.sessions != nil {
		token = session.Middleware(o.sessions, o.cookies, o.origins, token, pw)
	}
	stepUp := authn.RequireStepUp(authn.StaffPolicy, clk, pw)
	role := authn.RequirePlatformRole(authn.PlatformSupport, pw)
	return func(next http.Handler) http.Handler {
		full, onlyToken := token(stepUp(role(next))), token(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Выход из консоли — только по сессии: сотрудник, чьё
			// подтверждение второго фактора устарело, должен иметь
			// возможность завершить сессию, не подтверждая фактор заново.
			if r.Pattern == LogoutPattern {
				onlyToken.ServeHTTP(w, r)
				return
			}
			full.ServeHTTP(w, r)
		})
	}
}

// LogoutPattern — маршрут выхода из консоли (logout BFF на слушателе
// консоли).
const LogoutPattern = http.MethodPost + " /api/v1/auth/logout"
