package httpin_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	tenantport "alveola/internal/tenant/port"
)

// US-214 (Gateway): исчерпанный предел пользователей при приглашении и
// при приёме приглашения — 429 quota-exceeded (а не 409 conflict) с
// полем quota: ресурс, занятое, предел — и пояснением в detail.
func TestInvitations_QuotaExceeded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, owner := uuid.New(), uuid.New()
	over := apperr.OverQuota(apperr.Quota{Resource: "users", Current: 5, Limit: 5}, assert.AnError,
		"Достигнут предел тарифа по числу пользователей: занято 5 из 5.")
	e.tenants.EXPECT().InviteUser(mock.Anything, mock.Anything).Return(tenantport.InviteUserResponse{}, over).Once()
	e.tenants.EXPECT().AcceptInvitation(mock.Anything, mock.Anything).Return(tenantport.AcceptInvitationResponse{}, over).Once()

	for _, req := range []struct{ path, token, body string }{
		{"/api/v1/organizations/" + tenant.String() + "/invitations", e.idp.Token(t, owner, tenant), `{"email":"sixth@example.test"}`},
		{"/api/v1/invitations/" + strings.Repeat("t", 43) + "/accept", e.idp.Token(t, uuid.New(), uuid.Nil), ""},
	} {
		status, h, body := e.do(t, http.MethodPost, req.path, req.token, req.body)
		require.Equal(t, http.StatusTooManyRequests, status, string(body))
		assert.Equal(t, "application/problem+json", h.Get("Content-Type"))
		var p struct {
			Type   string `json:"type"`
			Detail string `json:"detail"`
			Quota  struct {
				Resource string `json:"resource"`
				Current  int    `json:"current"`
				Limit    int    `json:"limit"`
			} `json:"quota"`
		}
		require.NoError(t, json.Unmarshal(body, &p))
		assert.Equal(t, "https://api.alveola.ru/problems/quota-exceeded", p.Type)
		assert.Equal(t, "users", p.Quota.Resource)
		assert.Equal(t, 5, p.Quota.Current)
		assert.Equal(t, 5, p.Quota.Limit)
		assert.Contains(t, p.Detail, "занято 5 из 5")
	}
}
