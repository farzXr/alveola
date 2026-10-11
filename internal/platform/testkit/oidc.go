package testkit

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"alveola/internal/platform/config"
)

// Области и клиенты поставщика идентичности тестов — те же имена, что в
// dev (.env.example): токены проверяет тот же authn.Authenticator, что в
// приложении.
const (
	OIDCClientRealm   = "alveola"
	OIDCPlatformRealm = "alveola-platform"
	OIDCClientID      = "alveola-bff"
	OIDCPlatformID    = "alveola-support"
)

// OIDCProvider — поставщик идентичности в httptest: документ
// обнаружения и набор ключей двух областей по путям Keycloak
// (/realms/<область>/…) и выпуск подписанных токенов доступа.
//
// Нужен тестам HTTP API: настоящий Keycloak (Keycloak(t)) запускается
// десятки секунд и требует настройки области, а проверке обработчика
// важен только токен, который проходит authn.Verify. Разбор токенов
// настоящего Keycloak проверяет platform/authn (R0.2.13).
type OIDCProvider struct {
	srv *httptest.Server
	key *rsa.PrivateKey
	kid string
}

// OIDC запускает поставщика идентичности на время теста.
func OIDC(t testing.TB) *OIDCProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("testkit: ключ поставщика идентичности: %v", err)
	}
	p := &OIDCProvider{key: key, kid: "testkit-" + uuid.NewString()[:8]}
	mux := http.NewServeMux()
	for _, realm := range []string{OIDCClientRealm, OIDCPlatformRealm} {
		mux.HandleFunc("GET /realms/"+realm+"/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
			endpoints := p.Issuer(realm) + "/protocol/openid-connect"
			writeJSON(w, map[string]string{
				"issuer":                 p.Issuer(realm),
				"jwks_uri":               endpoints + "/certs",
				"authorization_endpoint": endpoints + "/auth",
				"token_endpoint":         endpoints + "/token",
				"end_session_endpoint":   endpoints + "/logout",
			})
		})
		// Обмена кода нет: поставщик выпускает токены доступа только
		// Token и Sign. Код и токен обновления BFF отвергаются, как
		// Keycloak отвергает чужой код (invalid_grant, R0.4.2).
		mux.HandleFunc("POST /realms/"+realm+"/protocol/openid-connect/token", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`)) //nolint:errcheck // тестовый сервер
		})
		mux.HandleFunc("POST /realms/"+realm+"/protocol/openid-connect/logout", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
		mux.HandleFunc("GET /realms/"+realm+"/protocol/openid-connect/certs", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
				Key: &p.key.PublicKey, KeyID: p.kid, Algorithm: string(jose.RS256), Use: "sig",
			}}})
		})
	}
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v) //nolint:errcheck // тестовый сервер
}

// Issuer — издатель области realm.
func (p *OIDCProvider) Issuer(realm string) string { return p.srv.URL + "/realms/" + realm }

// Config — раздел конфигурации oidc для обеих областей.
func (p *OIDCProvider) Config() config.OIDC {
	return config.OIDC{
		IssuerURL: p.Issuer(OIDCClientRealm), ClientID: OIDCClientID,
		PlatformIssuerURL: p.Issuer(OIDCPlatformRealm), PlatformClientID: OIDCPlatformID,
	}
}

// BFFConfig — Config с включённым входом через BFF (R0.4.2): секрет
// клиента и адрес возврата redirectURL. Перенаправление на страницу входа
// строится по документу обнаружения; обмен кода поставщик отвергает.
func (p *OIDCProvider) BFFConfig(redirectURL string) config.OIDC {
	c := p.Config()
	c.ClientSecret = "testkit-bff-secret" // #nosec G101 -- секрет клиента тестового поставщика
	c.RedirectURL = redirectURL
	return c
}

// Token — токен доступа пользователя user организации tenant в области
// клиентов, действительный 10 минут: утверждения — как у токена Keycloak
// после входа паролем (R0.2.13).
func (p *OIDCProvider) Token(t testing.TB, user, tenant uuid.UUID) string {
	t.Helper()
	now := time.Now()
	return p.Sign(t, map[string]any{
		"iss":       p.Issuer(OIDCClientRealm),
		"sub":       user.String(),
		"aud":       []string{OIDCClientID, "account"},
		"exp":       now.Add(10 * time.Minute).Unix(),
		"iat":       now.Unix(),
		"auth_time": now.Unix(),
		"tenant_id": tenant.String(),
		// email, email_verified, name — области email и profile Keycloak
		// (R0.4.2: GET /me).
		"email":          user.String() + "@example.test",
		"email_verified": true,
		"name":           "Тестовый Пользователь",
		"acr":            "1",
		"amr":            []string{"pwd"},
	})
}

// StaffToken — токен доступа сотрудника поддержки sub области
// alveola-platform, действительный 10 минут: роль platform:support и
// второй фактор, подтверждённый сейчас (acr = "mfa", amr pwd и otp) — как
// у токена Keycloak после входа в консоль паролем и одноразовым кодом
// (R1.4.1). Токены без второго фактора и без роли — Sign.
func (p *OIDCProvider) StaffToken(t testing.TB, sub string) string {
	t.Helper()
	now := time.Now()
	return p.Sign(t, map[string]any{
		"iss":          p.Issuer(OIDCPlatformRealm),
		"sub":          sub,
		"aud":          OIDCPlatformID,
		"exp":          now.Add(10 * time.Minute).Unix(),
		"iat":          now.Unix(),
		"auth_time":    now.Unix(),
		"acr":          "mfa",
		"amr":          []string{"pwd", "otp"},
		"realm_access": map[string]any{"roles": []string{"platform:support"}},
	})
}

// MFAToken — токен доступа, как Token, но с подтверждённым вторым
// фактором только что (acr = mfa, amr pwd и otp, auth_time — сейчас):
// операции с необратимыми последствиями (FR-2a; удаление данных
// организации, R1.5.3).
func (p *OIDCProvider) MFAToken(t testing.TB, user, tenant uuid.UUID) string {
	t.Helper()
	now := time.Now()
	return p.Sign(t, map[string]any{
		"iss": p.Issuer(OIDCClientRealm), "sub": user.String(), "aud": []string{OIDCClientID, "account"},
		"exp": now.Add(10 * time.Minute).Unix(), "iat": now.Unix(), "auth_time": now.Unix(), "tenant_id": tenant.String(),
		"email": user.String() + "@example.test", "email_verified": true, "name": "Тестовый Пользователь",
		"acr": "mfa", "amr": []string{"pwd", "otp"},
	})
}

// Sign подписывает произвольный набор утверждений ключом поставщика
// (просроченный токен, чужой адресат).
func (p *OIDCProvider) Sign(t testing.TB, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: p.key, KeyID: p.kid}},
		(&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatalf("testkit: подпись токена: %v", err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("testkit: утверждения токена: %v", err)
	}
	obj, err := signer.Sign(payload)
	if err != nil {
		t.Fatalf("testkit: подпись токена: %v", err)
	}
	raw, err := obj.CompactSerialize()
	if err != nil {
		t.Fatalf("testkit: токен: %v", err)
	}
	return raw
}
