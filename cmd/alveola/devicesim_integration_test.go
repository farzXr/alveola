//go:build integration

package main

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
	"alveola/test/devicesim/sim"
)

// Результат задачи R0.3.10 без железа (с R1.1.4 — по сертификату):
// симулятор устройства получает операционный сертификат первичным
// выпуском по заводскому (точка входа устройств, R1.1.3) и публикует по
// mTLS показания и признак живости (FR-18, FR-18a); показания проходят
// весь путь — строки в ClickHouse, тревога по превышению правила,
// созданного через клиентский API (R0.7.1), и письмо в SMTP-заглушке.
func TestServe_DeviceSimulatorEndToEnd(t *testing.T) {
	a := setEnv(t)
	provisioning := setDeviceEnv(t)
	ctx := context.Background()
	var out strings.Builder
	require.NoError(t, run(ctx, []string{"migrate", "clickhouse", "up"}, &out))
	out.Reset()
	require.NoError(t, run(ctx, []string{"tenant", "create", "--name", "Симулятор"}, &out))
	tenantID := field(t, out.String(), "tenant_id")
	out.Reset()
	require.NoError(t, run(ctx, []string{"device", "register", "--tenant", tenantID, "--serial", "ALV-SIM-1"}, &out))
	deviceID := field(t, out.String(), "device_id")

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
	time.Sleep(2 * time.Second) // подписчик MQTT подключается в фоне
	adminWithCO2Rule(t, a, tenantID, deviceID)

	// Заводской сертификат — заводским центром стенда, как станцией
	// производства; операционный — первичным выпуском (R1.1.3).
	p := testkit.PKI(t)
	factory, err := sim.NewFactoryIdentity(p.FactoryIssuing.Cert, p.FactoryIssuing.Key, uuid.MustParse(deviceID), "ALV-SIM-1")
	require.NoError(t, err)
	op, err := sim.Bootstrap(t.Context(), sim.BootstrapConfig{URL: "https://" + provisioning, ServerName: "localhost",
		Roots: p.ServerPool(), Factory: factory})
	require.NoError(t, err)
	require.Equal(t, deviceID, op.DeviceID.String())

	simCtx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	stats, err := sim.Run(simCtx, sim.Config{
		BrokerURL: testkit.EMQX(t).BrokerURL, DeviceID: op.DeviceID, TLS: op.TLS,
		Interval: 2 * time.Second, HeartbeatInterval: 2 * time.Second,
		Scenario: sim.ScenarioExceed, Count: 3, Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	assert.Equal(t, 3, stats.Telemetry)
	assert.GreaterOrEqual(t, stats.Heartbeats, 1)

	chConn, err := clickhouse.Open(&clickhouse.Options{
		Addr: []string{os.Getenv("ALVEOLA_CH__ADDR")},
		Auth: clickhouse.Auth{Database: os.Getenv("ALVEOLA_CH__DATABASE"),
			Username: os.Getenv("ALVEOLA_CH__USER"), Password: os.Getenv("ALVEOLA_CH__PASSWORD")},
	})
	require.NoError(t, err)
	defer func() { assert.NoError(t, chConn.Close()) }()
	require.Eventually(t, func() bool {
		var n uint64
		return chConn.QueryRow(t.Context(),
			`SELECT count() FROM readings WHERE device_id = toUUID(?) AND co2_ppm > 1000`, deviceID).
			Scan(&n) == nil && n == 3
	}, 20*time.Second, 200*time.Millisecond, "три показания симулятора в ClickHouse")

	msgs := a.mail.WaitFor(t, memberEmail(t, a, tenantID), 1, 20*time.Second)
	assert.Contains(t, msgs[0].Subject, "[Alveola] Предупреждение: CO₂")
}
