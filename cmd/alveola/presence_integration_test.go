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
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
	"alveola/test/devicesim/sim"
)

// US-310, FR-16 сквозь процесс serve: привязанное устройство (служебная
// регистрация R0.3.2) с интервалом показаний 300 с шлёт признак живости
// симулятором (R0.3.10) — Device Runtime узнаёт об устройстве по событию
// привязки, переводит его в ONLINE и публикует device.status.changed
// (ONLINE, RECONNECT) в runtime.outbox; состояние видно в
// GET …/devices/{id}/status и …/devices/status. Обнаружение потери связи
// за ≤ 90 с проверяют поддельными часами тесты модуля
// (internal/device/runtime/app/liveness): ждать полторы минуты здесь
// незачем.
func TestServe_US310_DeviceStatusOnline(t *testing.T) {
	a, base := startApp(t)
	orgID, token := createOrgWithToken(t, a, base, uuid.New())
	devices := base + "/api/v1/organizations/" + orgID + "/devices"
	status, body := bearer(t, http.MethodGet, devices, token, "")
	require.Equal(t, http.StatusOK, status, body)

	ctx := context.Background()
	var out strings.Builder
	require.NoError(t, run(ctx, []string{"device", "register", "--tenant", orgID, "--serial", "US310-1"}, &out))
	deviceID := field(t, out.String(), "device_id")
	status, body = bearer(t, http.MethodGet, devices+"/"+deviceID+"/status", token, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"status":"unknown"`, "до первого признака — «нет сведений», не offline")

	out.Reset()
	require.NoError(t, run(ctx, []string{"device", "token", "--id", deviceID}, &out))
	creds, err := sim.ParseTokenOutput(strings.NewReader(out.String()))
	require.NoError(t, err)
	simCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_, _ = sim.Run(simCtx, sim.Config{ //nolint:errcheck // симулятор останавливается отменой
			BrokerURL: testkit.EMQX(t).BrokerURL, DeviceID: creds.DeviceID, Token: creds.Token,
			Interval: 300 * time.Second, HeartbeatInterval: 2 * time.Second, Logger: slog.New(slog.DiscardHandler),
		})
	}()

	var st map[string]any
	require.Eventually(t, func() bool {
		status, body := bearer(t, http.MethodGet, devices+"/"+deviceID+"/status", token, "")
		return status == http.StatusOK && json.Unmarshal([]byte(body), &st) == nil && st["status"] == "online"
	}, 30*time.Second, 500*time.Millisecond, "устройство в сети по признаку живости")
	assert.Equal(t, "reconnect", st["reason"])
	assert.NotEmpty(t, st["lastSeenAt"])

	status, body = bearer(t, http.MethodGet, devices+"/status?deviceIds="+deviceID, token, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"status":"online"`)

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	var payload []byte
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT payload FROM runtime.outbox WHERE payload->>'device_id' = $1`, deviceID).Scan(&payload))
	var ev map[string]any
	require.NoError(t, json.Unmarshal(payload, &ev))
	assert.Equal(t, "ONLINE", ev["status"])
	assert.Equal(t, orgID, ev["tenant_id"])
}
