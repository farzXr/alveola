package authn

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/httpx"
)

// problemStatus — ProblemWriter теста: код ответа по виду ошибки, как у
// Gateway.
var problemStatus = httpx.ProblemWriterFunc(func(w http.ResponseWriter, _ *http.Request, err error) {
	w.WriteHeader(apperr.KindOf(err).HTTPStatus())
})

func serve(h http.Handler, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/organizations", http.NoBody)
	if token != "" {
		r.Header.Set("Authorization", token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// Middleware: без токена и с невалидным токеном — 401 с
// WWW-Authenticate: Bearer; с валидным — обработчик получает субъекта.
func TestMiddleware(t *testing.T) {
	t.Parallel()
	idp := newFakeIdP(t)
	k := newRSASigner(t, "k1")
	idp.publish(clientRealm, k)
	a := newAuth(t, idp, clock.NewFake(testNow))
	user, tenant := uuid.New(), uuid.New()

	var got Principal
	h := Middleware(a, problemStatus, RealmClient)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := FromContext(r.Context())
		require.True(t, ok)
		got = p
		w.WriteHeader(http.StatusNoContent)
	}))

	//nolint:gosec // заголовки отказа, а не учётные данные
	for name, header := range map[string]string{
		"нет заголовка":    "",
		"не Bearer":        "Basic dXNlcjpwYXNz",
		"пустой токен":     "Bearer ",
		"невалидный токен": "Bearer not-a-token",
	} {
		w := serve(h, header)
		assert.Equal(t, http.StatusUnauthorized, w.Code, name)
		assert.Equal(t, "Bearer", w.Header().Get("WWW-Authenticate"), name)
	}

	w := serve(h, "bearer "+k.sign(t, idp.clientClaims(testNow, user, tenant)))
	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Equal(t, user, got.UserID)
	assert.Equal(t, tenant, got.TenantID)
}

// Слушатель консоли поддержки принимает только токены области
// сотрудников (отдельный периметр, T-71).
func TestMiddleware_RealmRestriction(t *testing.T) {
	t.Parallel()
	idp := newFakeIdP(t)
	k := newRSASigner(t, "k1")
	idp.publish(clientRealm, k)
	a := newAuth(t, idp, clock.NewFake(testNow))
	h := Middleware(a, problemStatus, RealmPlatform)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	w := serve(h, "Bearer "+k.sign(t, idp.clientClaims(testNow, uuid.New(), uuid.New())))
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

// RequireStepUp: токен без второго фактора — 401 с параметрами
// повторного входа (RFC 9470), а не 403; со вторым фактором — проходит.
func TestRequireStepUp(t *testing.T) {
	t.Parallel()
	idp := newFakeIdP(t)
	pk := newECSigner(t, "p1")
	idp.publish(platformRealm, pk)
	clk := clock.NewFake(testNow)
	a := newAuth(t, idp, clk)

	var kind apperr.Kind
	pw := httpx.ProblemWriterFunc(func(w http.ResponseWriter, _ *http.Request, err error) {
		kind = apperr.KindOf(err)
		w.WriteHeader(kind.HTTPStatus())
	})
	h := Middleware(a, pw, RealmPlatform)(RequireStepUp(StaffPolicy, clk, pw)(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })))

	staff := func(acr string, authAgo time.Duration) string {
		return "Bearer " + pk.sign(t, map[string]any{
			"iss": idp.issuer(platformRealm), "sub": uuid.NewString(), "aud": platformID,
			"exp": testNow.Add(time.Minute).Unix(), "acr": acr, "auth_time": testNow.Add(-authAgo).Unix(),
			"realm_access": map[string]any{"roles": []string{PlatformSupport}},
		})
	}

	w := serve(h, staff("1", time.Minute))
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, apperr.StepUpRequired, kind)
	assert.Contains(t, w.Header().Get("WWW-Authenticate"), `error="insufficient_user_authentication"`)
	assert.Contains(t, w.Header().Get("WWW-Authenticate"), "max_age=900")

	w = serve(h, staff(ACRMFA, 20*time.Minute))
	assert.Equal(t, http.StatusUnauthorized, w.Code, "устаревший второй фактор")
	assert.Equal(t, apperr.StepUpRequired, kind)

	w = serve(h, staff(ACRMFA, time.Minute))
	assert.Equal(t, http.StatusNoContent, w.Code)

	// Без Middleware субъекта нет — 401.
	bare := RequireStepUp(StaffPolicy, clk, pw)(http.NotFoundHandler())
	assert.Equal(t, http.StatusUnauthorized, serve(bare, "").Code)
}

// RequirePlatformRole: сотрудник с ролью проходит, без роли — 403, без
// субъекта — 401 (R0.4.6).
func TestRequirePlatformRole(t *testing.T) {
	t.Parallel()
	h := RequirePlatformRole(PlatformSupport, problemStatus)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	run := func(p *Principal) int {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/support/organizations", http.NoBody)
		if p != nil {
			r = r.WithContext(WithPrincipal(r.Context(), *p))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	assert.Equal(t, http.StatusNoContent, run(&Principal{Realm: RealmPlatform, PlatformRole: PlatformSupport}))
	assert.Equal(t, http.StatusForbidden, run(&Principal{Realm: RealmPlatform}))
	assert.Equal(t, http.StatusForbidden, run(&Principal{Realm: RealmClient, PlatformRole: PlatformSupport}),
		"роль из области клиентов не принимается")
	assert.Equal(t, http.StatusUnauthorized, run(nil))
}
