//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	notificationgrpc "alveola/internal/notification/adapter/grpcclient"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/config"
	tenantgrpc "alveola/internal/tenant/adapter/grpcclient"
	tenantport "alveola/internal/tenant/port"
)

// notificationService — процесс cmd/notification (R2.5.1): настоящий
// исполняемый файл, а не сборка в процессе теста: проверяется, что сервису
// хватает своего пользователя базы и своего окружения.
type notificationService struct {
	bin, grpcAddr, opsAddr string
	env                    []string
	cmd                    *exec.Cmd
	exited                 chan error
}

func buildNotification(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "notification")
	out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "alveola/cmd/notification").CombinedOutput() // #nosec G204 -- путь из t.TempDir
	require.NoError(t, err, string(out))
	return bin
}

func (s *notificationService) start(t *testing.T) {
	t.Helper()
	// Контекст теста отменяется раньше очистки, а остановку ведёт stop.
	s.cmd = exec.CommandContext(context.Background(), s.bin) // #nosec G204 -- файл собран тестом
	s.cmd.Env = s.env
	log, err := os.Create(filepath.Join(t.TempDir(), "notification.log"))
	require.NoError(t, err)
	s.cmd.Stdout, s.cmd.Stderr = log, log
	require.NoError(t, s.cmd.Start())
	s.exited = make(chan error, 1)
	go func() { s.exited <- s.cmd.Wait() }()
	require.Eventually(t, func() bool {
		code, err := get(t.Context(), "http://"+s.opsAddr+"/readyz")
		return err == nil && code == http.StatusOK
	}, 15*time.Second, 50*time.Millisecond, "сервис не стал готовым")
}

// stop — остановка по SIGTERM, как в кластере: процесс завершается сам и с
// кодом 0.
func (s *notificationService) stop(t *testing.T) {
	t.Helper()
	if s.cmd == nil {
		return
	}
	require.NoError(t, s.cmd.Process.Signal(syscall.SIGTERM))
	select {
	case err := <-s.exited:
		assert.NoError(t, err, "код выхода сервиса")
	case <-time.After(30 * time.Second):
		assert.NoError(t, s.cmd.Process.Kill())
		t.Error("сервис не остановился по SIGTERM")
	}
	s.cmd = nil
}

