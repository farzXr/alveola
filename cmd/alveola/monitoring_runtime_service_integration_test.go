//go:build integration

package main

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"alveola/internal/device/runtime/adapter/brokerpresence"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

// Результат R2.5.4: монолит с services.monitoring и services.device_runtime
// не держит ни правил, ни циклов Device Runtime. Правило, созданное через
// клиентский API, сохраняет сервис Monitoring & Rules (свой пользователь
// базы), его событие rules.changed ведёт проекцию tenants.rule_usage в
// монолите; показание выше порога даёт тревогу в сервисе и письмо из
// монолита. Вебхук присутствия брокера принимает служебный слушатель
// сервиса Device Runtime, состояние устройства клиентский API берёт у
// сервиса. Остановленный Monitoring & Rules — 503 по правилам при готовом
// монолите.
func TestServe_MonitoringRuntimeServices(t *testing.T) {
	a := setEnv(t)
	monitoringBin, runtimeBin := buildService(t, "monitoring"), buildService(t, "device-runtime")
	brokers, _ := setServiceKafka(t)
	monolithGRPC, monitoringGRPC, runtimeGRPC := freeAddr(t), freeAddr(t), freeAddr(t)
	t.Setenv("ALVEOLA_GRPC__ADDR", monolithGRPC)
	t.Setenv("ALVEOLA_SERVICES__MONITORING", monitoringGRPC)
	t.Setenv("ALVEOLA_SERVICES__DEVICE_RUNTIME", runtimeGRPC)

	ctx := context.Background()
	var out strings.Builder
	require.NoError(t, run(ctx, []string{"migrate", "service-access"}, &out))
	assert.Contains(t, out.String(), "rules detached=true runtime detached=true")
	t.Cleanup(func() {
		owner, err := pgx.Connect(context.Background(), a.db.OwnerDSN)
		require.NoError(t, err)
		defer func() { assert.NoError(t, owner.Close(context.Background())) }()
		require.NoError(t, pg.ApplyServiceAccess(context.Background(), owner, nil))
	})
	out.Reset()
	require.NoError(t, run(ctx, []string{"migrate", "clickhouse", "up"}, &out))
	out.Reset()
	require.NoError(t, run(ctx, []string{"tenant", "create", "--name", "Школа"}, &out))
	tenantID := field(t, out.String(), "tenant_id")
	out.Reset()
	require.NoError(t, run(ctx, []string{"device", "register", "--tenant", tenantID, "--serial", "ALV-SVC-4"}, &out))
	deviceID := field(t, out.String(), "device_id")

	common := []string{
		"ALVEOLA_CRYPTO__MASTER_KEY=" + os.Getenv("ALVEOLA_CRYPTO__MASTER_KEY"),
		"ALVEOLA_SERVICES__DEVICES=" + monolithGRPC,
		"ALVEOLA_BUS__DRIVER=kafka",
		"ALVEOLA_KAFKA__BROKERS=" + brokers,
		"ALVEOLA_KAFKA__CREDENTIALS_DIR=" + os.Getenv("ALVEOLA_KAFKA__CREDENTIALS_DIR"),
		"ALVEOLA_LOG__LEVEL=warn",
	}
	monitoring := &notificationService{bin: monitoringBin, grpcAddr: monitoringGRPC, opsAddr: freeAddr(t), env: append([]string{
		"ALVEOLA_PG__DSN=" + a.db.MonitoringDSN,
		"ALVEOLA_GRPC__ADDR=" + monitoringGRPC,
		"ALVEOLA_SERVICES__TENANT=" + monolithGRPC,
		"ALVEOLA_OTEL__SERVICE_NAME=monitoring",
	}, common...)}
	monitoring.env = append(monitoring.env, "ALVEOLA_HTTP__OPS_ADDR="+monitoring.opsAddr)
	runtime := &notificationService{bin: runtimeBin, grpcAddr: runtimeGRPC, opsAddr: freeAddr(t), env: append([]string{
		"ALVEOLA_PG__DSN=" + a.db.RuntimeDSN,
		"ALVEOLA_GRPC__ADDR=" + runtimeGRPC,
		"ALVEOLA_REDIS__ADDR=" + os.Getenv("ALVEOLA_REDIS__ADDR"),
		"ALVEOLA_REDIS__DB=" + os.Getenv("ALVEOLA_REDIS__DB"),
		"ALVEOLA_MQTT__BROKER_URL=" + os.Getenv("ALVEOLA_MQTT__BROKER_URL"),
		"ALVEOLA_MQTT__USERNAME=" + os.Getenv("ALVEOLA_MQTT__USERNAME"),
		"ALVEOLA_MQTT__PASSWORD=" + os.Getenv("ALVEOLA_MQTT__PASSWORD"),
		"ALVEOLA_MQTT__CLIENT_ID=device-runtime-" + uuid.NewString(),
		"ALVEOLA_OTEL__SERVICE_NAME=device-runtime",
	}, common...)}
	runtime.env = append(runtime.env, "ALVEOLA_HTTP__OPS_ADDR="+runtime.opsAddr)

	done := startRun(t, a)
	t.Cleanup(func() {
		monitoring.stop(t)
		runtime.stop(t)
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		require.NoError(t, <-done)
	})
	monitoring.start(t)
	runtime.start(t)

	admin, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	count := func(query string, args ...any) int {
		var n int
		require.NoError(t, admin.QueryRow(t.Context(), query, args...).Scan(&n))
		return n
	}

	// Правило — в сервисе; проекция Tenant — по rules.changed.
	token := adminWithCO2Rule(t, a, tenantID, deviceID)
	assert.Equal(t, 1, count(`SELECT count(*) FROM rules.rules WHERE tenant_id = $1`, tenantID))
	require.Eventually(t, func() bool {
		return count(`SELECT count(*) FROM tenants.rule_usage WHERE tenant_id = $1 AND device_id = $2 AND NOT deleted`,
			tenantID, deviceID) == 1
	}, 30*time.Second, 200*time.Millisecond, "проекция правил по rules.changed")

	// Показание (мост → приём монолита → telemetry.validated) → правило
	// сервиса → тревога → письмо монолита.
	bridge, err := kgo.NewClient(kgo.SeedBrokers(testkit.Kafka(t).Brokers...))
	require.NoError(t, err)
	t.Cleanup(bridge.Close)
	require.NoError(t, bridge.ProduceSync(t.Context(), &kgo.Record{Topic: "telemetry.raw.v1",
		Key:   []byte("devices/" + deviceID + "/telemetry"),
		Value: []byte(`{"co2_ppm":1200,"temperature_c":22,"humidity_pct":50}`)}).FirstErr())
	msgs := a.mail.WaitFor(t, memberEmail(t, a, tenantID), 1, 60*time.Second)
	assert.Equal(t, "[Alveola] Предупреждение: CO₂ 1200 ppm — порог 1000 ppm", msgs[0].Subject)
	assert.Positive(t, count(`
		SELECT count(*) FROM platform.bus_deliveries WHERE consumer = 'monitoring.readings' AND status = 'PROCESSED'`))
	assert.Positive(t, count(`SELECT count(*) FROM rules.outbox WHERE tenant_id = $1 AND published_at IS NOT NULL`, tenantID),
		"события правила и тревоги опубликованы публикатором сервиса")

	// Вебхук присутствия — служебный слушатель сервиса Device Runtime;
	// состояние — через клиентский API монолита. Устройство сервис узнаёт по
	// событию привязки, до него вебхук подключение пропускает.
	status := "http://" + a.public + "/api/v1/organizations/" + tenantID + "/devices/" + deviceID + "/status"
	require.Eventually(t, func() bool {
		body := `{"event":"client.connected","clientid":"` + deviceID + `","timestamp":` +
			strconv.FormatInt(time.Now().UnixMilli(), 10) + `,"node":"emqx@test"}`
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
			"http://"+runtime.opsAddr+brokerpresence.Path, bytes.NewBufferString(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		code, _, got := apiCall(t, http.MethodGet, status, token, "", "")
		return code == http.StatusOK && strings.Contains(got, `"status":"online"`)
	}, 30*time.Second, 300*time.Millisecond, "подключение — в сети по вебхуку сервиса")
	require.Eventually(t, func() bool {
		return count(`SELECT count(*) FROM runtime.outbox WHERE tenant_id = $1 AND published_at IS NOT NULL`, tenantID) > 0
	}, 30*time.Second, 200*time.Millisecond, "device.status.changed опубликовано публикатором сервиса")
	code, err := get(t.Context(), "http://"+a.ops+brokerpresence.Path)
	require.NoError(t, err)
	assert.NotEqual(t, http.StatusOK, code, "у монолита вебхука присутствия нет")

	// Monitoring & Rules остановлен: правила — 503, монолит готов.
	monitoring.stop(t)
	rules := "http://" + a.public + "/api/v1/organizations/" + tenantID + "/rules"
	code, _, body := apiCall(t, http.MethodGet, rules, token, "", "")
	require.Equal(t, http.StatusServiceUnavailable, code, body)
	code, err = get(t.Context(), "http://"+a.ops+"/readyz")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code, "готовность монолита не зависит от сервиса")
}
