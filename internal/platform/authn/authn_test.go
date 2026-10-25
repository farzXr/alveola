package authn

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
)

var testNow = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

func newAuth(t *testing.T, idp *fakeIdP, clk clock.Clock) *Authenticator {
	t.Helper()
	a, err := New(idp.config(), WithClock(clk), WithHTTPClient(idp.srv.Client()))
	require.NoError(t, err)
	return a
}

// Подпись ключом из JWKS поставщика, издатель и адресат проверены;
// утверждения разобраны в субъекта. aud — массив (Keycloak выдаёт массив
// при нескольких клиентах).
func TestVerify_ClientRealmToken(t *testing.T) {
	t.Parallel()
	idp := newFakeIdP(t)
	k := newRSASigner(t, "k1")
	idp.publish(clientRealm, k)
	user, tenant := uuid.New(), uuid.New()

	p, err := newAuth(t, idp, clock.NewFake(testNow)).Verify(t.Context(), k.sign(t, idp.clientClaims(testNow, user, tenant)))
	require.NoError(t, err)
	assert.Equal(t, RealmClient, p.Realm)
	assert.Equal(t, user, p.UserID)
	assert.Equal(t, user.String(), p.Subject)
	assert.Equal(t, tenant, p.TenantID)
	assert.Empty(t, p.PlatformRole)
	assert.Equal(t, "1", p.ACR)
	assert.Equal(t, []string{"pwd"}, p.AMR)
	assert.True(t, p.AuthTime.Equal(testNow.Add(-time.Minute)))
	assert.True(t, p.ExpiresAt.Equal(testNow.Add(5*time.Minute)))
	assert.Empty(t, p.IdpAlias, "вход через управляемую область")
}

// Вход через корпоративного провайдера (R1.8.3): псевдоним — из
// утверждения identity_provider токена области клиентов; у сотрудника
// платформы федерации нет, утверждение не читается.
func TestVerify_FederatedLogin(t *testing.T) {
	t.Parallel()
	idp := newFakeIdP(t)
	k := newRSASigner(t, "k1")
	pk := newECSigner(t, "p1")
	idp.publish(clientRealm, k)
	idp.publish(platformRealm, pk)
	a := newAuth(t, idp, clock.NewFake(testNow))
	c := idp.clientClaims(testNow, uuid.New(), uuid.New())
	c["identity_provider"] = "sso-1"
	p, err := a.Verify(t.Context(), k.sign(t, c))
	require.NoError(t, err)
	assert.Equal(t, "sso-1", p.IdpAlias)

	p, err = a.Verify(t.Context(), pk.sign(t, map[string]any{
		"iss": idp.issuer(platformRealm), "sub": uuid.New().String(), "aud": platformID,
		"exp": testNow.Add(time.Minute).Unix(), "identity_provider": "sso-1",
	}))
	require.NoError(t, err)
	assert.Empty(t, p.IdpAlias)
}

// aud — строка: тоже допустимо по стандарту.
func TestVerify_AudienceAsString(t *testing.T) {
	t.Parallel()
	idp := newFakeIdP(t)
	k := newRSASigner(t, "k1")
	idp.publish(clientRealm, k)
	c := idp.clientClaims(testNow, uuid.New(), uuid.New())
	c["aud"] = clientID
	_, err := newAuth(t, idp, clock.NewFake(testNow)).Verify(t.Context(), k.sign(t, c))
	assert.NoError(t, err)
}

