package httpin_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	identityport "alveola/internal/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
)

// FR-3 (R1.8.3, Gateway): настройки федерации — только владельцу
// (organization.manage_billing; администратору — 403 без вызова модуля,
// SA/10, G1-68). Ненастроенная федерация отдаётся без протокола и
// адреса, версия — в ETag; изменение передаёт модулю настройки, секрет и
// If-Match; секрета в ответе нет. Функция недоступна организации — 403
// plan-feature-unavailable с пояснением модуля.
func TestSsoConfig(t *testing.T) {
	t.Parallel()
	tenant, user := uuid.New(), uuid.New()
	path := "/api/v1/organizations/" + tenant.String() + "/sso"
	alias := "sso-" + tenant.String()

	admin := newEnv(t)
	admin.role(authz.OrgAdmin)
	token := admin.idp.Token(t, user, tenant)
	status, _, body := admin.get(t, path, token)
	require.Equal(t, http.StatusForbidden, status, string(body))
	assert.Equal(t, "https://api.alveola.ru/problems/forbidden", problemOf(t, body)["type"])
	status, _, body = admin.put(t, path, token, `"v1"`, `{"enabled":true,"protocol":"saml","metadataUrl":"https://idp.example/saml","allowedEmailDomains":["example.com"]}`)
	require.Equal(t, http.StatusForbidden, status, string(body))

	e := newEnv(t)
	e.owner()
	token = e.idp.Token(t, user, tenant)
	e.identity.EXPECT().GetSsoConfig(mock.Anything, identityport.GetSsoConfigRequest{TenantID: tenant}).
		Return(identityport.GetSsoConfigResponse{Config: identityport.SsoConfig{AllowedEmailDomains: []string{},
			IdpAlias: alias, LoginURL: "https://app.example/login?sso=" + alias, Status: identityport.SsoNotConfigured,
			ETag: `"v1"`}}, nil).Once()
	status, h, body := e.get(t, path, token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Equal(t, `"v1"`, h.Get("ETag"))
	assert.JSONEq(t, `{"enabled":false,"allowedEmailDomains":[],"idpAlias":"`+alias+
		`","loginUrl":"https://app.example/login?sso=`+alias+`","status":"notConfigured"}`, string(body))

	e.identity.EXPECT().UpdateSsoConfig(mock.Anything, identityport.UpdateSsoConfigRequest{TenantID: tenant, IfMatch: `"v1"`,
		ClientSecret: "s3cret", Config: identityport.SsoConfig{Enabled: true, Protocol: identityport.SsoProtocolOIDC,
			MetadataURL: "https://idp.example/.well-known/openid-configuration", ClientID: "alveola",
			AllowedEmailDomains: []string{"example.com"}}}).
		Return(identityport.UpdateSsoConfigResponse{Config: identityport.SsoConfig{Enabled: true,
			Protocol: identityport.SsoProtocolOIDC, MetadataURL: "https://idp.example/.well-known/openid-configuration",
			ClientID: "alveola", AllowedEmailDomains: []string{"example.com"}, IdpAlias: alias,
			LoginURL: "https://app.example/login?sso=" + alias, Status: identityport.SsoPendingVerification, ETag: `"v2"`}}, nil).Once()
	status, h, body = e.put(t, path, token, `"v1"`, `{"enabled":true,"protocol":"oidc","metadataUrl":"https://idp.example/.well-known/openid-configuration","clientId":"alveola","clientSecret":"s3cret","allowedEmailDomains":["example.com"]}`)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Equal(t, `"v2"`, h.Get("ETag"))
	assert.NotContains(t, string(body), "s3cret")
	assert.Contains(t, string(body), `"status":"pendingVerification"`)

	status, _, body = e.put(t, path, token, "-", `{"enabled":true,"protocol":"saml","metadataUrl":"https://idp.example/saml","allowedEmailDomains":["example.com"]}`)
	require.Equal(t, http.StatusPreconditionRequired, status, string(body))

	e.identity.EXPECT().GetSsoConfig(mock.Anything, mock.Anything).Return(identityport.GetSsoConfigResponse{},
		apperr.Explained(apperr.PlanFeatureUnavailable, errors.New("тариф"), "Вход через корпоративный SSO доступен на тарифе Enterprise.")).Once()
	status, _, body = e.get(t, path, token)
	require.Equal(t, http.StatusForbidden, status, string(body))
	p := problemOf(t, body)
	assert.Equal(t, "https://api.alveola.ru/problems/plan-feature-unavailable", p["type"])
	assert.Equal(t, "Вход через корпоративный SSO доступен на тарифе Enterprise.", p["detail"])
}
