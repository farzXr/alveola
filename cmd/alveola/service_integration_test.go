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
	"strings"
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
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
	tenantgrpc "alveola/internal/tenant/adapter/grpcclient"
	tenantport "alveola/internal/tenant/port"
)

// notificationService — процесс cmd/notification (R2.5.1): настоящий
// исполняемый файл, а не сборка в процессе теста: проверяется, что сервису
// хватает своего пользователя базы и своего окружения.
type notificationService struct {
	bin, grpcAddr, opsAddr string
	// args — подкоманда (публикатор отношений); пусто — serve.
	args   []string
	env    []string
	cmd    *exec.Cmd
	exited chan error
	// logPath — журнал процесса за все запуски (start дописывает в конец).
	logPath string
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
	if s.logPath == "" {
		s.logPath = filepath.Join(t.TempDir(), filepath.Base(s.bin)+".log")
	}
	log, err := os.OpenFile(s.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // #nosec G304 -- путь из t.TempDir
	require.NoError(t, err)
	// Контекст теста отменяется раньше очистки, а остановку ведёт stop.
	s.cmd = exec.CommandContext(context.Background(), s.bin, s.args...) // #nosec G204 -- файл собран тестом
	s.cmd.Env = s.env
	s.cmd.Stdout, s.cmd.Stderr = log, log
	err = s.cmd.Start()
	require.NoError(t, log.Close())
	require.NoError(t, err)
	s.exited = make(chan error, 1)
	go func() { s.exited <- s.cmd.Wait() }()
	// Процесс, вышедший до готовности (например, порт gRPC занят), — сразу
	// ошибка, без ожидания до конца срока.
	died := make(chan error, 1)
	ready := assert.Eventually(t, func() bool {
		select {
		case err := <-s.exited:
			died <- err
			return true
		default:
		}
		code, err := get(t.Context(), "http://"+s.opsAddr+"/readyz")
		return err == nil && code == http.StatusOK
	}, 15*time.Second, 50*time.Millisecond, "сервис не стал готовым")
	select {
	case err := <-died:
		s.cmd = nil
		s.dumpLog(t)
		t.Fatalf("сервис %s завершился до готовности: %v", filepath.Base(s.bin), err)
	default:
	}
	if !ready {
		s.stop(t)
		t.FailNow()
	}
}

// stop — остановка по SIGTERM, как в кластере: процесс завершается сам и с
// кодом 0. Если тест к этому моменту упал, журнал процесса — в t.Log.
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
	if t.Failed() {
		s.dumpLog(t)
	}
}

// dumpLog — журнал процесса в t.Log: по нему видно, почему сервис не
// поднялся или не отвечал.
func (s *notificationService) dumpLog(t *testing.T) {
	t.Helper()
	out, err := os.ReadFile(s.logPath)
	if err != nil {
		t.Logf("журнал %s не прочитан: %v", filepath.Base(s.bin), err)
		return
	}
	t.Logf("журнал %s:\n%s", filepath.Base(s.bin), out)
}

// Шина Kafka с принципалами кластера, как в TestServe_KafkaBusEndToEnd, но
// без реестра схем: Avro проверен там.
func setServiceKafka(t *testing.T) (brokers, creds string) {
	t.Helper()
	broker := testkit.Kafka(t)
	var topics []string
	for _, tp := range testkit.KafkaTopics(t, "deploy/staging/kafka-topics.yaml") {
		topics = append(topics, tp.Name)
	}
	broker.CreateTopics(t, 2, topics...)
	passwords := broker.ApplyUsers(t, testkit.KafkaUsers(t, "deploy/staging/kafka-users.yaml"))
	creds = t.TempDir()
	for user, pass := range passwords {
		require.NoError(t, os.WriteFile(filepath.Join(creds, user), []byte(pass), 0o600))
	}
	brokers = strings.Join(broker.SASLBrokers, ",")
	t.Setenv("ALVEOLA_BUS__DRIVER", "kafka")
	t.Setenv("ALVEOLA_KAFKA__BROKERS", brokers)
	t.Setenv("ALVEOLA_KAFKA__CREDENTIALS_DIR", creds)
	return brokers, creds
}

