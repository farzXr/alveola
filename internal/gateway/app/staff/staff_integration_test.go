//go:build integration

package staff_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/app/staff"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// US-105 против настоящего Keycloak (область alveola-platform из
// deploy/keycloak): сотрудник поддержки без подтверждённого второго
// фактора получает требование подтверждения, а не отказ; после входа с
// одноразовым кодом — доступ; когда подтверждение старше 15 минут — снова
// требование; повторный вход с max_age даёт свежее подтверждение и
// доступ. OTP вычисляется тестом из секрета, заведённого через
// административный API.
func TestStaff_US105_KeycloakMFA(t *testing.T) {
	t.Parallel()
	kc := testkit.Keycloak(t)
	realm := testkit.KeycloakPlatformRealm
	email := "support-" + uuid.NewString()[:8] + "@example.test"
	const password = "Пароль-оператора-123" //nolint:gosec // пароль учётной записи тестового Keycloak
	otp := "otp-" + uuid.NewString()
	kc.Admin().CreateUser(t, realm, testkit.KeycloakUser{
		Email: email, Password: password, EmailVerified: true, OTPSecret: otp, RealmRoles: []string{authn.PlatformSupport},
	})
	// Сотрудник ещё без второго фактора (новая учётная запись до настройки
	// OTP) — его токен выдаёт клиент теста с прямой выдачей по паролю:
	// клиент консоли alveola-support токена ниже уровня mfa не выдаёт вовсе.
	noMFAEmail := "newbie-" + uuid.NewString()[:8] + "@example.test"
	kc.Admin().CreateUser(t, realm, testkit.KeycloakUser{
		Email: noMFAEmail, Password: password, EmailVerified: true, RealmRoles: []string{authn.PlatformSupport},
	})
	testClient := "staff-test-" + uuid.NewString()[:8]
	kc.Admin().CreateClient(t, realm, map[string]any{
		"clientId": testClient, "publicClient": true, "directAccessGrantsEnabled": true, "standardFlowEnabled": false,
		"protocolMappers": []map[string]any{{
			"name": "audience", "protocol": "openid-connect", "protocolMapper": "oidc-audience-mapper",
			"config": map[string]string{"included.client.audience": testkit.KeycloakSupportClient, "access.token.claim": "true"},
		}},
	})

	a, err := authn.New(config.OIDC{PlatformIssuerURL: kc.Issuer(realm), PlatformClientID: testkit.KeycloakSupportClient})
	require.NoError(t, err)
	clk := clock.NewFake(time.Now())
	h := staff.Middleware(a, clk, problem.New(slog.New(slog.DiscardHandler)))(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	call := func(token string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/support/organizations", http.NoBody)
		r.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	// 1. Без второго фактора — требование подтверждения, а не отказ.
	resp := kc.Token(t, realm, url.Values{
		"grant_type": {"password"}, "client_id": {testClient}, "scope": {"openid"},
		"username": {noMFAEmail}, "password": {password},
	})
	noMFA, _ := resp["access_token"].(string) //nolint:errcheck // пустой токен уронит проверку ниже
	rec := call(noMFA)
	require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
	assert.Equal(t, challenge, rec.Header().Get("WWW-Authenticate"))

	// 2. Вход с паролем и одноразовым кодом через клиента консоли — доступ.
	b := testkit.NewBrowser(t)
	login := func(extra url.Values) string {
		redirect := "http://127.0.0.1:1/support/cb/" + uuid.NewString()
		kc.Admin().AllowRedirect(t, realm, testkit.KeycloakSupportClient, redirect)
		verifier, challengeCode := testkit.PKCE()
		start := b.Get(t, kc.AuthorizeURL(realm, testkit.KeycloakSupportClient, redirect, challengeCode, extra))
		back := b.Login(t, kc, start, testkit.Credentials{Email: email, Password: password, OTPSecret: otp})
		tok := kc.Exchange(t, realm, testkit.KeycloakSupportClient, kc.SupportClientSecret, back, redirect, verifier)
		access, _ := tok["access_token"].(string) //nolint:errcheck // пустой токен уронит проверки ниже
		return access
	}
	first := login(nil)
	p, err := a.Verify(t.Context(), first)
	require.NoError(t, err)
	assert.Equal(t, authn.ACRMFA, p.ACR)
	clk.Set(p.AuthTime.Add(time.Minute))
	assert.Equal(t, http.StatusNoContent, call(first).Code, "второй фактор подтверждён минуту назад")

	// 3. Подтверждение старше 15 минут — снова требование.
	clk.Set(p.AuthTime.Add(16 * time.Minute))
	rec = call(first)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Equal(t, challenge, rec.Header().Get("WWW-Authenticate"))

	// 4. Повторное подтверждение: вход с параметрами из требования
	// (max_age) — Keycloak спрашивает пароль и код снова, новое auth_time
	// снимает требование.
	time.Sleep(2 * time.Second)
	again := login(url.Values{"max_age": {"1"}, "acr_values": {authn.ACRMFA}})
	p2, err := a.Verify(t.Context(), again)
	require.NoError(t, err)
	require.True(t, p2.AuthTime.After(p.AuthTime))
	clk.Set(p2.AuthTime.Add(time.Minute))
	assert.Equal(t, http.StatusNoContent, call(again).Code)
}