// Токен сотрудника платформы (ES256): роль поддержки читается только
// здесь, tenant_id — никогда. Роль поддержки в токене области клиентов
// не принимается (13a, раздел 6.1).
func TestVerify_PlatformRealmToken(t *testing.T) {
	t.Parallel()
	idp := newFakeIdP(t)
	pk := newECSigner(t, "p1")
	ck := newRSASigner(t, "k1")
	idp.publish(platformRealm, pk)
	idp.publish(clientRealm, ck)
	a := newAuth(t, idp, clock.NewFake(testNow))

	staff := uuid.New()
	p, err := a.Verify(t.Context(), pk.sign(t, map[string]any{
		"iss": idp.issuer(platformRealm), "sub": staff.String(), "aud": platformID,
		"exp": testNow.Add(time.Minute).Unix(), "acr": ACRMFA, "amr": []string{"pwd", "otp"},
		"auth_time":    testNow.Unix(),
		"tenant_id":    uuid.New().String(), // подложенный mapper'ом — игнорируется
		"realm_access": map[string]any{"roles": []string{PlatformSupport, "offline_access"}},
	}))
	require.NoError(t, err)
	assert.Equal(t, RealmPlatform, p.Realm)
	assert.Equal(t, uuid.Nil, p.TenantID, "tenant_id из токена сотрудника не читается")
	assert.True(t, p.HasPlatformRole(PlatformSupport))

	c := idp.clientClaims(testNow, uuid.New(), uuid.New())
	c["realm_access"] = map[string]any{"roles": []string{PlatformSupport}}
	p, err = a.Verify(t.Context(), ck.sign(t, c))
	require.NoError(t, err)
	assert.False(t, p.HasPlatformRole(PlatformSupport), "роль поддержки из области клиентов не принимается")
	assert.Empty(t, p.PlatformRole)
}

// Пользователь без организации (регистрация, POST /organizations):
// токен валиден, TenantID пуст.
func TestVerify_NoTenantClaim(t *testing.T) {
	t.Parallel()
	idp := newFakeIdP(t)
	k := newRSASigner(t, "k1")
	idp.publish(clientRealm, k)
	c := idp.clientClaims(testNow, uuid.New(), uuid.New())
	delete(c, "tenant_id")
	p, err := newAuth(t, idp, clock.NewFake(testNow)).Verify(t.Context(), k.sign(t, c))
	require.NoError(t, err)
	assert.Equal(t, uuid.Nil, p.TenantID)
}

// Невалидные токены — 401 (Unauthenticated) без различения причины
// наружу.
func TestVerify_Rejects(t *testing.T) {
	t.Parallel()
	idp := newFakeIdP(t)
	k := newRSASigner(t, "k1")
	idp.publish(clientRealm, k)
	foreign := newRSASigner(t, "k1") // тот же kid, другой ключ
	other := newFakeIdP(t)
	otherKey := newRSASigner(t, "o1")
	other.publish(clientRealm, otherKey)
	a := newAuth(t, idp, clock.NewFake(testNow))

	base := func() map[string]any { return idp.clientClaims(testNow, uuid.New(), uuid.New()) }
	with := func(key string, v any) map[string]any {
		c := base()
		if v == nil {
			delete(c, key)
		} else {
			c[key] = v
		}
		return c
	}
	cases := []struct {
		name string
		raw  string
	}{
		{"истёкший токен", k.sign(t, with("exp", testNow.Add(-time.Minute).Unix()))},
		{"чужой издатель", otherKey.sign(t, other.clientClaims(testNow, uuid.New(), uuid.New()))},
		{"известный издатель, чужая подпись", foreign.sign(t, base())},
		{"другой адресат", k.sign(t, with("aud", "another-client"))},
		{"sub — не UUID", k.sign(t, with("sub", "user-7"))},
		{"tenant_id — не UUID", k.sign(t, with("tenant_id", "tenant-A"))},
		{"алгоритм none", unsigned(t, base())},
		{"HS256 с открытым ключом как секретом", hs256(t, base())},
		{"не JWT", "not-a-token"},
	}
	for _, tc := range cases {
		_, err := a.Verify(t.Context(), tc.raw)
		assert.True(t, apperr.Is(err, apperr.Unauthenticated), "%s: %v", tc.name, err)
	}
}

