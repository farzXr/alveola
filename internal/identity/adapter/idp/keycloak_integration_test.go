//go:build integration

package idp_test

import (
	"os"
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
