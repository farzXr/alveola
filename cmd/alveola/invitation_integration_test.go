//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// startKeycloakApp — приложение с настоящим Keycloak (setEnvKeycloak) и
// таблицами ClickHouse; остановка — по окончании теста.
func startKeycloakApp(t *testing.T) (addrs, testkit.KeycloakServer, string) {
	t.Helper()
	a, kc := setEnvKeycloak(t)
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, &strings.Builder{}))
	done := startRun(t, a)
	t.Cleanup(func() {
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(20 * time.Second):
			t.Error("приложение не остановилось")
		}
	})
	return a, kc, "http://" + a.public
}

// memberPassword — пароль учётных записей участников в тестовом Keycloak.
const memberPassword = "Пароль-участника-123" //nolint:gosec // пароль учётной записи тестового Keycloak

// signUp — самостоятельная регистрация учётной записи на странице
// Keycloak и вход через BFF (US-101, шаг 1): сессия есть, организации
// нет.
func signUp(t *testing.T, kc testkit.KeycloakServer, base, email, first string) *testkit.Browser {
	t.Helper()
	b := testkit.NewBrowser(t)
	start := b.Get(t, base+"/api/v1/auth/login")
	require.Equal(t, http.StatusFound, start.StatusCode, start.Body)
	back := b.Register(t, kc, start, testkit.Credentials{
		Email: email, Password: memberPassword, FirstName: first, LastName: "Тестов",
	})
	cb := b.Get(t, back.Location())
	require.Equal(t, http.StatusFound, cb.StatusCode, cb.Body)
	return b
}

// registerOwner — владелец регистрирует организацию (US-101) и дожидается
// её в своей сессии.
func registerOwner(t *testing.T, kc testkit.KeycloakServer, base string) (*testkit.Browser, string) {
	t.Helper()
	email := "owner-" + uuid.NewString()[:8] + "@example.test"
	b := signUp(t, kc, base, email, "Анна")
	created := csrfRequest(t, b, base, http.MethodPost, "/api/v1/organizations",
		`{"name":"Гимназия № 1","ownerEmail":"`+email+`"}`, uuid.NewString())
	require.Equal(t, http.StatusCreated, created.StatusCode, created.Body)
	var org map[string]any
	require.NoError(t, json.Unmarshal([]byte(created.Body), &org))
	orgID, _ := org["id"].(string) //nolint:errcheck // пустой идентификатор уронит проверку ниже
	require.Eventually(t, func() bool { return me(t, b, base)["organizationId"] == orgID },
		30*time.Second, 300*time.Millisecond, "организация в сессии владельца")
	return b, orgID
}

var invitationLink = regexp.MustCompile(`http://\S+/invitations/([A-Za-z0-9_-]{43})`)

// inviteByEmail — владелец (либо администратор) b приглашает адрес с ролью
// role; возвращает токен из письма-приглашения.
func inviteByEmail(t *testing.T, a addrs, b *testkit.Browser, base, orgID, email, role string) string {
	t.Helper()
	resp := csrfRequest(t, b, base, http.MethodPost, "/api/v1/organizations/"+orgID+"/invitations",
		`{"email":"`+email+`","role":"`+role+`"}`, uuid.NewString())
	require.Equal(t, http.StatusCreated, resp.StatusCode, resp.Body)
	msgs := a.mail.WaitFor(t, email, 1, 30*time.Second)
	text, err := a.mail.Text(t.Context(), msgs[len(msgs)-1].ID)
	require.NoError(t, err)
	m := invitationLink.FindStringSubmatch(text)
	require.NotNil(t, m, "ссылка приглашения в письме:\n%s", text)
	return m[1]
}

// joinByInvitation — приглашённый регистрируется, принимает приглашение
// и дожидается организации в сессии.
func joinByInvitation(t *testing.T, kc testkit.KeycloakServer, base, orgID, email, token string) (*testkit.Browser, map[string]any) {
	t.Helper()
	b := signUp(t, kc, base, email, "Пётр")
	accepted := csrfRequest(t, b, base, http.MethodPost, "/api/v1/invitations/"+token+"/accept", "", uuid.NewString())
	require.Equal(t, http.StatusOK, accepted.StatusCode, accepted.Body)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(accepted.Body), &m))
	require.Eventually(t, func() bool { return me(t, b, base)["organizationId"] == orgID },
		30*time.Second, 300*time.Millisecond, "организация в сессии приглашённого")
	return b, m
}

// US-201: владелец приглашает коллегу с ролью Admin — коллега получает
// письмо со ссылкой активации; после регистрации и принятия приглашения
// он участник организации с ролью Admin, учётная запись привязана к
// организации, и доступ ограничен ролью Admin: управление участниками
// (перечень приглашений, приглашение) доступно, а назначение роли Owner —
// нет (403). Повторное принятие той же ссылки — 404.
func TestServe_US201_Invitation(t *testing.T) {
	a, kc, base := startKeycloakApp(t)
	owner, orgID := registerOwner(t, kc, base)

	email := "admin-" + uuid.NewString()[:8] + "@example.test"
	token := inviteByEmail(t, a, owner, base, orgID, email, "admin")
	msgs := a.mail.WaitFor(t, email, 1, time.Second)
	assert.Equal(t, "[Alveola] Приглашение в организацию «Гимназия № 1»", msgs[0].Subject)

	pending := owner.Get(t, base+"/api/v1/organizations/"+orgID+"/invitations")
	require.Equal(t, http.StatusOK, pending.StatusCode, pending.Body)
	assert.Contains(t, pending.Body, `"email":"`+email+`"`)
	assert.Contains(t, pending.Body, `"status":"pending"`)

	admin, member := joinByInvitation(t, kc, base, orgID, email, token)
	assert.Equal(t, "admin", member["role"])
	assert.Equal(t, "active", member["status"])
	assert.Equal(t, email, member["email"])
	user := me(t, admin, base)
	assert.Equal(t, "admin", user["orgRole"])
	assert.Equal(t, "Гимназия № 1", user["organizationName"])
	userID, _ := user["userId"].(string)                                                               //nolint:errcheck // пустой идентификатор уронит запрос ниже
	attrs, _ := kc.Admin().User(t, testkit.KeycloakClientRealm, userID)["attributes"].(map[string]any) //nolint:errcheck // nil уронит проверку
	assert.Equal(t, []any{orgID}, attrs["tenant_id"], "учётная запись привязана к организации")

	// Доступ ограничен ролью Admin.
	latest := admin.Get(t, base+"/api/v1/organizations/"+orgID+"/telemetry/latest")
	assert.Equal(t, http.StatusOK, latest.StatusCode, latest.Body)
	list := admin.Get(t, base+"/api/v1/organizations/"+orgID+"/invitations")
	assert.Equal(t, http.StatusOK, list.StatusCode, "администратор управляет приглашениями: %s", list.Body)
	assert.NotContains(t, list.Body, email, "принятое приглашение — не действующее")
	boss := csrfRequest(t, admin, base, http.MethodPost, "/api/v1/organizations/"+orgID+"/invitations",
		`{"email":"boss@example.test","role":"owner"}`, uuid.NewString())
	assert.Equal(t, http.StatusForbidden, boss.StatusCode, "роль Owner назначает только владелец: %s", boss.Body)

	// Ссылка одноразовая.
	again := signUp(t, kc, base, "late-"+uuid.NewString()[:8]+"@example.test", "Иван")
	replay := csrfRequest(t, again, base, http.MethodPost, "/api/v1/invitations/"+token+"/accept", "", uuid.NewString())
	assert.Equal(t, http.StatusNotFound, replay.StatusCode, replay.Body)
}