// Результат R2.5.1: монолит с services.notifications обслуживает операции
// Notifications вызовами сервиса; сервис работает своим пользователем
// базы, а участников читает у Tenant по gRPC обратно в монолит. Ответы REST
// те же, что у модуля в процессе: тот же перечень каналов и те же коды
// ошибок (TestServe_US611_ContactChannels, TestServe_FR30_* — без сервиса).
func TestServe_NotificationsService(t *testing.T) {
	a := setEnv(t)
	bin := buildNotification(t)
	monolithGRPC, serviceGRPC := freeAddr(t), freeAddr(t)
	t.Setenv("ALVEOLA_GRPC__ADDR", monolithGRPC)
	t.Setenv("ALVEOLA_SERVICES__NOTIFICATIONS", serviceGRPC)

	svc := &notificationService{bin: bin, grpcAddr: serviceGRPC, opsAddr: freeAddr(t), env: []string{
		"ALVEOLA_PG__DSN=" + a.db.NotificationsDSN,
		"ALVEOLA_CRYPTO__MASTER_KEY=" + os.Getenv("ALVEOLA_CRYPTO__MASTER_KEY"),
		"ALVEOLA_CRYPTO__HMAC_KEY=" + os.Getenv("ALVEOLA_CRYPTO__HMAC_KEY"),
		"ALVEOLA_REDIS__ADDR=" + os.Getenv("ALVEOLA_REDIS__ADDR"),
		"ALVEOLA_REDIS__DB=" + os.Getenv("ALVEOLA_REDIS__DB"),
		"ALVEOLA_GRPC__ADDR=" + serviceGRPC,
		"ALVEOLA_SERVICES__TENANT=" + monolithGRPC,
		"ALVEOLA_LOG__LEVEL=warn",
		"ALVEOLA_OTEL__SERVICE_NAME=notification",
	}}
	svc.env = append(svc.env, "ALVEOLA_HTTP__OPS_ADDR="+svc.opsAddr)

	done := startRun(t, a)
	t.Cleanup(func() {
		svc.stop(t)
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		require.NoError(t, <-done)
	})
	svc.start(t)

	base := "http://" + a.public
	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	org := base + "/api/v1/organizations/" + orgID
	channels := org + "/notifications/channels"
	email := owner.String() + "@example.test"

	// Перечень каналов: первый вызов заводит канал учётной записи — сервис
	// узнаёт адрес участника у Tenant, вызовом обратно в монолит.
	var (
		status int
		body   string
	)
	require.Eventually(t, func() bool {
		status, _, body = apiCall(t, http.MethodGet, channels, token, "", "")
		return status == http.StatusOK
	}, 15*time.Second, 200*time.Millisecond, body)
	var list struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Items, 1, body)
	assert.Equal(t, "email", list.Items[0]["channel"])
	assert.Equal(t, email[:1]+"***@example.test", list.Items[0]["maskedAddress"])
	id, _ := list.Items[0]["id"].(string) //nolint:errcheck // пустой идентификатор уронит проверку ниже

	// Ошибки порта через сеть — те же ответы: 422 с detail и 409.
	status, _, body = apiCall(t, http.MethodPost, channels, token,
		`{"channel":"push","pushProvider":"webpush","address":"{\"endpoint\":\"https://fcm.googleapis.com/fcm/send/x\"}"}`, "")
	require.Equal(t, http.StatusUnprocessableEntity, status, body)
	assert.Contains(t, problemBody(t, body)["detail"], "пока недоступен")
	status, _, body = apiCall(t, http.MethodDelete, channels+"/"+id, token, "", "")
	require.Equal(t, http.StatusConflict, status, body)

	// Предпочтения: запись, версия, конфликт версий.
	prefs := org + "/notifications/preferences"
	status, h, body := apiCall(t, http.MethodGet, prefs, token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	etag := h.Get("ETag")
	require.NotEmpty(t, etag)
	night := `{"channels":["email"],"doNotDisturb":{"from":"22:00","to":"07:00","timezone":"Europe/Moscow"},"criticalChannelDuringDnd":"email"}`
	status, _, body = apiCall(t, http.MethodPut, prefs, token, night, etag)
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, night, body)
	status, _, body = apiCall(t, http.MethodPut, prefs, token, night, etag)
	require.Equal(t, http.StatusPreconditionFailed, status, body)

	// Журнал доставки.
	status, _, body = apiCall(t, http.MethodGet, org+"/notifications/log", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, `{"items":[]}`, body, "пустой журнал — пустой перечень, а не null")

	// Контракт Tenant монолита: сторона, которую видит только сервис.
	tenantID := uuid.MustParse(orgID)
	cfg := config.GRPC{ShutdownTimeout: time.Second, CallTimeout: 5 * time.Second}
	tenants, closeTenants, err := tenantgrpc.Dial(monolithGRPC, cfg)
	require.NoError(t, err)
	t.Cleanup(closeTenants)
	members, err := tenants.ListMembers(t.Context(), tenantport.ListMembersRequest{TenantID: tenantID})
	require.NoError(t, err)
	require.Len(t, members.Members, 1)
	assert.Equal(t, owner, members.Members[0].UserID)
	assert.Equal(t, email, members.Members[0].Email)
	info, err := tenants.GetTenant(t.Context(), tenantport.GetTenantRequest{TenantID: tenantID})
	require.NoError(t, err)
	assert.Equal(t, tenantID, info.Tenant.TenantID)

	// Удаление данных организации — своей служебной ролью сервиса.
	client, closeClient, err := notificationgrpc.Dial(serviceGRPC, cfg)
	require.NoError(t, err)
	t.Cleanup(closeClient)
	purged, err := client.PurgeTenantData(t.Context(), notificationport.PurgeTenantDataRequest{TenantID: tenantID, DataRequestID: uuid.New()})
	require.NoError(t, err)
	assert.Equal(t, int64(1), purged.DeletedChannels)
	admin, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	var left int
	require.NoError(t, admin.QueryRow(t.Context(),
		`SELECT count(*) FROM notifications.contact_channels WHERE tenant_id = $1`, tenantID).Scan(&left))
	assert.Zero(t, left)

	// Сервис остановлен: его операции — 503, а монолит здоров и готов:
	// отказ сервиса не становится отказом всей платформы.
	svc.stop(t)
	status, _, body = apiCall(t, http.MethodGet, org+"/notifications/log", token, "", "")
	require.Equal(t, http.StatusServiceUnavailable, status, body)
	code, err := get(t.Context(), "http://"+a.ops+"/readyz")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code, "готовность монолита не зависит от сервиса")
	status, _, body = apiCall(t, http.MethodGet, org+"/members", token, "", "")
	require.Equal(t, http.StatusOK, status, fmt.Sprintf("остальной API работает: %s", body))

	// Сервис вернулся — вызовы снова проходят: соединение восстанавливается
	// без перезапуска монолита.
	svc.start(t)
	require.Eventually(t, func() bool {
		status, _, body = apiCall(t, http.MethodGet, org+"/notifications/log", token, "", "")
		return status == http.StatusOK
	}, 15*time.Second, 200*time.Millisecond, body)

}
