//go:build integration

package idp_test

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/identity/adapter/idp"
	"alveola/internal/identity/domain"
	"alveola/internal/platform/config"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

func newAdmin(t *testing.T) (*idp.KeycloakAdmin, testkit.KeycloakServer) {
	t.Helper()
	kc := testkit.Keycloak(t)
	a, err := idp.New(config.KeycloakAdmin{
		BaseURL: kc.BaseURL, Realm: testkit.KeycloakClientRealm,
		ClientID: testkit.KeycloakAdminClient, ClientSecret: config.Secret(kc.AdminClientSecret),
	}, nil)
	require.NoError(t, err)
	return a, kc
}

// Сервисная учётная запись alveola-admin (R0.4.1) читает учётную запись,
// выставляет атрибут tenant_id, не затирая остальных полей профиля, и
// просит Keycloak отправить письмо подтверждения адреса.
func TestKeycloakAdmin_Onboarding(t *testing.T) {
	t.Parallel()
	a, kc := newAdmin(t)
	ctx := t.Context()
	email := "member-" + uuid.NewString()[:8] + "@example.test"
	const password = "Пароль-участника-1" //nolint:gosec // пароль учётной записи тестового Keycloak
	id := kc.Admin().CreateUser(t, testkit.KeycloakClientRealm, testkit.KeycloakUser{
		Email: email, Password: password, FirstName: "Анна", LastName: "Смирнова",
	})

	acc, err := a.GetUser(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, domain.Account{ID: id, Email: email, Enabled: true}, acc)

	tenant := uuid.New()
	require.NoError(t, a.SetAttribute(ctx, id, "tenant_id", tenant.String()))
	acc, err = a.GetUser(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, tenant, acc.TenantID)
	rep := kc.Admin().User(t, testkit.KeycloakClientRealm, id)
	assert.Equal(t, "Анна", rep["firstName"], "профиль не затёрт")
	assert.Equal(t, "Смирнова", rep["lastName"])

	kc.Admin().AllowRedirect(t, testkit.KeycloakClientRealm, testkit.KeycloakBFFClient, "http://127.0.0.1:1/api/v1/auth/login")
	require.NoError(t, a.SendVerifyEmail(ctx, id, testkit.KeycloakBFFClient, "http://127.0.0.1:1/api/v1/auth/login"))
	msgs := kc.Mailpit.WaitFor(t, email, 1, 30*time.Second)
	assert.Contains(t, msgs[0].Subject, "Подтверждение")

	_, err = a.GetUser(ctx, uuid.NewString())
	assert.ErrorIs(t, err, domain.ErrAccountNotFound)
}

// Восстановление доступа (R0.4.5): поиск учётной записи по точному
// адресу и письмо Keycloak со ссылкой на смену пароля.
func TestKeycloakAdmin_PasswordReset(t *testing.T) {
	t.Parallel()
	a, kc := newAdmin(t)
	ctx := t.Context()
	email := "reset-" + uuid.NewString()[:8] + "@example.test"
	const password = "Старый-пароль-123" //nolint:gosec // пароль учётной записи тестового Keycloak
	id := kc.Admin().CreateUser(t, testkit.KeycloakClientRealm, testkit.KeycloakUser{Email: email, Password: password, EmailVerified: true})

	acc, err := a.FindByEmail(ctx, strings.ToUpper(email))
	require.NoError(t, err, "адрес без учёта регистра")
	assert.Equal(t, id, acc.ID)
	_, err = a.FindByEmail(ctx, "reset-@example.test")
	assert.ErrorIs(t, err, domain.ErrAccountNotFound, "подстрока адреса — не совпадение")

	redirect := "http://127.0.0.1:1/api/v1/auth/login"
	kc.Admin().AllowRedirect(t, testkit.KeycloakClientRealm, testkit.KeycloakBFFClient, redirect)
	require.NoError(t, a.ExecuteActionsEmail(ctx, id, []string{"UPDATE_PASSWORD"}, 30*time.Minute, testkit.KeycloakBFFClient, redirect))
	msgs := kc.Mailpit.WaitFor(t, email, 1, 30*time.Second)
	text, err := kc.Mailpit.Text(ctx, msgs[0].ID)
	require.NoError(t, err)
	assert.Contains(t, text, "/login-actions/action-token?key=", "ссылка на действие")
}

// Исключение участника (R0.4.8): учётная запись отключается без потери
// атрибутов профиля, её сессии завершаются — токен обновления больше не
// принимается, вход паролем невозможен; повтор — успех; учётной записи
// нет — domain.ErrAccountNotFound.
func TestKeycloakAdmin_DisableUser(t *testing.T) {
	t.Parallel()
	a, kc := newAdmin(t)
	ctx := t.Context()
	email := "removed-" + uuid.NewString()[:8] + "@example.test"
	const password = "Пароль-участника-2" //nolint:gosec // пароль учётной записи тестового Keycloak
	id := kc.Admin().CreateUser(t, testkit.KeycloakClientRealm, testkit.KeycloakUser{
		Email: email, Password: password, EmailVerified: true, FirstName: "Пётр", LastName: "Иванов",
		Attributes: map[string][]string{"tenant_id": {uuid.NewString()}},
	})
	// Клиент теста с прямой выдачей по паролю: сессия, которую отключение
	// обязано завершить.
	client := "disable-test-" + uuid.NewString()[:8]
	kc.Admin().CreateClient(t, testkit.KeycloakClientRealm, map[string]any{
		"clientId": client, "publicClient": true, "directAccessGrantsEnabled": true, "standardFlowEnabled": false,
	})
	tokenURL := kc.Issuer(testkit.KeycloakClientRealm) + "/protocol/openid-connect/token"
	grant := url.Values{"grant_type": {"password"}, "client_id": {client}, "username": {email}, "password": {password}, "scope": {"openid"}}
	tok := kc.Token(t, testkit.KeycloakClientRealm, grant)
	refresh, _ := tok["refresh_token"].(string) //nolint:errcheck // пустой токен уронит проверку ниже
	require.NotEmpty(t, refresh)

	require.NoError(t, a.DisableUser(ctx, id))
	rep := kc.Admin().User(t, testkit.KeycloakClientRealm, id)
	assert.Equal(t, false, rep["enabled"])
	assert.Equal(t, "Пётр", rep["firstName"], "профиль не затёрт")
	attrs, _ := rep["attributes"].(map[string]any) //nolint:errcheck // nil уронит проверку
	assert.NotEmpty(t, attrs["tenant_id"], "атрибуты сохранены")

	status := func(form url.Values) int {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode
	}
	assert.Equal(t, http.StatusBadRequest, status(url.Values{"grant_type": {"refresh_token"}, "client_id": {client}, "refresh_token": {refresh}}),
		"сессия завершена: токен обновления не принимается")
	assert.NotEqual(t, http.StatusOK, status(grant), "отключённая учётная запись не входит")

	require.NoError(t, a.DisableUser(ctx, id), "повтор — успех")
	assert.ErrorIs(t, a.DisableUser(ctx, uuid.NewString()), domain.ErrAccountNotFound)
}
