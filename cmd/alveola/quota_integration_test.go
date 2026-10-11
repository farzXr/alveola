//go:build integration

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// US-214: «When предпринята попытка создать пользователя сверх предела,
// Then операция отклонена с указанием исчерпанного предела и его значения
// (код 429), а не с сообщением о конфликте». Пробный тариф — 3
// пользователя (14-pricing-model.md, раздел 2): владелец и два принятых
// участника занимают все места, приглашение четвёртого — 429
// quota-exceeded с полем quota {users, 3, 3}; приглашение не создано.
func TestServe_US214_UserLimit(t *testing.T) {
	a, base := startApp(t)
	owner := uuid.New()
	orgID, ownerToken := createOrgWithToken(t, a, base, owner)
	for range 2 {
		joinWithToken(t, a, base, orgID, ownerToken, "viewer")
	}
	invitations := base + "/api/v1/organizations/" + orgID + "/invitations"

	status, body := bearer(t, http.MethodPost, invitations, ownerToken, `{"email":"fourth@example.test","role":"viewer"}`)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	var p struct {
		Type   string `json:"type"`
		Status int    `json:"status"`
		Detail string `json:"detail"`
		Quota  *struct {
			Resource string `json:"resource"`
			Current  int    `json:"current"`
			Limit    int    `json:"limit"`
		} `json:"quota"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &p))
	assert.Equal(t, "https://api.alveola.ru/problems/quota-exceeded", p.Type)
	assert.Equal(t, http.StatusTooManyRequests, p.Status)
	require.NotNil(t, p.Quota, "поле quota: %s", body)
	assert.Equal(t, "users", p.Quota.Resource)
	assert.Equal(t, 3, p.Quota.Current)
	assert.Equal(t, 3, p.Quota.Limit)
	assert.Contains(t, p.Detail, "пользователей: занято 3 из 3")

	status, body = bearer(t, http.MethodGet, invitations+"?status=pending", ownerToken, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.NotContains(t, body, "fourth@example.test", "приглашение сверх предела не создано")
}
