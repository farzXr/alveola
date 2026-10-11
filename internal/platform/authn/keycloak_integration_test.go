//go:build integration

package authn

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// Настоящий Keycloak (testkit, образ из 00-conventions.md, раздел 3.3):
// токен, выпущенный им по паролю, проходит проверку подписи по JWKS,
// издателя и адресата; tenant_id из hardcoded-mapper становится
// TenantID; вход только паролем не подтверждает второй фактор.
//
// Область создаётся в тесте через административный API — минимальная,
// только для проверки разбора токена. Настоящие области платформы
// импортируются из deploy/keycloak (R0.4.1).
func TestVerify_Keycloak(t *testing.T) {
	t.Parallel()
	kc := testkit.Keycloak(t)
	ctx := t.Context()
	tenant := uuid.New()
	const (
		realmName = "authn-test"
		client    = "alveola-test"
		password  = "Секрет-пароль-1" //nolint:gosec // пароль учётной записи временной тестовой области
	)

	admin := kcToken(t, kc.BaseURL, "master", url.Values{
		"grant_type": {"password"}, "client_id": {"admin-cli"},
		"username": {kc.AdminUser}, "password": {kc.AdminPassword},
	})
	realm := map[string]any{
		"realm":   realmName,
		"enabled": true,
		"clients": []map[string]any{{
			"clientId":                  client,
			"publicClient":              true,
			"directAccessGrantsEnabled": true,
			"standardFlowEnabled":       false,
			"protocolMappers": []map[string]any{
				{
					// aud токена доступа — этот клиент (по умолчанию «account»).
					"name": "audience", "protocol": "openid-connect", "protocolMapper": "oidc-audience-mapper",
					"config": map[string]string{"included.client.audience": client, "access.token.claim": "true"},
				},
				{
					// tenant_id выставляет mapper, а не пользователь (13a, раздел 6.1).
					"name": "tenant", "protocol": "openid-connect", "protocolMapper": "oidc-hardcoded-claim-mapper",
					"config": map[string]string{
						"claim.name": "tenant_id", "claim.value": tenant.String(),
						"jsonType.label": "String", "access.token.claim": "true",
					},
				},
			},
		}},
		"users": []map[string]any{{
			"username": "owner", "enabled": true, "email": "owner@example.test", "emailVerified": true,
			"firstName": "Тест", "lastName": "Владелец",
			"credentials": []map[string]any{{"type": "password", "value": password, "temporary": false}},
		}},
	}
	body, err := json.Marshal(realm)
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, kc.BaseURL+"/admin/realms", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+admin)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusCreated, resp.StatusCode, "область создана")

	access := kcToken(t, kc.BaseURL, realmName, url.Values{
		"grant_type": {"password"}, "client_id": {client}, "scope": {"openid"},
		"username": {"owner"}, "password": {password},
	})

	issuer := kc.BaseURL + "/realms/" + realmName
	a, err := New(config.OIDC{IssuerURL: issuer, ClientID: client})
	require.NoError(t, err)
	p, err := a.Verify(ctx, access)
	require.NoError(t, err)
	assert.Equal(t, RealmClient, p.Realm)
	assert.Equal(t, tenant, p.TenantID)
	assert.NotEqual(t, uuid.Nil, p.UserID, "sub Keycloak — UUID")
	assert.True(t, p.ExpiresAt.After(time.Now()))
	// Что Keycloak кладёт в токен входа паролем без настройки уровней:
	// подсказка для политики уровней области (R0.4.1).
	t.Logf("acr=%q amr=%v auth_time=%v", p.ACR, p.AMR, p.AuthTime)

	err = StaffPolicy.Check(p, time.Now())
	assert.True(t, apperr.Is(err, apperr.StepUpRequired), "вход паролем не подтверждает второй фактор: acr=%q amr=%v", p.ACR, p.AMR)

	// Тот же токен для другого адресата и для другой области не годится.
	other, err := New(config.OIDC{IssuerURL: issuer, ClientID: "another-client"})
	require.NoError(t, err)
	_, err = other.Verify(ctx, access)
	assert.True(t, apperr.Is(err, apperr.Unauthenticated), "чужой адресат")
	foreign, err := New(config.OIDC{IssuerURL: kc.BaseURL + "/realms/master", ClientID: client})
	require.NoError(t, err)
	_, err = foreign.Verify(ctx, access)
	assert.True(t, apperr.Is(err, apperr.Unauthenticated), "издатель другой области")
}

// kcToken — токен доступа по паролю (Resource Owner Password Credentials).
func kcToken(t *testing.T, base, realm string, form url.Values) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		base+"/realms/"+realm+"/protocol/openid-connect/token", strings.NewReader(form.Encode()))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	var out struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error_description"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	require.Equal(t, http.StatusOK, resp.StatusCode, "токен области %s: %s", realm, out.Error)
	return out.AccessToken
}
