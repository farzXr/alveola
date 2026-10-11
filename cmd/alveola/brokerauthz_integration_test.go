//go:build integration

package main

import (
	"context"
	"net"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// deviceClient подключает устройство к слушателю устройств брокера с
// токеном alveola device token и возвращает публикацию показания,
// отдающую код причины PUBACK (0 — принято, 0x87 — отклонено
// авторизацией брокера).
func deviceClient(t *testing.T, deviceID, password string) func(body string) byte {
	t.Helper()
	broker := testkit.EMQX(t)
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", broker.Addr)
	require.NoError(t, err)
	client := paho.NewClient(paho.ClientConfig{Conn: conn})
	ack, err := client.Connect(t.Context(), &paho.Connect{ClientID: deviceID, CleanStart: true, KeepAlive: 30,
		UsernameFlag: true, Username: deviceID, PasswordFlag: true, Password: []byte(password)})
	require.NoError(t, err)
	require.Equal(t, byte(0), ack.ReasonCode)
	t.Cleanup(func() { assert.NoError(t, client.Disconnect(&paho.Disconnect{})) })
	return func(body string) byte {
		resp, err := client.Publish(t.Context(), &paho.Publish{Topic: "devices/" + deviceID + "/telemetry", QoS: 1,
			Payload: []byte(body)})
		if resp == nil {
			require.NoError(t, err)
		}
		return resp.ReasonCode
	}
}

// R0.6.1, NFR-REL-2: штатное состояние «организация приостановлена»
// отсекается брокером. Брокер спрашивает служебный слушатель собранного
// приложения (POST /broker/authz), приложение отвечает по реестру
// устройств: пока организация принимает показания — публикация принята
// (решение — за файловым ACL), после приостановки — отклонена с 0x87, и
// в очередь неразобранных сообщение не попадает.
func TestServe_BrokerRejectsSuspendedTenantDevice(t *testing.T) {
	a := setEnv(t)
	ctx := context.Background()
	var out strings.Builder
	require.NoError(t, run(ctx, []string{"migrate", "clickhouse", "up"}, &out))
	out.Reset()
	require.NoError(t, run(ctx, []string{"tenant", "create", "--name", "Склад"}, &out))
	tenantID := field(t, out.String(), "tenant_id")
	out.Reset()
	require.NoError(t, run(ctx, []string{"device", "register", "--tenant", tenantID, "--serial", "ALV-HOOK-1"}, &out))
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
	time.Sleep(2 * time.Second)

	// Брокер теста спрашивает hook собранного приложения.
	ops, err := url.Parse("http://" + a.ops)
	require.NoError(t, err)
	testkit.EMQX(t).Authorize(t, httputil.NewSingleHostReverseProxy(ops))

	publish := deviceClient(t, deviceID, password)
	assert.Equal(t, byte(0), publish(`{"co2_ppm":640,"temperature_c":22,"humidity_pct":45}`),
		"организация принимает показания — публикация принята")

	pgConn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, pgConn.Close(context.Background())) }()
	_, err = pgConn.Exec(t.Context(), `UPDATE devices.devices SET tenant_status = 'SUSPENDED_NONPAYMENT' WHERE device_id = $1`,
		deviceID)
	require.NoError(t, err)
	// Статус организации в номер привязки не входит: в кэше разрешения
	// (R0.6.3) прежняя запись живёт до своего срока, 60 с. Тест сбрасывает
	// её, как сбросил бы срок.
	db, err := strconv.Atoi(os.Getenv("ALVEOLA_REDIS__DB"))
	require.NoError(t, err)
	rdb := redis.NewClient(&redis.Options{Addr: os.Getenv("ALVEOLA_REDIS__ADDR"), DB: db})
	defer func() { assert.NoError(t, rdb.Close()) }()
	require.NoError(t, rdb.Del(t.Context(), "ingestion:resolve:"+deviceID).Err())
	assert.Equal(t, byte(0x87), publish(`{"co2_ppm":650,"temperature_c":22,"humidity_pct":45}`),
		"организация приостановлена — публикация отклонена брокером")

	var dead int
	require.NoError(t, pgConn.QueryRow(t.Context(), `
		SELECT count(*) FROM platform.failed_messages WHERE original_key = $1`, []byte(deviceID)).Scan(&dead))
	assert.Zero(t, dead, "штатное состояние — не в очередь неразобранных")
}
