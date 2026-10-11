// Package staff — аутентификация сотрудников платформы на слушателе
// консоли поддержки (http.support_addr; FR-4, FR-2a, US-105): отдельный
// периметр с первого релиза (T-71; 00-conventions.md, раздел 14).
package staff

import (
	"net/http"

	"alveola/internal/platform/authn"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/httpx"
)

// Middleware — цепочка проверки сотрудника для операций консоли поддержки:
//
//  1. токен области alveola-platform (authn.Middleware с RealmPlatform):
//     токен области клиентов консоли не годится — иначе преобразователь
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
func Middleware(a *authn.Authenticator, clk clock.Clock, pw httpx.ProblemWriter) httpx.Middleware {
	token := authn.Middleware(a, pw, authn.RealmPlatform)
	stepUp := authn.RequireStepUp(authn.StaffPolicy, clk, pw)
	role := authn.RequirePlatformRole(authn.PlatformSupport, pw)
	return func(next http.Handler) http.Handler {
		return token(stepUp(role(next)))
	}
}
