//go:build integration

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ids — значения поля field элементов items ответа перечня.
func ids(t *testing.T, body, field string) []string {
	t.Helper()
	var list struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list), body)
	out := []string{}
	for _, it := range list.Items {
		v, _ := it[field].(string) //nolint:errcheck // отсутствие поля уронит сравнение
		out = append(out, v)
	}
	return out
}

// US-904: «Given у меня роль на площадке "Корпус А", When я открываю
// дашборд, Then в списке присутствуют только устройства корпуса А;
// нераспределённые устройства организации не отображаются» (FR-10a).
// Дашборд — перечни устройств, площадок, состояний подключения и
// текущих показаний: все сужаются на сервере, нераспределённые не
// возвращаются и по явному includeUnassigned=true, отбор площадки Б —
// пустой перечень. Владельцу — вся организация. Карточка и перечень
// несут состояние подключения (G4-17).
func TestServe_US904_ScopedDashboard(t *testing.T) {
	a, base := startApp(t)
	orgID, ownerToken := createOrgWithToken(t, a, base, uuid.New())
	org := base + "/api/v1/organizations/" + orgID
	allowSites(t, a, orgID, 2)
	siteA := createSiteAPI(t, org, ownerToken, "Корпус А")
	siteB := createSiteAPI(t, org, ownerToken, "Корпус Б")
	devA := placedDevice(t, orgID, org, ownerToken, "US904-A", siteA)
	devB := placedDevice(t, orgID, org, ownerToken, "US904-B", siteB)
	unassigned := placedDevice(t, orgID, org, ownerToken, "US904-U", "")

	engineer, token := joinWithToken(t, a, base, orgID, ownerToken, "viewer")
	status, body := bearer(t, http.MethodPatch, org+"/members/"+engineer.String(), ownerToken, `{"role":"none"}`)
	require.Equal(t, http.StatusOK, status, body)
	status, body = bearer(t, http.MethodPut, org+"/sites/"+siteA+"/members/"+engineer.String(), ownerToken, `{"role":"operator"}`)
	require.Equal(t, http.StatusOK, status, body)

	for _, path := range []string{"/devices", "/devices?includeUnassigned=true",
		"/devices?siteIds=" + siteA + "," + siteB + "&includeUnassigned=true"} {
		status, body = bearer(t, http.MethodGet, org+path, token, "")
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, []string{devA}, ids(t, body, "deviceId"), "%s — только устройства корпуса А", path)
	}
	status, body = bearer(t, http.MethodGet, org+"/devices?siteIds="+siteB, token, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Empty(t, ids(t, body, "deviceId"))
	status, body = bearer(t, http.MethodGet, org+"/devices/status", token, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, []string{devA}, ids(t, body, "deviceId"))
	status, body = bearer(t, http.MethodGet, org+"/telemetry/latest?deviceIds="+devB+","+unassigned, token, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Empty(t, ids(t, body, "deviceId"), "показания чужой площадки и нераспределённого не отдаются")
	status, body = bearer(t, http.MethodGet, org+"/sites", token, "")
	require.Equal(t, http.StatusOK, status, "перечень площадок доступен роли площадки: %s", body)
	assert.Equal(t, []string{siteA}, ids(t, body, "siteId"))

	status, body = bearer(t, http.MethodGet, org+"/devices", ownerToken, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.ElementsMatch(t, []string{devA, devB, unassigned}, ids(t, body, "deviceId"), "владельцу — вся организация")
	assert.Contains(t, body, `"connectivity":{`, "состояние подключения в перечне")
	status, body = bearer(t, http.MethodGet, org+"/devices/"+devA, token, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"connectivity":{"deviceId":"`+devA+`"`)
}

// FR-28a, SA/10-role-policy.md («настройка своих каналов связи» — «своё»
// у всех ролей): участник с ролью только на площадке видит свой канал —
// адрес учётной записи, — получает параметры push-подписки и доходит до
// добавления канала (push без ключа VAPID — 422 модуля, а не 404 доступа).
// Канал владельца для него неотличим от несуществующего: удаление и
// подтверждение — 404 с тем же телом.
func TestServe_SiteRoleOwnChannels(t *testing.T) {
	a, base := startApp(t)
	orgID, ownerToken := createOrgWithToken(t, a, base, uuid.New())
	org := base + "/api/v1/organizations/" + orgID
	allowSites(t, a, orgID, 1)
	site := createSiteAPI(t, org, ownerToken, "Корпус А")
	engineer, token := joinWithToken(t, a, base, orgID, ownerToken, "viewer")
	status, body := bearer(t, http.MethodPatch, org+"/members/"+engineer.String(), ownerToken, `{"role":"none"}`)
	require.Equal(t, http.StatusOK, status, body)
	status, body = bearer(t, http.MethodPut, org+"/sites/"+site+"/members/"+engineer.String(), ownerToken, `{"role":"viewer"}`)
	require.Equal(t, http.StatusOK, status, body)

	status, body = bearer(t, http.MethodGet, org+"/notifications/channels", token, "")
	require.Equal(t, http.StatusOK, status, "свои каналы роли площадки: %s", body)
	assert.Contains(t, body, `"channel":"email"`, "адрес учётной записи — гарантированный канал")
	status, body = bearer(t, http.MethodGet, org+"/notifications/push-config", token, "")
	require.Equal(t, http.StatusOK, status, "параметры push роли площадки: %s", body)
	assert.Contains(t, body, `"crossBorderNotice":{`)
	status, body = bearer(t, http.MethodPost, org+"/notifications/channels", token,
		`{"channel":"push","pushProvider":"webpush","address":"{\"endpoint\":\"https://fcm.googleapis.com/fcm/send/x\"}"}`)
	require.Equal(t, http.StatusUnprocessableEntity, status, "запрос дошёл до модуля: %s", body)

	status, body = bearer(t, http.MethodGet, org+"/notifications/channels", ownerToken, "")
	require.Equal(t, http.StatusOK, status, body)
	owners := ids(t, body, "id")
	require.Len(t, owners, 1, body)
	missing := uuid.NewString()
	for _, path := range []string{"/notifications/channels/{id}", "/notifications/channels/{id}/verify"} {
		method, payload := http.MethodDelete, ""
		if strings.HasSuffix(path, "/verify") {
			method, payload = http.MethodPost, `{"code":"123456"}`
		}
		fs, fb := bearer(t, method, org+strings.Replace(path, "{id}", owners[0], 1), token, payload)
		ms, mb := bearer(t, method, org+strings.Replace(path, "{id}", missing, 1), token, payload)
		require.Equal(t, http.StatusNotFound, fs, "канал владельца — 404: %s", fb)
		assert.Equal(t, ms, fs)
		assert.Equal(t, problemBody(t, mb), problemBody(t, fb), "канал владельца неотличим от несуществующего")
	}
	status, body = bearer(t, http.MethodGet, org+"/notifications/channels", ownerToken, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, owners, ids(t, body, "id"), "канал владельца не удалён")
}
