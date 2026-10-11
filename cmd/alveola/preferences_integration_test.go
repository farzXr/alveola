//go:build integration

package main

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// US-604 (FR-28, FR-30) сквозь процесс serve: владелец читает настройки
// по умолчанию с версией, без If-Match изменить их нельзя (428), push без
// подписки включить нельзя (400), неизвестный пояс — 422; окно «Не
// беспокоить» по Москве сохраняется с новой версией и читается обратно,
// изменение по прежней версии — 412. Строка — в организации владельца.
func TestServe_US604_NotificationPreferences(t *testing.T) {
	a, base := startApp(t)
	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	path := base + "/api/v1/organizations/" + orgID + "/notifications/preferences"

	status, h, body := apiCall(t, http.MethodGet, path, token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, `{"channels":["email","push"],"criticalChannelDuringDnd":"email"}`, body)
	etag := h.Get("ETag")
	require.NotEmpty(t, etag)

	night := `{"channels":["email"],"doNotDisturb":{"from":"22:00","to":"07:00","timezone":"Europe/Moscow"},"criticalChannelDuringDnd":"email"}`
	status, _, body = apiCall(t, http.MethodPut, path, token, night, "")
	require.Equal(t, http.StatusPreconditionRequired, status, body)
	status, _, body = apiCall(t, http.MethodPut, path, token, `{"channels":["email","push"],"criticalChannelDuringDnd":"email"}`, etag)
	require.Equal(t, http.StatusBadRequest, status, "push без подписки: %s", body)
	status, _, body = apiCall(t, http.MethodPut, path, token,
		`{"channels":["email"],"doNotDisturb":{"from":"22:00","to":"07:00","timezone":"Moscow"},"criticalChannelDuringDnd":"email"}`, etag)
	require.Equal(t, http.StatusUnprocessableEntity, status, body)

	status, h, body = apiCall(t, http.MethodPut, path, token, night, etag)
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, night, body)
	saved := h.Get("ETag")
	assert.NotEqual(t, etag, saved)
	status, h, body = apiCall(t, http.MethodGet, path, token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, night, body)
	assert.Equal(t, saved, h.Get("ETag"))
	status, _, body = apiCall(t, http.MethodPut, path, token, night, etag)
	require.Equal(t, http.StatusPreconditionFailed, status, body)

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(t.Context())) }()
	var tenant string
	require.NoError(t, conn.QueryRow(t.Context(),
		`SELECT tenant_id::text FROM notifications.notification_preferences WHERE user_id = $1`, owner).Scan(&tenant))
	assert.Equal(t, orgID, tenant)
}
