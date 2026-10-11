//go:build integration

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// joinWithToken — владелец (токен ownerToken) приглашает нового
// пользователя с ролью role, приглашённый принимает приглашение по
// ссылке из письма (Mailpit) своим токеном без организации. Адрес
// приглашения — адрес из токена testkit (<user>@example.test).
// Возвращает пользователя и его токен с организацией.
func joinWithToken(t *testing.T, a addrs, base, orgID, ownerToken, role string) (uuid.UUID, string) {
	t.Helper()
	user := uuid.New()
	email := user.String() + "@example.test"
	status, body := bearer(t, http.MethodPost, base+"/api/v1/organizations/"+orgID+"/invitations", ownerToken,
		`{"email":"`+email+`","role":"`+role+`"}`)
	require.Equal(t, http.StatusCreated, status, body)
	msgs := a.mail.WaitFor(t, email, 1, 30*time.Second)
	text, err := a.mail.Text(t.Context(), msgs[len(msgs)-1].ID)
	require.NoError(t, err)
	m := invitationLink.FindStringSubmatch(text)
	require.NotNil(t, m, "ссылка приглашения в письме:\n%s", text)
	status, body = bearer(t, http.MethodPost, base+"/api/v1/invitations/"+m[1]+"/accept", a.idp.Token(t, user, uuid.Nil), "")
	require.Equal(t, http.StatusOK, status, body)
	return user, a.idp.Token(t, user, uuid.MustParse(orgID))
}

// US-209: «Given у меня роль Admin, When я открываю раздел подписки, Then
// операции изменения недоступны и попытка вызова отклоняется». Владелец
// читает подписку — пробный период с границами; Admin получает 403 и на
// чтение, и на каждую изменяющую операцию; владельцу изменяющие операции
// до оплаты (R3) отвечают 404.
func TestServe_US209_SubscriptionOwnerOnly(t *testing.T) {
	a, base := startApp(t)
	owner := uuid.New()
	orgID, ownerToken := createOrgWithToken(t, a, base, owner)
	_, adminToken := joinWithToken(t, a, base, orgID, ownerToken, "admin")
	sub := base + "/api/v1/organizations/" + orgID + "/subscription"

	status, body := bearer(t, http.MethodGet, sub, ownerToken, "")
	require.Equal(t, http.StatusOK, status, body)
	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &got))
	assert.Equal(t, orgID, got["id"])
	assert.Equal(t, "trial", got["plan"])
	assert.Equal(t, "trial", got["status"])
	ps, _ := got["periodStart"].(string) //nolint:errcheck // не строка — ошибка разбора ниже
	pe, _ := got["periodEnd"].(string)   //nolint:errcheck // не строка — ошибка разбора ниже
	start, err := time.Parse(time.RFC3339, ps)
	require.NoError(t, err)
	end, err := time.Parse(time.RFC3339, pe)
	require.NoError(t, err)
	assert.Equal(t, 14*24*time.Hour, end.Sub(start), "пробный период — 14 дней")

	status, body = bearer(t, http.MethodGet, sub, adminToken, "")
	assert.Equal(t, http.StatusForbidden, status, "Admin не читает подписку: %s", body)
	for _, op := range []struct{ method, url, body string }{
		{http.MethodPut, sub, `{"plan":"pro"}`},
		{http.MethodPost, sub + "/checkout", `{"plan":"basic","billingPeriod":"annual","paymentMethod":"invoice"}`},
		{http.MethodPost, sub + "/cancel", ""},
		{http.MethodPost, sub + "/resume", ""},
	} {
		status, body := bearer(t, op.method, op.url, adminToken, op.body)
		assert.Equal(t, http.StatusForbidden, status, "Admin: %s %s: %s", op.method, op.url, body)
		status, body = bearer(t, op.method, op.url, ownerToken, op.body)
		assert.Equal(t, http.StatusNotFound, status, "владелец до R3: %s %s: %s", op.method, op.url, body)
	}
}