// Перезапрос JWKS при неизвестном идентификаторе ключа — не чаще раза
// в 5 минут (10a/04, jwksRefreshRule): поток токенов со случайными kid не
// превращается в поток запросов к Keycloak; после интервала новый ключ
// подхватывается.
func TestVerify_JWKSRefreshRateLimited(t *testing.T) {
	t.Parallel()
	idp := newFakeIdP(t)
	k := newRSASigner(t, "k1")
	idp.publish(clientRealm, k)
	clk := clock.NewFake(testNow)
	a := newAuth(t, idp, clk)

	_, err := a.Verify(t.Context(), k.sign(t, idp.clientClaims(testNow, uuid.New(), uuid.New())))
	require.NoError(t, err)
	require.Equal(t, int64(1), idp.jwksHits.Load())

	for range 20 {
		rogue := newRSASigner(t, uuid.NewString())
		_, err := a.Verify(t.Context(), rogue.sign(t, idp.clientClaims(testNow, uuid.New(), uuid.New())))
		assert.True(t, apperr.Is(err, apperr.Unauthenticated))
	}
	assert.Equal(t, int64(1), idp.jwksHits.Load(), "неизвестные kid не вызывают перезапроса до истечения интервала")

	// Ротация: новый ключ опубликован; через 5 минут набор перечитывается.
	rotated := newRSASigner(t, "k2")
	idp.publish(clientRealm, rotated)
	clk.Advance(5 * time.Minute)
	now := clk.Now()
	_, err = a.Verify(t.Context(), rotated.sign(t, idp.clientClaims(now, uuid.New(), uuid.New())))
	require.NoError(t, err)
	assert.Equal(t, int64(2), idp.jwksHits.Load())
}

// Недоступный поставщик идентичности — 503 (Unavailable), а не 401:
// клиент должен повторить запрос, а не решить, что сессия кончилась.
func TestVerify_IdPUnavailable(t *testing.T) {
	t.Parallel()
	idp := newFakeIdP(t)
	k := newRSASigner(t, "k1")
	idp.publish(clientRealm, k)
	raw := k.sign(t, idp.clientClaims(testNow, uuid.New(), uuid.New()))

	idp.failJWKS.Store(true)
	a := newAuth(t, idp, clock.NewFake(testNow))
	_, err := a.Verify(t.Context(), raw)
	assert.True(t, apperr.Is(err, apperr.Unavailable), "JWKS недоступен: %v", err)

	down := newFakeIdP(t)
	cfg := down.config()
	down.srv.Close()
	a2, err := New(cfg, WithClock(clock.NewFake(testNow)))
	require.NoError(t, err)
	_, err = a2.Verify(t.Context(), k.sign(t, map[string]any{"iss": cfg.IssuerURL, "sub": uuid.NewString(),
		"aud": clientID, "exp": testNow.Add(time.Minute).Unix()}))
	assert.True(t, apperr.Is(err, apperr.Unavailable), "обнаружение недоступно: %v", err)
}

func TestNew_Config(t *testing.T) {
	t.Parallel()
	_, err := New(config.OIDC{})
	assert.ErrorContains(t, err, "не задана ни одна область")
	_, err = New(config.OIDC{IssuerURL: "http://kc/realms/alveola"})
	assert.ErrorContains(t, err, "client_id")
	a, err := New(config.OIDC{PlatformIssuerURL: "http://kc/realms/alveola-platform/", PlatformClientID: platformID})
	require.NoError(t, err)
	require.Len(t, a.realms, 1)
	assert.Equal(t, "http://kc/realms/alveola-platform", a.realms[0].issuer, "завершающая косая черта не мешает сравнению издателя")
}

// unsigned — токен с alg=none.
func unsigned(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	require.NoError(t, err)
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + enc.EncodeToString(payload) + "."
}

// hs256 — токен, подписанный HMAC «секретом», который известен всем.
func hs256(t *testing.T, claims map[string]any) string {
	t.Helper()
	js, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: []byte(strings.Repeat("k", 32))}, nil)
	require.NoError(t, err)
	payload, err := json.Marshal(claims)
	require.NoError(t, err)
	obj, err := js.Sign(payload)
	require.NoError(t, err)
	raw, err := obj.CompactSerialize()
	require.NoError(t, err)
	return raw
}
