//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/push"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/testkit"
)

// US-606, FR-27a, EN-R2.7c сквозь процесс serve (R2.7.3; провайдеры —
// поддельные серверы testkit с форматом RuStore Push и FCM HTTP v1).
//
//   - Параметры push организации: подключены RuStore и FCM (в порядке
//     резидентности), push ещё не включён владельцем.
//   - Токен RuStore до включения — 409 с пояснением; включение без
//     версии предупреждения владельцу — 422 /ownerNoticeVersion; с ней —
//     200.
//   - Токены RuStore и FCM регистрируются как push-каналы и
//     подтверждаются кодом из сообщения только с данными.
//   - Тревога уходит через RuStore Push (приоритет резидентности), FCM
//     не получает ничего; в сообщении нет персональных данных
//     (NFR-COMPL-2): ни адреса, ни устройства, ни площадки — только
//     идентификатор тревоги и нейтральный текст.
//   - Токен RuStore удалён у провайдера (404 NOT_FOUND): следующая
//     тревога уходит через FCM (резерв, 10d/05), канал RuStore отозван;
//     журнал доставок показывает провайдера каждой записи.
func TestServe_US606_NativePush(t *testing.T) {
	a := setEnv(t)
	rustore := testkit.NewRuStorePush(t)
	fcm := testkit.NewFCMPush(t)
	t.Setenv("ALVEOLA_RUSTORE_PUSH__PROJECT_ID", rustore.ProjectID)
	t.Setenv("ALVEOLA_RUSTORE_PUSH__SERVICE_TOKEN", rustore.ServiceToken)
	t.Setenv("ALVEOLA_RUSTORE_PUSH__BASE_URL", rustore.URL)
	t.Setenv("ALVEOLA_FCM__SERVICE_ACCOUNT", fcm.ServiceAccount)
	t.Setenv("ALVEOLA_FCM__BASE_URL", fcm.URL)
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, io.Discard))
	t.Cleanup(serveApp(t, a))
	base := "http://" + a.public
	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	org := base + "/api/v1/organizations/" + orgID
	channels := org + "/notifications/channels"

	status, _, body := apiCall(t, http.MethodGet, org+"/notifications/push-config", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	var cfg struct {
		Providers           []string `json:"providers"`
		OrganizationEnabled bool     `json:"organizationEnabled"`
		CrossBorderNotice   struct {
			Version string `json:"version"`
		} `json:"crossBorderNotice"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &cfg))
	assert.Equal(t, []string{"rustore", "fcm"}, cfg.Providers, "без ключа VAPID Web Push не подключён")
	assert.False(t, cfg.OrganizationEnabled)
	assert.Equal(t, notificationport.CrossBorderNoticeVersion, cfg.CrossBorderNotice.Version)

	const rsToken, fcmToken = "rustore-device-token-0001", "fcm-device-token-0002" //nolint:gosec // токены устройств поддельных провайдеров testkit
	add := func(provider, address string) (int, string) {
		status, _, body := apiCall(t, http.MethodPost, channels, token, `{"channel":"push","pushProvider":"`+provider+
			`","address":"`+address+`","consentVersion":"`+notificationport.CrossBorderNoticeVersion+`"}`, "")
		return status, body
	}
	status, body = add("rustore", rsToken)
	require.Equal(t, http.StatusConflict, status, body)
	assert.Contains(t, problemBody(t, body)["detail"], "владелец организации")

	policy := org + "/notifications/push-policy"
	status, _, body = apiCall(t, http.MethodPut, policy, token, `{"enabled":true}`, "")
	require.Equal(t, http.StatusUnprocessableEntity, status, body)
	assert.Contains(t, body, "/ownerNoticeVersion")
	status, _, body = apiCall(t, http.MethodPut, policy, token,
		`{"enabled":true,"ownerNoticeVersion":"`+notificationport.OwnerPushNoticeVersion+`"}`, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"enabled":true`)

	verify := func(fake interface {
		WaitMessage(testing.TB, string, string, time.Duration) testkit.PushMessage
	}, provider, address, mask string) string {
		status, body := add(provider, address)
		require.Equal(t, http.StatusCreated, status, body)
		var ch struct {
			ID            string `json:"id"`
			MaskedAddress string `json:"maskedAddress"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &ch))
		assert.Equal(t, mask, ch.MaskedAddress)
		m := fake.WaitMessage(t, address, push.TypeChannelVerification, 10*time.Second)
		assert.Empty(t, m.Title, "код — сообщение только с данными")
		assert.Equal(t, ch.ID, m.Data["channelId"])
		status, _, body = apiCall(t, http.MethodPost, channels+"/"+ch.ID+"/verify", token,
			`{"code":"`+m.Data["code"]+`"}`, "")
		require.Equal(t, http.StatusOK, status, body)
		return ch.ID
	}
	rsChannel := verify(rustore, "rustore", rsToken, "RuStore …0001")
	verify(fcm, "fcm", fcmToken, "FCM …0002")

	deviceID := registerDevice(t, orgID, "US606-1")
	time.Sleep(2 * time.Second) // подписчик MQTT подключается в фоне
	for _, rule := range []string{
		`{"scope":"device","deviceId":"` + deviceID + `","metric":"co2Ppm","operator":"gt","value":1000,"forDurationSec":0}`,
		`{"scope":"device","deviceId":"` + deviceID + `","metric":"temperatureC","operator":"gt","value":30,"forDurationSec":0,"severity":"critical"}`,
	} {
		status, _, body = apiCall(t, http.MethodPost, org+"/rules", token, rule, "")
		require.Equal(t, http.StatusCreated, status, body)
	}
	publish := deviceClient(t, deviceID)
	require.Equal(t, byte(0), publish(`{"co2_ppm":1500,"temperature_c":22,"humidity_pct":45}`))

	first := rustore.WaitMessage(t, rsToken, push.TypeAlert, 30*time.Second)
	assert.NotEmpty(t, first.Data["alertId"])
	assert.Equal(t, "0", first.Data["repeatIndex"])
	assert.NotEmpty(t, first.Body)
	for _, personal := range []string{owner.String(), "example.test", deviceID, "US606", orgID, "1500", "co2"} {
		assert.NotContains(t, strings.ToLower(first.Raw), strings.ToLower(personal),
			"в сообщении провайдеру нет персональных данных и показаний (NFR-COMPL-2)")
	}
	for _, m := range fcm.Messages() {
		assert.NotEqual(t, push.TypeAlert, m.Data["type"], "FCM при доступном RuStore не используется")
	}

	rustore.Fail(rsToken, testkit.PushFailure{HTTP: http.StatusNotFound, Status: "NOT_FOUND"})
	require.Equal(t, byte(0), publish(`{"co2_ppm":1500,"temperature_c":35,"humidity_pct":45}`))
	second := fcm.WaitMessage(t, fcmToken, push.TypeAlert, 30*time.Second)
	assert.NotEqual(t, first.Data["alertId"], second.Data["alertId"], "резерв — по второй тревоге")
	assert.Equal(t, "HIGH", second.Priority, "критическая тревога — высокий приоритет Android")

	type entry struct {
		AlertID      *string `json:"alertId"`
		Channel      string  `json:"channel"`
		PushProvider *string `json:"pushProvider"`
		Status       string  `json:"status"`
	}
	var log struct {
		Items []entry `json:"items"`
	}
	providers := func(alertID string) map[string]string {
		got := map[string]string{}
		for _, e := range log.Items {
			if e.Channel == "push" && e.AlertID != nil && *e.AlertID == alertID && e.PushProvider != nil {
				got[*e.PushProvider] = e.Status
			}
		}
		return got
	}
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(300 * time.Millisecond) {
		status, _, body = apiCall(t, http.MethodGet, org+"/notifications/log", token, "", "")
		require.Equal(t, http.StatusOK, status, body)
		require.NoError(t, json.Unmarshal([]byte(body), &log))
		if providers(second.Data["alertId"])["fcm"] == "sent" || time.Now().After(deadline) {
			break
		}
	}
	assert.Equal(t, map[string]string{"rustore": "sent"}, providers(first.Data["alertId"]), body)
	assert.Equal(t, "sent", providers(second.Data["alertId"])["fcm"])
	assert.Contains(t, []string{"failed", "suppressed"}, providers(second.Data["alertId"])["rustore"],
		"отказ RuStore записан до резерва")

	status, _, body = apiCall(t, http.MethodGet, channels, token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.NotContains(t, body, rsChannel, "токен, удалённый у провайдера, отозван")
	assert.Contains(t, body, "FCM …0002")
}
