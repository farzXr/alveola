//go:build integration

package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// Сквозной путь R0.3.1–R0.3.8 в собранном приложении (InitializeApp):
// организация и устройство — служебными подкомандами, токен — alveola
// device token, показание — публикацией устройства в брокер. Результаты:
// строка в ClickHouse (R0.3.4); правило устройства, заведённое по
// событию привязки, и тревога с событием AlertTriggered по показанию выше
// порога (R0.3.5); письмо о тревоге в SMTP-заглушке и запись журнала
// доставки (R0.3.6); текущее показание через клиентский API с токеном
// (R0.3.7) — с категорией индекса, признаком устаревания, числом
// открытых тревог и состоянием подключения (R0.6.7); наблюдение
// сквозной задержки «приём → тревога» на /metrics служебного слушателя
// (R0.3.8).
func TestServe_TelemetryToClickHouseAndAlert(t *testing.T) {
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
	defer func() { assert.NoError(t, client.Disconnect(&paho.Disconnect{})) }()
	publish := func(body string) {
		resp, err := client.Publish(t.Context(), &paho.Publish{Topic: "devices/" + deviceID + "/telemetry", QoS: 1,
			Payload: []byte(body)})
		require.NoError(t, err)
		require.Equal(t, byte(0), resp.ReasonCode, "подписчик приложения получил публикацию")
	}
	publish(`{"co2_ppm":900,"temperature_c":22,"humidity_pct":50}`)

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
	// шиной процесса serve (публикатор devices.outbox зарегистрирован), и
	// Monitoring & Rules завёл устройству жёстко заданное правило.
	pgConn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, pgConn.Close(context.Background())) }()
	count := func(query string) int {
		var n int
		require.NoError(t, pgConn.QueryRow(t.Context(), query, deviceID).Scan(&n))
		return n
	}
	require.Eventually(t, func() bool {
		return count(`SELECT count(*) FROM rules.rules WHERE device_id = $1 AND metric = 'CO2_PPM' AND value = 1000`) == 1
	}, 10*time.Second, 200*time.Millisecond, "правило устройства заведено по событию привязки")
	assert.Zero(t, count(`SELECT count(*) FROM rules.alerts WHERE device_id = $1`), "900 ppm — ниже порога")

	publish(`{"co2_ppm":1200,"temperature_c":22,"humidity_pct":50}`)
	require.Eventually(t, func() bool {
		return count(`SELECT count(*) FROM rules.alerts WHERE device_id = $1 AND state = 'FIRING'`) == 1
	}, 15*time.Second, 200*time.Millisecond, "тревога по показанию выше порога")
	require.Eventually(t, func() bool {
		return count(`
			SELECT count(*) FROM rules.outbox o JOIN rules.alerts a ON o.relation_key = a.alert_id::text
			WHERE a.device_id = $1 AND o.event_type = 'alveola.alert.v1.AlertTriggered'
			  AND o.published_at IS NOT NULL`) == 1
	}, 10*time.Second, 200*time.Millisecond, "AlertTriggered опубликован в alerts.events")

	// Сквозная гистограмма NFR-PERF-1 (R0.3.8): одно наблюдение — одна
	// тревога; метрика отдаётся Prometheus на служебном слушателе.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+a.ops+"/metrics", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	metrics, err := io.ReadAll(resp.Body)
	require.NoError(t, resp.Body.Close())
	require.NoError(t, err)
	assert.Contains(t, string(metrics), "# TYPE alveola_pipeline_alert_latency_seconds histogram")
	assert.Regexp(t, `(?m)^alveola_pipeline_alert_latency_seconds_count\{[^}]*\} 1$`, string(metrics))
	assert.Regexp(t, `(?m)^alveola_pipeline_alert_latency_seconds_bucket\{[^}]*le="5"[^}]*\} 1$`, string(metrics),
		"тревога зафиксирована быстрее 5 с")

	msgs := a.mail.WaitFor(t, a.recipient, 1, 20*time.Second)
	assert.Equal(t, "[Alveola] Предупреждение: CO₂ 1200 ppm — порог 1000 ppm", msgs[0].Subject)
	text, err := a.mail.Text(t.Context(), msgs[0].ID)
	require.NoError(t, err)
	assert.Contains(t, text, "Устройство:   "+deviceID)
	require.Eventually(t, func() bool {
		return count(`
			SELECT count(*) FROM notifications.notification_deliveries d JOIN rules.alerts a USING (alert_id)
			WHERE a.device_id = $1 AND d.status = 'SENT' AND d.channel = 'EMAIL'`) == 1
	}, 10*time.Second, 200*time.Millisecond, "запись журнала доставки SENT")

	// Текущие показания через клиентский API: последнее — 1200 ppm.
	// Токен — пользователя этой организации; чужая организация — 404.
	// Право organization.view проверяется по роли участника (R0.4.3):
	// пользователь токена — участник организации (служебное создание
	// организации владельца не заводит, поэтому строка — прямой записью).
	user := uuid.New()
	_, err = pgConn.Exec(t.Context(), `
		INSERT INTO tenants.users (user_id, tenant_id, idp_subject_id, email, org_role, status)
		VALUES ($1, $2, $3, 'viewer@example.test', 'VIEWER', 'ACTIVE')`, user, tenantID, user.String())
	require.NoError(t, err)
	token := a.idp.Token(t, user, uuid.MustParse(tenantID))
	latest := func(org string) (int, string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
			"http://"+a.public+"/api/v1/organizations/"+org+"/telemetry/latest", nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(body)
	}
	require.Eventually(t, func() bool {
		status, body := latest(tenantID)
		return status == http.StatusOK && strings.Contains(body, `"co2Ppm":1200`)
	}, 10*time.Second, 200*time.Millisecond, "последнее показание через GET /telemetry/latest")
	status, body := latest(tenantID)
	assert.Contains(t, body, `"deviceId":"`+deviceID+`"`)
	assert.Equal(t, http.StatusOK, status)
	// US-905 (R0.6.7): категория индекса, признак устаревания, число
	// открытых тревог (тревога по 1200 ppm открыта) и состояние
	// подключения (признаков живости тест не шлёт — unknown).
	assert.Contains(t, body, `"aqiCategory":"unhealthyForSensitive"`)
	assert.Contains(t, body, `"stale":false`)
	assert.Contains(t, body, `"activeAlertCount":1`)
	assert.Contains(t, body, `"connectivity":{"deviceId":"`+deviceID+`","reason":"unknown","status":"unknown"}`)
	status, _ = latest(uuid.NewString())
	assert.Equal(t, http.StatusNotFound, status, "чужая организация")
}
