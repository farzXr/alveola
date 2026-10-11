//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// US-608: «Given оповещения отправлялись, When Owner открывает журнал,
// Then видны адресат, канал, время, результат и — при подавлении — его
// причина». Сквозь процесс serve: приглашение наблюдателя и письмо о
// тревоге обоим участникам — в журнале организации три записи: два письма
// о тревоге (адресаты — владелец и наблюдатель, канал email, адрес по
// маске, sent с моментом отправки) и приглашение (адресат задан адресом —
// userId null, без тревоги); отбор по тревоге — только её записи;
// наблюдателю журнал тоже доступен (organization.view).
func TestServe_US608_DeliveryLog(t *testing.T) {
	a, base := startApp(t)
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, io.Discard))
	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	viewer, viewerToken := joinWithToken(t, a, base, orgID, token, "viewer")
	org := base + "/api/v1/organizations/" + orgID
	deviceID, password := registerDevice(t, orgID, "US608-1")
	time.Sleep(2 * time.Second) // подписчик MQTT подключается в фоне
	status, _, body := apiCall(t, http.MethodPost, org+"/rules", token,
		`{"scope":"device","deviceId":"`+deviceID+`","metric":"co2Ppm","operator":"gt","value":1000,"forDurationSec":0}`, "")
	require.Equal(t, http.StatusCreated, status, body)
	require.Equal(t, byte(0), deviceClient(t, deviceID, password)(`{"co2_ppm":1500,"temperature_c":22,"humidity_pct":45}`))

	type entry struct {
		ID            string  `json:"id"`
		AlertID       *string `json:"alertId"`
		UserID        *string `json:"userId"`
		Channel       string  `json:"channel"`
		MaskedAddress string  `json:"maskedAddress"`
		Status        string  `json:"status"`
		SentAt        *string `json:"sentAt"`
	}
	var log struct {
		Items []entry `json:"items"`
	}
	require.Eventually(t, func() bool {
		status, _, body = apiCall(t, http.MethodGet, org+"/notifications/log", token, "", "")
		if status != http.StatusOK || json.Unmarshal([]byte(body), &log) != nil || len(log.Items) != 3 {
			return false
		}
		for _, e := range log.Items {
			if e.Status != "sent" {
				return false
			}
		}
		return true
	}, 30*time.Second, 300*time.Millisecond, "журнал: два письма о тревоге и приглашение отправлены: %s", body)

	var alertID string
	recipients := map[string]string{}
	for _, e := range log.Items {
		assert.Equal(t, "email", e.Channel)
		assert.NotNil(t, e.SentAt, "время отправки")
		if e.AlertID == nil {
			assert.Nil(t, e.UserID, "приглашённый — не пользователь")
			assert.Equal(t, viewer.String()[:1]+"***@example.test", e.MaskedAddress)
			continue
		}
		alertID = *e.AlertID
		require.NotNil(t, e.UserID)
		recipients[*e.UserID] = e.MaskedAddress
	}
	assert.Equal(t, map[string]string{owner.String(): owner.String()[:1] + "***@example.test",
		viewer.String(): viewer.String()[:1] + "***@example.test"}, recipients)
	assert.NotContains(t, body, owner.String()+"@example.test", "адрес целиком журнал не показывает")

	status, _, body = apiCall(t, http.MethodGet, org+"/notifications/log?alertId="+alertID, viewerToken, "", "")
	require.Equal(t, http.StatusOK, status, "наблюдателю журнал доступен: %s", body)
	require.NoError(t, json.Unmarshal([]byte(body), &log))
	assert.Len(t, log.Items, 2, "отбор по тревоге")
}
