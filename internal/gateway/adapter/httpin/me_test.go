package httpin_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GET /me: пользователь, организация и её название (R0.4.2). Токена в
// ответе нет — только сведения о субъекте.
func TestGetCurrentUser(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	user, tenant := uuid.New(), uuid.New()
	status, _, body := e.get(t, "/api/v1/me", e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	var got map[string]any
	require.NoError(t, json.Unmarshal(body, &got))
	assert.Equal(t, user.String(), got["userId"])
	assert.Equal(t, user.String()+"@example.test", got["email"])
	assert.Equal(t, true, got["emailVerified"])
	assert.Equal(t, "Тестовый Пользователь", got["displayName"])
	assert.Equal(t, tenant.String(), got["organizationId"])
	assert.Equal(t, "Школа № 42", got["organizationName"])
	assert.Equal(t, "owner", got["orgRole"], "роль — из tenants.users (GetEffectiveScope), для отображения")
}

// Пользователь без организации (после регистрации учётной записи):
// ответ без organizationId — контракт v1.3.2.
func TestGetCurrentUser_WithoutOrganization(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	status, _, body := e.get(t, "/api/v1/me", e.idp.Token(t, uuid.New(), uuid.Nil))
	require.Equal(t, http.StatusOK, status, string(body))
	assert.NotContains(t, string(body), "organizationId")
	assert.NotContains(t, string(body), "orgRole")

	status, _, _ = e.get(t, "/api/v1/me", "")
	assert.Equal(t, http.StatusUnauthorized, status)
}
