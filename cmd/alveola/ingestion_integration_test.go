//go:build integration

package main

import (
	"context"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/eclipse/paho.golang/paho"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// Сквозной путь R0.3.1–R0.3.4 в собранном приложении (InitializeApp):
// организация и устройство — служебными подкомандами, токен — alveola
// device token, показание — публикацией устройства в брокер; результат —
// строка в ClickHouse (результат задачи R0.3.4).
func TestServe_TelemetryReachesClickHouse(t *testing.T) {
	a := setEnv(t)
	ctx := context.Background()
	var out strings.Builder
	require.NoError(t, run(ctx, []string{"migrate", "clickhouse", "up"}, &out))
	assert.Contains(t, out.String(), "0030401_telemetry_readings.sql")

	out.Reset()
	require.NoError(t, run(ctx, []string{"tenant", "create", "--name", "Школа"}, &out))
	tenantID := field(t, out.String(), "tenant_id")
	out.Reset()
	require.NoError(t, run(ctx, []string{"device", "register", "--tenant", tenantID, "--serial", "ALV-E2E-1"}, &out))
	deviceID := field(t, out.String(), "device_id")
	out.Reset()
	require.NoError(t, run(ctx, []string{"device", "token", "--id", deviceID}, &out))
	password := field(t, out.String(), "password")

	done := startRun(t, a)
	defer func() {
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(20 * time.Second):
			t.Error("приложение не остановилось")
		}
	}()
	// Подписчик MQTT подключается в фоне после старта.
	time.Sleep(2 * time.Second)

	broker := testkit.EMQX(t)
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", broker.Addr)
	require.NoError(t, err)
	client := paho.NewClient(paho.ClientConfig{Conn: conn})
	ack, err := client.Connect(t.Context(), &paho.Connect{ClientID: deviceID, CleanStart: true, KeepAlive: 30,
		UsernameFlag: true, Username: deviceID, PasswordFlag: true, Password: []byte(password)})
	require.NoError(t, err)
	require.Equal(t, byte(0), ack.ReasonCode)
	resp, err := client.Publish(t.Context(), &paho.Publish{Topic: "devices/" + deviceID + "/telemetry", QoS: 1,
		Payload: []byte(`{"co2_ppm":900,"temperature_c":22,"humidity_pct":50}`)})
	require.NoError(t, err)
	require.Equal(t, byte(0), resp.ReasonCode, "подписчик приложения получил публикацию")
	assert.NoError(t, client.Disconnect(&paho.Disconnect{}))

	chConn, err := clickhouse.Open(&clickhouse.Options{
		Addr: []string{os.Getenv("ALVEOLA_CH__ADDR")},
		Auth: clickhouse.Auth{Database: os.Getenv("ALVEOLA_CH__DATABASE"),
			Username: os.Getenv("ALVEOLA_CH__USER"), Password: os.Getenv("ALVEOLA_CH__PASSWORD")},
	})
	require.NoError(t, err)
	defer func() { assert.NoError(t, chConn.Close()) }()
	require.Eventually(t, func() bool {
		var n uint64
		return chConn.QueryRow(t.Context(), `SELECT count() FROM readings WHERE device_id = toUUID(?)`, deviceID).
			Scan(&n) == nil && n == 1
	}, 20*time.Second, 200*time.Millisecond, "показание видно в ClickHouse")
	var aqi uint16
	require.NoError(t, chConn.QueryRow(t.Context(),
		`SELECT aqi FROM readings WHERE device_id = toUUID(?)`, deviceID).Scan(&aqi))
	assert.Equal(t, uint16(75), aqi, "900 ppm — середина [800, 1000) → 75")

	// Событие привязки, записанное подкомандой device register, передано
	// шиной процесса serve (публикатор devices.outbox зарегистрирован).
	pgConn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, pgConn.Close(context.Background())) }()
	require.Eventually(t, func() bool {
		var pending int
		return pgConn.QueryRow(t.Context(),
			`SELECT count(*) FROM devices.outbox WHERE published_at IS NULL`).Scan(&pending) == nil && pending == 0
	}, 10*time.Second, 200*time.Millisecond, "devices.outbox опубликован")
}
