package session_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/app/session"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
)

// Схемы аутентификации клиентского API: токен в заголовке — мимо сессии;
// кука — субъект из сессии, изменяющий запрос — с проверкой CSRF; ни
// того, ни другого — 401.
func TestMiddleware(t *testing.T) {
	t.Parallel()
	pw := problem.New(slog.New(slog.DiscardHandler))
	user := uuid.New()
	var bearerCalls int
	bearer := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			bearerCalls++
			next.ServeHTTP(w, r)
		})
	}
	reached := func(t *testing.T) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if p, ok := authn.FromContext(r.Context()); ok {
				assert.Equal(t, user, p.UserID)
				_, hasSession := session.FromContext(r.Context())
				assert.True(t, hasSession)
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
	cookies := defaultCookies()
	origins := []string{"https://app.example"}

	t.Run("токен в заголовке", func(t *testing.T) {
		d := newDeps(t)
		h := session.Middleware(d.m, cookies, origins, bearer, pw)(reached(t))
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x", http.NoBody)
		r.Header.Set("Authorization", "Bearer x")
		r.AddCookie(reqCookie("__Host-sid", "sid"))
		rec := httptest.NewRecorder()
		before := bearerCalls
		h.ServeHTTP(rec, r)
		assert.Equal(t, http.StatusNoContent, rec.Code)
		assert.Equal(t, before+1, bearerCalls, "кука при токене не читается")
	})
	t.Run("токен федерированного входа — допуск федерации на каждом запросе", func(t *testing.T) {
		d := newDeps(t)
		tenant := uuid.New()
		fed := principal(user, tenant)
		fed.IdpAlias = "corp"
		withPrincipal := func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(authn.WithPrincipal(r.Context(), fed)))
			})
		}
		d.fed.EXPECT().Admit(mock.Anything, "corp", mock.MatchedBy(func(p *authn.Principal) bool {
			return p.TenantID == tenant
		})).Return(nil).Once()
		d.fed.EXPECT().Admit(mock.Anything, "corp", mock.Anything).Return(apperr.New(apperr.Forbidden, "корпоративный вход выключен")).Once()
		h := session.Middleware(d.m, cookies, origins, withPrincipal, pw)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		for _, want := range []int{http.StatusNoContent, http.StatusForbidden} {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
			r.Header.Set("Authorization", "Bearer x")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			assert.Equal(t, want, rec.Code)
		}

		// Без менеджера (вход через BFF выключен) допуска федерации нет.
		h = session.Middleware(nil, cookies, origins, withPrincipal, pw)(reached(t))
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
		r.Header.Set("Authorization", "Bearer x")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		assert.Equal(t, http.StatusForbidden, rec.Code)
	})
	t.Run("кука сессии и CSRF", func(t *testing.T) {
		d := newDeps(t)
		s := session.Session{ID: "sid", UserID: user, CSRFToken: "tok", Tokens: tokens("1", d.clock.Now().Add(time.Hour))}
		d.store.EXPECT().Get(mock.Anything, "sid").Return(s, nil).Times(2)
		d.verifier.EXPECT().Verify(mock.Anything, "access-1").Return(principal(user, uuid.Nil), nil).Times(2)
		h := session.Middleware(d.m, cookies, origins, bearer, pw)(reached(t))

		ok := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x", http.NoBody)
		ok.AddCookie(reqCookie("__Host-sid", "sid"))
		ok.AddCookie(reqCookie("__Host-csrf", "tok"))
		ok.Header.Set("Origin", "https://app.example")
		ok.Header.Set(session.CSRFHeader, "tok")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, ok)
		assert.Equal(t, http.StatusNoContent, rec.Code)

		forged := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x", http.NoBody)
		forged.AddCookie(reqCookie("__Host-sid", "sid"))
		forged.Header.Set("Origin", "https://app.example")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, forged)
		assert.Equal(t, http.StatusForbidden, rec.Code, "без X-CSRF-Token")
	})
	t.Run("истёкшая сессия очищает куки", func(t *testing.T) {
		d := newDeps(t)
		d.store.EXPECT().Get(mock.Anything, "gone").Return(session.Session{}, session.ErrNotFound).Once()
		h := session.Middleware(d.m, cookies, origins, bearer, pw)(reached(t))
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
		r.AddCookie(reqCookie("__Host-sid", "gone"))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		assert.Equal(t, http.StatusUnauthorized, rec.Code)
		assert.Contains(t, rec.Header().Values("Set-Cookie")[0], "Max-Age=0")
	})
	t.Run("ни токена, ни куки", func(t *testing.T) {
		d := newDeps(t)
		h := session.Middleware(d.m, cookies, origins, bearer, pw)(reached(t))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody))
		assert.Equal(t, http.StatusUnauthorized, rec.Code)
	})
	t.Run("вход через BFF выключен", func(t *testing.T) {
		h := session.Middleware(nil, cookies, origins, bearer, pw)(reached(t))
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
		r.AddCookie(reqCookie("__Host-sid", "sid"))
		rec := httptest.NewRecorder()
		before := bearerCalls
		h.ServeHTTP(rec, r)
		assert.Equal(t, before+1, bearerCalls, "только токен в заголовке")
	})
}
