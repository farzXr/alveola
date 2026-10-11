package authn

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/otel"
)

var (
	errNoToken     = errors.New("authn: нет токена")
	errWrongRealm  = errors.New("authn: токен области, не обслуживаемой этим слушателем")
	errNoPrincipal = errors.New("authn: запрос не аутентифицирован")
)

// Middleware проверяет токен из заголовка Authorization: Bearer и
// помещает субъекта в контекст (WithPrincipal), а tenant_id и user_id — в
// журнал запроса (platform/otel). Место в цепочке — после журнала запроса
// и до контекста организации (00-conventions.md, раздел 14).
//
// realms — области, токены которых принимает слушатель: клиентский API —
// RealmClient, консоль поддержки — RealmPlatform (отдельный периметр,
// T-71). Пустой перечень — любая настроенная область.
//
// Ответ при отказе формирует ProblemWriter Gateway по виду ошибки: 401
// для невалидного токена (с заголовком WWW-Authenticate: Bearer), 503 —
// если поставщик идентичности недоступен.
//
// Веб-клиент токенов не видит (US-103): BFF (R0.4.2) хранит их в
// серверной сессии и строит субъекта тем же Verify; этот middleware —
// для запросов с токеном доступа в заголовке.
func Middleware(a *Authenticator, pw httpx.ProblemWriter, realms ...Realm) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, ok := bearerToken(r)
			if !ok {
				unauthenticated(w, r, pw, apperr.Wrap(apperr.Unauthenticated, errNoToken))
				return
			}
			p, err := a.Verify(r.Context(), raw)
			if err != nil {
				if apperr.Is(err, apperr.Unauthenticated) {
					unauthenticated(w, r, pw, err)
					return
				}
				pw.Write(w, r, err)
				return
			}
			if len(realms) > 0 && !slices.Contains(realms, p.Realm) {
				unauthenticated(w, r, pw, apperr.Wrap(apperr.Unauthenticated, errWrongRealm))
				return
			}
			ctx := WithPrincipal(r.Context(), p)
			ctx = otel.WithUserID(ctx, p.UserID)
			if p.TenantID != uuid.Nil {
				ctx = otel.WithTenantID(ctx, p.TenantID)
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequireStepUp требует подтверждения вторым фактором по политике
// (FR-2a): для всех операций сотрудников платформы и для операций с
// необратимыми последствиями. Нарушение — 401 с параметрами повторной
// аутентификации в WWW-Authenticate (RFC 9470), а не отказ в доступе.
// Ставится после Middleware.
func RequireStepUp(policy StepUpPolicy, clk clock.Clock, pw httpx.ProblemWriter) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := FromContext(r.Context())
			if !ok {
				unauthenticated(w, r, pw, apperr.Wrap(apperr.Unauthenticated, errNoPrincipal))
				return
			}
			if err := policy.Check(p, clk.Now()); err != nil {
				if c, ok := ChallengeOf(err); ok {
					w.Header().Set("WWW-Authenticate", c.WWWAuthenticate())
				}
				pw.Write(w, r, err)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

var errNoPlatformRole = errors.New("authn: у сотрудника нет роли платформы, требуемой операцией")

// RequirePlatformRole требует роль сотрудника платформы role
// (x-required-permission platform:support операций консоли поддержки).
// Нет роли — 403: сотрудник аутентифицирован, но операция ему не
// разрешена. Ставится после Middleware и RequireStepUp: сотрудник без
// подтверждённого второго фактора получает требование подтверждения, а
// не отказ (FR-2a, US-105).
func RequirePlatformRole(role string, pw httpx.ProblemWriter) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := FromContext(r.Context())
			if !ok {
				unauthenticated(w, r, pw, apperr.Wrap(apperr.Unauthenticated, errNoPrincipal))
				return
			}
			if !p.HasPlatformRole(role) {
				pw.Write(w, r, apperr.Wrap(apperr.Forbidden, errNoPlatformRole))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func unauthenticated(w http.ResponseWriter, r *http.Request, pw httpx.ProblemWriter, err error) {
	// RFC 6750: ответ 401 на запрос к ресурсу, защищённому токеном
	// доступа, несёт схему аутентификации.
	w.Header().Set("WWW-Authenticate", "Bearer")
	pw.Write(w, r, err)
}

// bearerToken — токен из Authorization: Bearer <токен>; схема без учёта
// регистра (RFC 6750, раздел 2.1).
func bearerToken(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}
