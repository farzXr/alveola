//go:build integration

package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
	"alveola/test/devicesim/sim"
)

// US-309, FR-19, FR-19a, TC-FR19-01 сквозь serve, EMQX и симулятор: Admin
// меняет интервал офлайн-устройства — команда принята (202, accepted), в
// карточке запрошенное 60 и подтверждённого нет; устройство подключается
// (подписка на команды), Device Runtime передаёт команду через HTTP API
// брокера, устройство применяет её и подтверждает в
// devices/{id}/commands/ack — команда applied, в карточке оба значения
// совпадают, интервал симулятора — 60 с.
func TestServe_US309_IntervalCommand(t *testing.T) {
	broker := testkit.EMQX(t)
	t.Setenv("ALVEOLA_PROVISIONING__BROKER_API_URL", broker.DashboardURL)
	t.Setenv("ALVEOLA_PROVISIONING__BROKER_API_KEY", broker.APIKey)
	t.Setenv("ALVEOLA_PROVISIONING__BROKER_API_SECRET", broker.APISecret)
	a, base := startApp(t)
	orgID, token := createOrgWithToken(t, a, base, uuid.New())
	// Первый запрос с подтверждённым адресом подтверждает организацию
	// (R0.4.3): до этого она устройств не принимает.
	status, body := bearer(t, http.MethodGet, base+"/api/v1/organizations/"+orgID+"/devices", token, "")
	require.Equal(t, http.StatusOK, status, body)
	var out strings.Builder
	require.NoError(t, run(context.Background(), []string{"device", "register", "--tenant", orgID, "--serial", "US309-" + uuid.NewString()[:6]}, &out))
	deviceID := field(t, out.String(), "device_id")
	device := base + "/api/v1/organizations/" + orgID + "/devices/" + deviceID

	status, body = bearer(t, http.MethodPost, device+"/commands", token, `{"kind":"setTelemetryInterval","telemetryIntervalSec":60}`)
	require.Equal(t, http.StatusAccepted, status, body)
	var cmd map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &cmd))
	assert.Equal(t, "accepted", cmd["state"], "устройство офлайн: принята, а не применена")
	commandID, ok := cmd["commandId"].(string)
	require.True(t, ok)
	commandURL := device + "/commands/" + commandID

	card := func() map[string]any {
		status, body := bearer(t, http.MethodGet, device, token, "")
		require.Equal(t, http.StatusOK, status, body)
		var d map[string]any
		require.NoError(t, json.Unmarshal([]byte(body), &d))
		return d
	}
	require.Eventually(t, func() bool { return card()["requestedTelemetryIntervalSec"] == float64(60) },
		15*time.Second, 200*time.Millisecond, "запрошенное значение — по событию команды")
	assert.Nil(t, card()["reportedTelemetryIntervalSec"], "подтверждённого ещё нет")

	simCtx, cancel := context.WithCancel(t.Context())
	stats := make(chan sim.Stats, 1)
	go func() {
		st, _ := sim.Run(simCtx, sim.Config{ //nolint:errcheck // симулятор останавливается отменой
			BrokerURL: broker.BrokerURL, DeviceID: uuid.MustParse(deviceID), TLS: broker.DeviceTLS(t, deviceID),
			Interval: 300 * time.Second, HeartbeatInterval: time.Second, Logger: slog.New(slog.DiscardHandler),
		})
		stats <- st
	}()
	require.Eventually(t, func() bool {
		status, body := bearer(t, http.MethodGet, commandURL, token, "")
		return status == http.StatusOK && strings.Contains(body, `"state":"applied"`)
	}, 30*time.Second, 300*time.Millisecond, "устройство подтвердило команду")
	require.Eventually(t, func() bool { return card()["reportedTelemetryIntervalSec"] == float64(60) },
		15*time.Second, 200*time.Millisecond, "подтверждённое значение совпало с запрошенным")
	cancel()
	st := <-stats
	assert.Equal(t, time.Minute, st.Interval)
	assert.Equal(t, 1, st.Commands)

	status, body = bearer(t, http.MethodGet, device+"/commands", token, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"state":"applied"`)
}
