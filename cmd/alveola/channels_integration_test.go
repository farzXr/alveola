//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// US-611 сквозь приложение: у владельца новой организации канал EMAIL —
// адрес его учётной записи — есть сразу (событие добавления участника
// либо первое обращение к перечню), подтверждён и показывается по маске;
// в базе адрес только шифротекстом ключом организации, ключ организации —
// только обёрнутым. Канал без подключённого провайдера (push до R0.8.6,
// SMS до R3) — 422 с пояснением; адрес учётной записи не удаляется (409).
func TestServe_US611_ContactChannels(t *testing.T) {
	a, base := startApp(t)
	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	channels := base + "/api/v1/organizations/" + orgID + "/notifications/channels"
	email := owner.String() + "@example.test"

	status, _, body := apiCall(t, http.MethodGet, channels, token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	var list struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Items, 1, body)
	ch := list.Items[0]
	assert.Equal(t, "email", ch["channel"])
	assert.Equal(t, "verified", ch["verificationStatus"])
	assert.Equal(t, email[:1]+"***@example.test", ch["maskedAddress"])
	assert.NotContains(t, body, email, "адрес целиком API не возвращает")

	admin, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	var (
		sealed, mac []byte
		keys        int
	)
	require.NoError(t, admin.QueryRow(t.Context(), `
		SELECT address_ciphertext, address_hmac,
		       (SELECT count(*) FROM platform.tenant_keys k WHERE k.tenant_id = c.tenant_id)
		FROM notifications.contact_channels c WHERE channel_id = $1`, ch["id"]).Scan(&sealed, &mac, &keys))
	assert.Equal(t, byte(2), sealed[0], "шифротекст ключом организации")
	assert.NotContains(t, string(sealed), email)
	assert.Len(t, mac, 32)
	assert.Equal(t, 1, keys, "одна версия ключа организации")

	status, _, body = apiCall(t, http.MethodPost, channels, token,
		`{"channel":"push","pushProvider":"webpush","address":"{\"endpoint\":\"https://fcm.googleapis.com/fcm/send/x\"}"}`, "")
	require.Equal(t, http.StatusUnprocessableEntity, status, body)
	assert.Contains(t, problemBody(t, body)["detail"], "пока недоступен")

	id, _ := ch["id"].(string) //nolint:errcheck // пустой идентификатор уронит проверку ниже
	status, _, body = apiCall(t, http.MethodDelete, channels+"/"+id, token, "", "")
	require.Equal(t, http.StatusConflict, status, body)

	// Повторный перечень — тот же канал: событие добавления участника и
	// первое обращение к перечню не завели второго.
	require.Eventually(t, func() bool {
		status, _, body = apiCall(t, http.MethodGet, channels, token, "", "")
		return status == http.StatusOK && strings.Count(body, `"channel":"email"`) == 1
	}, 10*time.Second, 200*time.Millisecond, body)
}
