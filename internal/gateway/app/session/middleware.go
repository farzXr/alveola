package session

import (
	"errors"
	"net/http"

	"github.com/google/uuid"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/otel"
)

// errNoCredentials — ни токена в заголовке, ни куки сессии.
var errNoCredentials = errors.New("session: нет ни токена, ни сессии")

// Middleware — аутентификация клиентского API обеими схемами контракта
// (security: bearerAuth либо bffSession):
//
//   - заголовок Authorization — токен доступа (мобильное приложение,
//     интеграции): проверяет bearer (authn.Middleware области клиентов);
//     кука при этом не читается. Токен федерированного входа (утверждение
//     identity_provider) проходит допуск федерации на каждом запросе
//     (federated): обновление токенов приложения идёт мимо сервера, и
//     проверить допуск при обновлении, как у сессии BFF, негде;
//   - иначе кука сессии: сессия разрешается менеджером (с обновлением
//     токенов), изменяющий запрос проходит проверку CSRF (CheckCSRF), в
//     контекст кладутся субъект (authn.WithPrincipal) и сессия
//     (WithSession);
//   - ни того, ни другого — 401.
//
// m == nil — вход через BFF выключен (oidc.redirect_url не задан):
// принимается только токен в заголовке.
func Middleware(m *Manager, cookies Cookies, origins []string, bearer httpx.Middleware, pw httpx.ProblemWriter) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		viaBearer := bearer(federated(m, pw, next))
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" || m == nil {
				viaBearer.ServeHTTP(w, r)
				return
			}
			id, ok := cookies.SessionID(r)
			if !ok {
				pw.Write(w, r, apperr.Wrap(apperr.Unauthenticated, errNoCredentials))
				return
			}
			s, p, err := m.Resolve(r.Context(), id)
			if err != nil {
				if apperr.Is(err, apperr.Unauthenticated) {
					// Сессии больше нет: кука бесполезна, и браузер не
					// должен присылать её снова.
					cookies.Clear(w)
				}
				pw.Write(w, r, err)
				return
			}
			if err := cookies.CheckCSRF(r, s, origins); err != nil {
				pw.Write(w, r, apperr.Wrap(apperr.Forbidden, err))
				return
			}
			ctx := authn.WithPrincipal(r.Context(), p)
			ctx = WithSession(ctx, s)
			ctx = otel.WithUserID(ctx, p.UserID)
			if p.TenantID != uuid.Nil {
				ctx = otel.WithTenantID(ctx, p.TenantID)
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// federated — допуск федерированного входа для токена в заголовке
// (R2.7.2): организация, отключившая корпоративный вход, сменившая
// провайдера или тариф, закрывает и сеансы приложения, а не только
// сессии веб-клиента (Manager.admit при входе и обновлении). Токен
// управляемой области (IdpAlias пуст) проверки не требует. m == nil —
// вход через BFF выключен, допуска федерации нет: токен федерированного
// входа отвергается, как и в сессии без WithFederation.
func federated(m *Manager, pw httpx.ProblemWriter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := authn.FromContext(r.Context())
		if ok && p.IdpAlias != "" {
			err := apperr.Wrap(apperr.Forbidden, errNoFederation)
			if m != nil {
				err = m.admit(r.Context(), p.IdpAlias, &p)
			}
			if err != nil {
				pw.Write(w, r, err)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
