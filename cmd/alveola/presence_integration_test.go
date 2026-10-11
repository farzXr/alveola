//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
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

	simCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_, _ = sim.Run(simCtx, sim.Config{ //nolint:errcheck // симулятор останавливается отменой
			BrokerURL: testkit.EMQX(t).BrokerURL, DeviceID: uuid.MustParse(deviceID), TLS: testkit.EMQX(t).DeviceTLS(t, deviceID),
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

// R1.2.5, FR-23 сквозь EMQX и serve: правило device_presence брокера
// вызывает вебхук присутствия служебного слушателя. Подключение
// привязанного устройства — ONLINE без единого признака живости;
// вытеснение брокером (kicked, как и обрыв по keepalive_timeout)
// состояния не меняет; DISCONNECT с закрытием соединения сразу за ним
// (так закрывает ESP-MQTT прошивки перед перезагрузкой в новый образ,
// брокер называет это ssl_closed) — OFFLINE с причиной cleanDisconnect и
// без тревоги. Клиент — MQTT 3.1.1, как ESP-MQTT по умолчанию. Переход в
// notReturnedAfterMaintenance через 10 минут и тревогу по нему проверяют
// поддельными часами тесты модулей (internal/device/runtime/app/liveness,
// internal/monitoring/adapter/bus).
func TestServe_R125_CleanDisconnect(t *testing.T) {
	broker := testkit.EMQX(t)
	a, base := startApp(t)
	ops, err := url.Parse("http://" + a.ops)
	require.NoError(t, err)
	broker.Presence(t, httputil.NewSingleHostReverseProxy(ops))
	orgID, token := createOrgWithToken(t, a, base, uuid.New())
	devices := base + "/api/v1/organizations/" + orgID + "/devices"
	status, body := bearer(t, http.MethodGet, devices, token, "")
	require.Equal(t, http.StatusOK, status, body)
	var out strings.Builder
	require.NoError(t, run(context.Background(), []string{"device", "register", "--tenant", orgID, "--serial", "R125-" + uuid.NewString()[:6]}, &out))
	deviceID := field(t, out.String(), "device_id")
	state := func() map[string]any {
		status, body := bearer(t, http.MethodGet, devices+"/"+deviceID+"/status", token, "")
		require.Equal(t, http.StatusOK, status, body)
		var st map[string]any
		require.NoError(t, json.Unmarshal([]byte(body), &st))
		return st
	}
	connect := func() net.Conn {
		conn := broker.DialDevice(t, deviceID)
		connectMQTT311(t, conn, deviceID)
		return conn
	}

	// Устройство Device Runtime узнаёт по событию привязки: подключение до
	// него вебхук пропускает — тогда подключение повторяется.
	var conn net.Conn
	require.Eventually(t, func() bool {
		if conn != nil {
			_ = conn.Close() //nolint:errcheck // повтор попытки
		}
		conn = connect()
		for range 10 {
			if state()["status"] == "online" {
				return true
			}
			time.Sleep(200 * time.Millisecond)
		}
		return false
	}, 30*time.Second, 100*time.Millisecond, "подключение — в сети без признака живости")

	req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, broker.DashboardURL+"/api/v5/clients/"+deviceID, nil)
	require.NoError(t, err)
	req.SetBasicAuth(broker.APIKey, broker.APISecret)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	_ = conn.Close() //nolint:errcheck // соединение уже закрыто брокером
	time.Sleep(2 * time.Second)
	assert.Equal(t, "online", state()["status"], "вытеснение брокером состояния не меняет — решает порог признака живости")

	conn = connect()
	_, err = conn.Write([]byte{0xE0, 0x00}) // DISCONNECT: тип 14, без тела
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	var st map[string]any
	require.Eventually(t, func() bool { st = state(); return st["status"] == "offline" },
		15*time.Second, 300*time.Millisecond, "штатное отключение — offline сразу, без порога")
	assert.Equal(t, "cleanDisconnect", st["reason"])

	status, body = bearer(t, http.MethodGet, base+"/api/v1/organizations/"+orgID+"/alerts?deviceId="+deviceID, token, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, `{"items":[]}`, body, "штатное отключение тревоги не порождает")
}

// connectMQTT311 — CONNECT MQTT 3.1.1 (чистая сессия, keepalive 30 с) с
// идентификатором клиента — UUID в текстовом виде (36 байт) и ожидание
// CONNACK с кодом 0.
func connectMQTT311(t *testing.T, conn net.Conn, clientID string) {
	t.Helper()
	const idLen = 36
	require.Len(t, clientID, idLen)
	body := append([]byte{0, 4, 'M', 'Q', 'T', 'T', 4, 0x02, 0, 30, 0, idLen}, clientID...)
	_, err := conn.Write(append([]byte{0x10, 12 + idLen}, body...))
	require.NoError(t, err)
	ack := make([]byte, 4)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))
	_, err = io.ReadFull(conn, ack)
	require.NoError(t, err)
	require.Equal(t, []byte{0x20, 0x02, 0x00, 0x00}, ack, "CONNACK: соединение принято")
	require.NoError(t, conn.SetReadDeadline(time.Time{}))
}
