//go:build integration

package main

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

// buildService — исполняемый файл cmd/<name>.
func buildService(t *testing.T, name string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), name)
	out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "alveola/cmd/"+name).CombinedOutput() // #nosec G204 -- имя из теста, путь из t.TempDir
	require.NoError(t, err, string(out))
	return bin
}

// Результат R2.5.3: монолит с services.telemetry_ingestion и
// services.telemetry_aggregation не читает telemetry.raw.v1 и не открывает
// показания сам. Показание из топика моста проходит сервис приёма (свой
// пользователь базы, свой принципал Kafka, Device Identity — gRPC монолита,
// публикация telemetry.validated ролью И-17), дальше — правило и письмо в
// монолите; последние показания клиентский API берёт у сервиса агрегации,
// а тот — устройства и тревоги у монолита. Остановленный приём не
// подменяется монолитом: показание ждёт в топике. Остановленная агрегация —
// 503 по показаниям при готовом монолите.
func TestServe_TelemetryServices(t *testing.T) {
	a := setEnv(t)
	ingestionBin, aggregationBin := buildService(t, "telemetry-ingestion"), buildService(t, "telemetry-aggregation")
	brokers, _ := setServiceKafka(t)
	monolithGRPC, aggregationGRPC := freeAddr(t), freeAddr(t)
	t.Setenv("ALVEOLA_GRPC__ADDR", monolithGRPC)
	t.Setenv("ALVEOLA_SERVICES__TELEMETRY_AGGREGATION", aggregationGRPC)
	t.Setenv("ALVEOLA_SERVICES__TELEMETRY_INGESTION", "true")

	ctx := context.Background()
	var out strings.Builder
	require.NoError(t, run(ctx, []string{"migrate", "service-access"}, &out))
	assert.Contains(t, out.String(), "ingestion detached=true")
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
	require.NoError(t, run(ctx, []string{"device", "register", "--tenant", tenantID, "--serial", "ALV-SVC-1"}, &out))
	deviceID := field(t, out.String(), "device_id")

	common := []string{
		"ALVEOLA_CH__ADDR=" + os.Getenv("ALVEOLA_CH__ADDR"),
		"ALVEOLA_CH__DATABASE=" + os.Getenv("ALVEOLA_CH__DATABASE"),
		"ALVEOLA_CH__USER=" + os.Getenv("ALVEOLA_CH__USER"),
		"ALVEOLA_CH__PASSWORD=" + os.Getenv("ALVEOLA_CH__PASSWORD"),
		"ALVEOLA_LOG__LEVEL=warn",
	}
	ingestion := &notificationService{bin: ingestionBin, opsAddr: freeAddr(t), env: append([]string{
		"ALVEOLA_PG__DSN=" + a.db.IngestionDSN,
		"ALVEOLA_CRYPTO__MASTER_KEY=" + os.Getenv("ALVEOLA_CRYPTO__MASTER_KEY"),
		"ALVEOLA_REDIS__ADDR=" + os.Getenv("ALVEOLA_REDIS__ADDR"),
		"ALVEOLA_REDIS__DB=" + os.Getenv("ALVEOLA_REDIS__DB"),
		"ALVEOLA_SERVICES__DEVICES=" + monolithGRPC,
		"ALVEOLA_BUS__DRIVER=kafka",
		"ALVEOLA_KAFKA__BROKERS=" + brokers,
		"ALVEOLA_KAFKA__CREDENTIALS_DIR=" + os.Getenv("ALVEOLA_KAFKA__CREDENTIALS_DIR"),
		"ALVEOLA_OTEL__SERVICE_NAME=telemetry-ingestion",
	}, common...)}
	ingestion.env = append(ingestion.env, "ALVEOLA_HTTP__OPS_ADDR="+ingestion.opsAddr)
	aggregation := &notificationService{bin: aggregationBin, grpcAddr: aggregationGRPC, opsAddr: freeAddr(t), env: append([]string{
		"ALVEOLA_GRPC__ADDR=" + aggregationGRPC,
		"ALVEOLA_SERVICES__TENANT=" + monolithGRPC,
		"ALVEOLA_SERVICES__DEVICES=" + monolithGRPC,
		"ALVEOLA_SERVICES__MONITORING=" + monolithGRPC,
		"ALVEOLA_OTEL__SERVICE_NAME=telemetry-aggregation",
	}, common...)}
	aggregation.env = append(aggregation.env, "ALVEOLA_HTTP__OPS_ADDR="+aggregation.opsAddr)

	done := startRun(t, a)
	t.Cleanup(func() {
		ingestion.stop(t)
		aggregation.stop(t)
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		require.NoError(t, <-done)
	})
	ingestion.start(t)
	aggregation.start(t)

	token := adminWithCO2Rule(t, a, tenantID, deviceID)
	// Мост MQTT → Kafka — слушатель без SASL брокера пакета.
	bridge, err := kgo.NewClient(kgo.SeedBrokers(testkit.Kafka(t).Brokers...))
	require.NoError(t, err)
	t.Cleanup(bridge.Close)
	produce := func(co2 string) {
		require.NoError(t, bridge.ProduceSync(t.Context(), &kgo.Record{Topic: "telemetry.raw.v1",
			Key:   []byte("devices/" + deviceID + "/telemetry"),
			Value: []byte(`{"co2_ppm":` + co2 + `,"temperature_c":22,"humidity_pct":50}`)}).FirstErr())
	}

	// Показание → сервис приёма → telemetry.validated → правило монолита →
	// письмо.
	produce("1200")
	msgs := a.mail.WaitFor(t, memberEmail(t, a, tenantID), 1, 60*time.Second)
	assert.Equal(t, "[Alveola] Предупреждение: CO₂ 1200 ppm — порог 1000 ppm", msgs[0].Subject)

	// Последние показания — от сервиса агрегации.
	latest := "http://" + a.public + "/api/v1/organizations/" + tenantID + "/telemetry/latest"
	hasLatest := func(co2 string) bool {
		status, _, body := apiCall(t, http.MethodGet, latest, token, "", "")
		return status == http.StatusOK && strings.Contains(body, deviceID) && strings.Contains(body, co2)
	}
	require.Eventually(t, func() bool { return hasLatest("1200") }, 30*time.Second, 200*time.Millisecond)

	// Запись сервиса: его потребители в журнале доставок, событие опубликовано.
	admin, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	var sink, published int
	require.NoError(t, admin.QueryRow(t.Context(), `
		SELECT count(*) FROM platform.bus_deliveries WHERE consumer = 'ingestion.clickhouse-sink' AND status = 'PROCESSED'`).
		Scan(&sink))
	assert.Positive(t, sink)
	require.NoError(t, admin.QueryRow(t.Context(), `
		SELECT count(*) FROM ingestion.outbox WHERE tenant_id = $1 AND published_at IS NOT NULL`, tenantID).Scan(&published))
	assert.Positive(t, published, "telemetry.validated опубликовано публикатором сервиса")

	// Приём остановлен: монолит показание не обрабатывает, оно ждёт в топике.
	ingestion.stop(t)
	produce("850")
	time.Sleep(5 * time.Second)
	assert.False(t, hasLatest("850"), "монолит не читает telemetry.raw.v1")
	ingestion.start(t)
	require.Eventually(t, func() bool { return hasLatest("850") }, 60*time.Second, 500*time.Millisecond,
		"после возврата сервиса показание обработано")

	// Агрегация остановлена: показания — 503, монолит готов.
	aggregation.stop(t)
	status, _, body := apiCall(t, http.MethodGet, latest, token, "", "")
	require.Equal(t, http.StatusServiceUnavailable, status, body)
	code, err := get(t.Context(), "http://"+a.ops+"/readyz")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code, "готовность монолита не зависит от сервиса")
}