// Результат R2.5.1 и R2.5.2: монолит с services.notifications обслуживает
// операции Notifications вызовами сервиса; сервис работает своим
// пользователем базы, участников читает у Tenant по gRPC обратно в монолит,
// а события читает из Kafka своим принципалом. Прав на схему notifications
// у монолита нет (migrate service-access): всё, что он ещё делал бы со схемой
// сам, здесь отказало бы. Ответы REST те же, что у модуля в процессе: тот же
// перечень каналов и те же коды ошибок (TestServe_US611_ContactChannels,
// TestServe_FR30_* — без сервиса).
func TestServe_NotificationsService(t *testing.T) {
	a := setEnv(t)
	bin := buildNotification(t)
	brokers, _ := setServiceKafka(t)
	engine := testkit.Permify(t)
	monolithGRPC, serviceGRPC := freeAddr(t), freeAddr(t)
	t.Setenv("ALVEOLA_GRPC__ADDR", monolithGRPC)
	t.Setenv("ALVEOLA_SERVICES__NOTIFICATIONS", serviceGRPC)

	// Членство — общее для кластера контейнера: возвращается для остальных
	// тестов пакета, они идут после этого (setEnv: не параллельны).
	var out strings.Builder
	require.NoError(t, run(t.Context(), []string{"migrate", "service-access"}, &out))
	assert.Contains(t, out.String(), "detached=true")
	t.Cleanup(func() {
		ctx := context.Background()
		owner, err := pgx.Connect(ctx, a.db.OwnerDSN)
		require.NoError(t, err)
		defer func() { assert.NoError(t, owner.Close(ctx)) }()
		require.NoError(t, pg.ApplyServiceAccess(ctx, owner, nil))
	})

	svc := &notificationService{bin: bin, grpcAddr: serviceGRPC, opsAddr: freeAddr(t), env: []string{
		"ALVEOLA_PG__DSN=" + a.db.NotificationsDSN,
		"ALVEOLA_CRYPTO__MASTER_KEY=" + os.Getenv("ALVEOLA_CRYPTO__MASTER_KEY"),
		"ALVEOLA_CRYPTO__HMAC_KEY=" + os.Getenv("ALVEOLA_CRYPTO__HMAC_KEY"),
		"ALVEOLA_REDIS__ADDR=" + os.Getenv("ALVEOLA_REDIS__ADDR"),
		"ALVEOLA_REDIS__DB=" + os.Getenv("ALVEOLA_REDIS__DB"),
		"ALVEOLA_GRPC__ADDR=" + serviceGRPC,
		"ALVEOLA_SERVICES__TENANT=" + monolithGRPC,
		"ALVEOLA_BUS__DRIVER=kafka",
		"ALVEOLA_KAFKA__BROKERS=" + brokers,
		"ALVEOLA_KAFKA__CREDENTIALS_DIR=" + os.Getenv("ALVEOLA_KAFKA__CREDENTIALS_DIR"),
		"ALVEOLA_SMTP__ADDR=" + a.mail.SMTPAddr,
		"ALVEOLA_SMTP__TLS=none",
		"ALVEOLA_AUTHZ__ENGINE=permify",
		"ALVEOLA_PERMIFY__URL=" + engine.URL,
		"ALVEOLA_PERMIFY__TENANT=" + engine.Tenant,
		"ALVEOLA_LOG__LEVEL=warn",
		"ALVEOLA_OTEL__SERVICE_NAME=notification",
	}}
	svc.env = append(svc.env, "ALVEOLA_HTTP__OPS_ADDR="+svc.opsAddr, "ALVEOLA_PERMIFY__TOKEN="+engine.Token)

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

	// Параметры push и текст предупреждения — от модуля, а не из конфигурации
	// и констант Gateway (R2.5.2).
	status, _, body = apiCall(t, http.MethodGet, org+"/notifications/push-config", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, notificationport.CrossBorderNoticeVersion)
	assert.Contains(t, body, "Роскомнадзор")
	status, _, body = apiCall(t, http.MethodGet, org+"/notifications/push-policy", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, notificationport.OwnerPushNoticeVersion)

	// Письмо-приглашение: событие monolith → Kafka → подписка сервиса;
	// токен распечатан ключом платформы сервиса, отправитель — его SMTP.
	invited := "invited-" + uuid.NewString()[:8] + "@example.test"
	invite := func(addr string) {
		status, _, body := apiCall(t, http.MethodPost, org+"/invitations", token, `{"email":"`+addr+`","role":"viewer"}`, "")
		require.Equal(t, http.StatusCreated, status, body)
	}
	invite(invited)
	msgs := a.mail.WaitFor(t, invited, 1, time.Minute)
	assert.Contains(t, msgs[0].Subject, "Приглашение")

	// Журнал доставок шины: отметка потребителя сервиса видна его
	// пользователю, чужие строки — нет.
	admin, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	service, err := pgx.Connect(t.Context(), a.db.NotificationsDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, service.Close(context.Background())) })
	var seen, foreign, all int
	require.NoError(t, service.QueryRow(t.Context(), `SELECT count(*), count(*) FILTER (WHERE consumer NOT LIKE 'notification.%')
		FROM platform.bus_deliveries`).Scan(&seen, &foreign))
	require.NoError(t, admin.QueryRow(t.Context(), `SELECT count(*) FROM platform.bus_deliveries`).Scan(&all))
	assert.Positive(t, seen)
	assert.Zero(t, foreign)
	assert.Greater(t, all, seen, "у других потребителей свои строки")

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

	// Пока сервиса нет, письма не уходят: в монолите доставки больше нет, а
	// событие ждёт в топике.
	late := "late-" + uuid.NewString()[:8] + "@example.test"
	invite(late)
	time.Sleep(3 * time.Second)
	none, err := a.mail.Search(t.Context(), "to:"+late)
	require.NoError(t, err)
	assert.Empty(t, none, "монолит не отправляет письма сам")

	// Сервис вернулся — вызовы снова проходят: соединение восстанавливается
	// без перезапуска монолита, а отложенное письмо уходит.
	svc.start(t)
	a.mail.WaitFor(t, late, 1, time.Minute)
	require.Eventually(t, func() bool {
		status, _, body = apiCall(t, http.MethodGet, org+"/notifications/log", token, "", "")
		return status == http.StatusOK
	}, 15*time.Second, 200*time.Millisecond, body)

}
