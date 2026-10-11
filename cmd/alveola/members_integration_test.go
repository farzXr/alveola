//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// directGrantClient — клиент теста области клиентов с прямой выдачей по
// паролю и теми же преобразователями, что у alveola-bff (адресат и
// tenant_id): токен в заголовке Authorization, выпущенный ДО смены роли,
// показывает, что решение о доступе не зависит от содержимого токена.
func directGrantClient(t *testing.T, kc testkit.KeycloakServer) string {
	t.Helper()
	client := "members-test-" + uuid.NewString()[:8]
	kc.Admin().CreateClient(t, testkit.KeycloakClientRealm, map[string]any{
		"clientId": client, "publicClient": true, "directAccessGrantsEnabled": true, "standardFlowEnabled": false,
		"protocolMappers": []map[string]any{
			{"name": "audience", "protocol": "openid-connect", "protocolMapper": "oidc-audience-mapper",
				"config": map[string]string{"included.client.audience": testkit.KeycloakBFFClient, "access.token.claim": "true"}},
			{"name": "tenant_id", "protocol": "openid-connect", "protocolMapper": "oidc-usermodel-attribute-mapper",
				"config": map[string]string{"user.attribute": "tenant_id", "claim.name": "tenant_id", "jsonType.label": "String",
					"access.token.claim": "true"}},
		},
	})
	return client
}

// bearer — запрос с токеном в заголовке.
func bearer(t *testing.T, method, rawURL, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, rawURL, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	if method != http.MethodGet {
		req.Header.Set("Idempotency-Key", uuid.NewString())
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // тест
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(raw)
}

// US-211: владелец меняет роль принятого участника — новая роль действует
// на следующий же запрос участника (с тем же токеном, выпущенным до
// смены), а его сессии BFF завершаются; после нового входа — та же новая
// роль. Владелец исключает участника — его учётная запись отключается
// (вход невозможен), роли и права отозваны (организация ему больше не
// видна), почта и имя затёрты, сессии завершены.
func TestServe_US211_RoleChangeAndRemoval(t *testing.T) {
	a, kc, base := startKeycloakApp(t)
	owner, orgID := registerOwner(t, kc, base)
	email := "member-" + uuid.NewString()[:8] + "@example.test"
	token := inviteByEmail(t, a, owner, base, orgID, email, "viewer")
	memberSession, joined := joinByInvitation(t, kc, base, orgID, email, token)
	memberID, _ := joined["userId"].(string) //nolint:errcheck // пустой идентификатор уронит запросы ниже

	client := directGrantClient(t, kc)
	tok := kc.Token(t, testkit.KeycloakClientRealm, url.Values{
		"grant_type": {"password"}, "client_id": {client}, "scope": {"openid"},
		"username": {email}, "password": {memberPassword},
	})
	access, _ := tok["access_token"].(string) //nolint:errcheck // пустой токен уронит проверки ниже
	invitations := base + "/api/v1/organizations/" + orgID + "/invitations"

	// Наблюдатель приглашениями не управляет.
	status, body := bearer(t, http.MethodGet, invitations, access, "")
	require.Equal(t, http.StatusForbidden, status, body)

	// 1. Смена роли: следующий же запрос — с новой ролью.
	members := base + "/api/v1/organizations/" + orgID + "/members"
	changed := csrfRequest(t, owner, base, http.MethodPatch, "/api/v1/organizations/"+orgID+"/members/"+memberID,
		`{"role":"admin"}`, uuid.NewString())
	require.Equal(t, http.StatusOK, changed.StatusCode, changed.Body)
	assert.Contains(t, changed.Body, `"role":"admin"`)
	status, body = bearer(t, http.MethodGet, invitations, access, "")
	assert.Equal(t, http.StatusOK, status, "новая роль действует на следующий же запрос: %s", body)

	// Сессии участника завершены (по событию); новый вход — с новой ролью.
	require.Eventually(t, func() bool {
		return memberSession.Get(t, base+"/api/v1/me").StatusCode == http.StatusUnauthorized
	}, 30*time.Second, 300*time.Millisecond, "сессия BFF участника после смены роли")
	relogin := testkit.NewBrowser(t)
	start := relogin.Get(t, base+"/api/v1/auth/login")
	back := relogin.Login(t, kc, start, testkit.Credentials{Email: email, Password: memberPassword})
	require.Equal(t, http.StatusFound, relogin.Get(t, back.Location()).StatusCode)
	assert.Equal(t, "admin", me(t, relogin, base)["orgRole"])

	list := owner.Get(t, members)
	require.Equal(t, http.StatusOK, list.StatusCode, list.Body)
	assert.Contains(t, list.Body, `"userId":"`+memberID+`"`)

	// 2. Исключение: роли отозваны на следующий же запрос.
	removed := csrfRequest(t, owner, base, http.MethodDelete, "/api/v1/organizations/"+orgID+"/members/"+memberID, "", uuid.NewString())
	require.Equal(t, http.StatusNoContent, removed.StatusCode, removed.Body)
	status, body = bearer(t, http.MethodGet, base+"/api/v1/organizations/"+orgID+"/telemetry/latest", access, "")
	assert.Equal(t, http.StatusNotFound, status, "организация исключённому не видна: %s", body)

	// Учётная запись отключена, сессии завершены.
	require.Eventually(t, func() bool {
		return kc.Admin().User(t, testkit.KeycloakClientRealm, memberID)["enabled"] == false
	}, 30*time.Second, 300*time.Millisecond, "учётная запись исключённого отключена")
	require.Eventually(t, func() bool {
		return relogin.Get(t, base+"/api/v1/me").StatusCode == http.StatusUnauthorized
	}, 30*time.Second, 300*time.Millisecond, "сессия BFF исключённого")
	form := url.Values{"grant_type": {"password"}, "client_id": {client}, "username": {email}, "password": {memberPassword}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		kc.Issuer(testkit.KeycloakClientRealm)+"/protocol/openid-connect/token", strings.NewReader(form.Encode()))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.NotEqual(t, http.StatusOK, resp.StatusCode, "исключённый не входит")

	// Персональные данные затёрты в участниках и профиле.
	pgConn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, pgConn.Close(context.Background())) }()
	// Адрес хранится шифротекстом и имитовставкой (R0.10.8): исключённого
	// не находит ни имитовставка его адреса, ни шифротекст его профиля.
	mac, err := accountEmails(t, a).Lookup(uuid.MustParse(orgID), email)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		var n int
		require.NoError(t, pgConn.QueryRow(t.Context(), `
			SELECT (SELECT count(*) FROM tenants.users WHERE email_hmac = $1 OR (user_id = $2 AND email_ciphertext IS NOT NULL))
			     + (SELECT count(*) FROM profiles.profiles WHERE user_id = $2 AND email_ciphertext IS NOT NULL)`,
			mac, memberID).Scan(&n))
		return n == 0
	}, 30*time.Second, 300*time.Millisecond, "почта исключённого не встречается в участниках и профилях")
	list = owner.Get(t, members)
	require.Equal(t, http.StatusOK, list.StatusCode, list.Body)
	var got struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(list.Body), &got))
	assert.Len(t, got.Items, 1, "в перечне — только владелец")
}
