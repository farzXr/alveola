//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/pg"
	"alveola/internal/telemetry/ingestion/adapter/brokerauthz"
)

// Результат R2.5.5: монолит с services.devices не держит модулей
// устройств. Служебные подкоманды device выполняет исполняемый файл
// сервиса своим пользователем базы, организацию — у Tenant монолита по
// gRPC; монолит их отклоняет. Событие привязки публикует публикатор
// сервиса, проекцию tenants.device_usage ведёт монолит. Перечень устройств
// клиентского API монолит берёт у сервиса, hook брокера — у сервиса.
// Остановленный сервис — 503 по устройствам при готовом монолите.
func TestServe_DevicesService(t *testing.T) {
	a := setEnv(t)
	devicesBin := buildService(t, "devices")
	brokers, _ := setServiceKafka(t)
	monolithGRPC, devicesGRPC := freeAddr(t), freeAddr(t)
	t.Setenv("ALVEOLA_GRPC__ADDR", monolithGRPC)
	t.Setenv("ALVEOLA_SERVICES__DEVICES", devicesGRPC)

	ctx := context.Background()
	var out strings.Builder
	require.NoError(t, run(ctx, []string{"migrate", "service-access"}, &out))
	assert.Contains(t, out.String(), "devices detached=true")
	t.Cleanup(func() {
		owner, err := pgx.Connect(context.Background(), a.db.OwnerDSN)
		require.NoError(t, err)
		defer func() { assert.NoError(t, owner.Close(context.Background())) }()
		require.NoError(t, pg.ApplyServiceAccess(context.Background(), owner, nil))
	})
	out.Reset()
	require.NoError(t, run(ctx, []string{"tenant", "create", "--name", "Школа"}, &out))
	tenantID := field(t, out.String(), "tenant_id")
	require.ErrorIs(t, run(ctx, []string{"device", "register", "--tenant", tenantID, "--serial", "ALV-SVC-5"}, &out),
		errDevicesCLIRemote, "у монолита прав на схему devices нет")

	env := []string{
		"ALVEOLA_PG__DSN=" + a.db.DevicesDSN,
		"ALVEOLA_GRPC__ADDR=" + devicesGRPC,
		"ALVEOLA_SERVICES__TENANT=" + monolithGRPC,
		"ALVEOLA_CRYPTO__MASTER_KEY=" + os.Getenv("ALVEOLA_CRYPTO__MASTER_KEY"),
		"ALVEOLA_CRYPTO__HMAC_KEY=" + os.Getenv("ALVEOLA_CRYPTO__HMAC_KEY"),
		"ALVEOLA_REDIS__ADDR=" + os.Getenv("ALVEOLA_REDIS__ADDR"),
		"ALVEOLA_REDIS__DB=" + os.Getenv("ALVEOLA_REDIS__DB"),
		"ALVEOLA_BUS__DRIVER=kafka",
		"ALVEOLA_KAFKA__BROKERS=" + brokers,
		"ALVEOLA_KAFKA__CREDENTIALS_DIR=" + os.Getenv("ALVEOLA_KAFKA__CREDENTIALS_DIR"),
		"ALVEOLA_LOG__LEVEL=warn",
		"ALVEOLA_OTEL__SERVICE_NAME=devices",
	}
	devices := &notificationService{bin: devicesBin, grpcAddr: devicesGRPC, opsAddr: freeAddr(t), env: env}
	devices.env = append(devices.env, "ALVEOLA_HTTP__OPS_ADDR="+devices.opsAddr)
	cli := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), devicesBin, args...) // #nosec G204 -- файл собран тестом
		cmd.Env = env
		cmd.Stdin = strings.NewReader(stdin)
		got, err := cmd.CombinedOutput()
		require.NoError(t, err, string(got))
		return string(got)
	}

	done := startRun(t, a)
	t.Cleanup(func() {
		devices.stop(t)
		// Монолит, остановившийся сам, сигнал уже не перехватывает: SIGTERM
		// завершил бы процесс теста без отчёта.
		select {
		case err := <-done:
			require.NoError(t, err, "монолит остановился до конца теста")
		default:
			require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
			require.NoError(t, <-done)
		}
	})
	devices.start(t)

	// Подкоманды сервиса: регистрация (организация — у Tenant монолита) и
	// партия непривязанных устройств.
	deviceID := field(t, cli("", "device", "register", "--tenant", tenantID, "--serial", "ALV-SVC-5"), "device_id")
	codes, err := csv.NewReader(strings.NewReader(cli("serial_number\nALV-SVC-5U\n",
		"device", "import", "--file", "/dev/stdin"))).ReadAll()
	require.NoError(t, err)
	require.Len(t, codes, 2)
	unbound := codes[1][1]

	admin, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	count := func(query string, args ...any) int {
		var n int
		require.NoError(t, admin.QueryRow(t.Context(), query, args...).Scan(&n))
		return n
	}
	require.Eventually(t, func() bool {
		return count(`SELECT count(*) FROM tenants.device_usage WHERE tenant_id = $1 AND device_id = $2 AND bound`,
			tenantID, deviceID) == 1
	}, 30*time.Second, 200*time.Millisecond, "проекция устройств по device.binding.changed")
	assert.Positive(t, count(`SELECT count(*) FROM devices.outbox WHERE tenant_id = $1 AND published_at IS NOT NULL`, tenantID),
		"событие привязки опубликовано публикатором сервиса")

	// Перечень устройств клиентского API — у сервиса.
	user := uuid.New()
	insertMember(t, a, tenantID, user, user.String()+"@example.test", "ADMIN")
	token := a.idp.Token(t, user, uuid.MustParse(tenantID))
	list := "http://" + a.public + "/api/v1/organizations/" + tenantID + "/devices"
	code, _, body := apiCall(t, http.MethodGet, list, token, "", "")
	require.Equal(t, http.StatusOK, code, body)
	assert.Contains(t, body, deviceID)

	// Hook брокера — служебный слушатель сервиса: непривязанному
	// устройству публикация запрещена.
	hook := func(addr, id string) (int, string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+brokerauthz.Path,
			bytes.NewBufferString(`{"clientid":"`+id+`","username":"`+id+`","topic":"devices/`+id+`/telemetry","action":"publish"}`))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(b)
	}
	code, body = hook(devices.opsAddr, unbound)
	require.Equal(t, http.StatusOK, code, body)
	assert.Contains(t, body, `"result":"deny"`)
	code, _ = hook(a.ops, unbound)
	assert.NotEqual(t, http.StatusOK, code, "у монолита hook брокера нет")

	// Сервис остановлен: устройства — 503, монолит готов.
	devices.stop(t)
	code, _, body = apiCall(t, http.MethodGet, list, token, "", "")
	require.Equal(t, http.StatusServiceUnavailable, code, body)
	code, err = get(t.Context(), "http://"+a.ops+"/readyz")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code, "готовность монолита не зависит от сервиса")
}
