//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/authz"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/grpcx"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
	tenantdomain "alveola/internal/tenant/domain"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// freeAddr возвращает свободный адрес на 127.0.0.1. Порт освобождается
// до запуска приложения; окно, в которое его может занять другой
// процесс, на практике пренебрежимо мало.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	return addr
}

type addrs struct {
	public, support, ops string
	// db — база теста (AdminDSN — для проверок в обход RLS).
	db testkit.PostgresDB
	// mail — SMTP-заглушка (R0.3.6). Адресаты оповещений — участники
	// организации теста (R0.8.3, memberEmail).
	mail testkit.MailpitServer
	// idp — поставщик идентичности: токены клиентского API (R0.3.7).
	idp *testkit.OIDCProvider
	// broker, mqttClient — брокер MQTT и идентификатор клиента подписчика
	// конвейера приёма: по ним waitIngestion находит подписку у брокера.
	broker     testkit.EMQXBroker
	mqttClient string
}

// setEnv задаёт конфигурацию приложения переменными окружения — так же,
// как в кластере. Тесты этого файла поэтому не параллельны.
func setEnv(t *testing.T) addrs {
	t.Helper()
	a := addrs{public: freeAddr(t), support: freeAddr(t), ops: freeAddr(t)}
	t.Setenv("ALVEOLA_HTTP__ADDR", a.public)
	t.Setenv("ALVEOLA_HTTP__SUPPORT_ADDR", a.support)
	t.Setenv("ALVEOLA_HTTP__OPS_ADDR", a.ops)
	t.Setenv("ALVEOLA_HTTP__SHUTDOWN_TIMEOUT", "10s")
	t.Setenv("ALVEOLA_LOG__LEVEL", "warn")
	db := testkit.PostgresDatabase(t)
	a.db = db
	t.Setenv("ALVEOLA_PG__DSN", db.AppDSN)
	t.Setenv("ALVEOLA_PG__MIGRATE_DSN", db.OwnerDSN)
	// Ключ dev из .env.example (R0.2.10).
	t.Setenv("ALVEOLA_CRYPTO__MASTER_KEY", "YWx2ZW9sYS1kZXYta2V5LW5vdC1mb3ItcHJvZC11c2U=") // gitleaks:allow
	// Ключ имитовставки кодов привязки dev из .env.example (R0.5.1).
	t.Setenv("ALVEOLA_CRYPTO__HMAC_KEY", "YWx2ZW9sYS1kZXYtaG1hYy1rZXktbm90LWZvci1wcm9k") // gitleaks:allow
	// Хранилище телеметрии и брокер (R0.3.4): база ClickHouse на тест,
	// брокер общий для пакета. Идентификатор клиента MQTT уникален: брокер
	// разрывает прежнее подключение с тем же идентификатором.
	chdb := testkit.ClickHouse(t)
	t.Setenv("ALVEOLA_CH__ADDR", chdb.Addr)
	t.Setenv("ALVEOLA_CH__DATABASE", chdb.Database)
	t.Setenv("ALVEOLA_CH__USER", chdb.User)
	t.Setenv("ALVEOLA_CH__PASSWORD", chdb.Password)
	broker := testkit.EMQX(t)
	t.Setenv("ALVEOLA_MQTT__BROKER_URL", broker.InternalURL)
	t.Setenv("ALVEOLA_MQTT__USERNAME", broker.ServiceUsername)
	t.Setenv("ALVEOLA_MQTT__PASSWORD", broker.ServicePassword)
	a.broker = broker
	a.mqttClient = "alveola-ingestion-" + uuid.NewString()
	t.Setenv("ALVEOLA_MQTT__CLIENT_ID", a.mqttClient)
	// Оповещения (R0.3.6): Mailpit общий для пакета; адресаты — участники
	// организации теста со своими адресами (R0.8.3).
	a.mail = testkit.Mailpit(t)
	t.Setenv("ALVEOLA_SMTP__ADDR", a.mail.SMTPAddr)
	t.Setenv("ALVEOLA_SMTP__TLS", "none")
	// Проверка токенов клиентского API (R0.3.7): без области OIDC serve
	// не собирается.
	a.idp = testkit.OIDC(t)
	oidc := a.idp.Config()
	t.Setenv("ALVEOLA_OIDC__ISSUER_URL", oidc.IssuerURL)
	t.Setenv("ALVEOLA_OIDC__CLIENT_ID", oidc.ClientID)
	t.Setenv("ALVEOLA_OIDC__PLATFORM_ISSUER_URL", oidc.PlatformIssuerURL)
	t.Setenv("ALVEOLA_OIDC__PLATFORM_CLIENT_ID", oidc.PlatformClientID)
	// Хранилище сессий BFF (R0.4.2): входит в проверку готовности.
	rdb := testkit.Redis(t)
	t.Setenv("ALVEOLA_REDIS__ADDR", rdb.Addr)
	t.Setenv("ALVEOLA_REDIS__DB", strconv.Itoa(rdb.DB))
	// Административный API Keycloak (R0.4.3) обязателен процессу serve;
	// тесты этого файла организаций не регистрируют и к нему не обращаются.
	t.Setenv("ALVEOLA_KEYCLOAK_ADMIN__CLIENT_SECRET", "serve-test-secret")
	return a
}

// memberEmail — адрес единственного активного участника организации
// tenantID: адресат её оповещений (R0.8.3). Адрес в строке — шифротекстом
// (R0.10.8), открывается полем адреса учётной записи.
func memberEmail(t *testing.T, a addrs, tenantID string) string {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	var (
		user   uuid.UUID
		sealed []byte
	)
	require.NoError(t, conn.QueryRow(t.Context(),
		`SELECT user_id, email_ciphertext FROM tenants.users WHERE tenant_id = $1 AND status = 'ACTIVE'`, tenantID).
		Scan(&user, &sealed))
	email, err := accountEmails(t, a).Open(t.Context(), uuid.MustParse(tenantID), user, sealed)
	require.NoError(t, err)
	return email
}

// accountEmails — поле адреса учётной записи (FR-28c, R0.10.8) с ключами
// конфигурации теста: шифрование адресов участников, которых тест
// заводит в обход API, и чтение адресов из строк.
func accountEmails(t *testing.T, a addrs) *crypto.Field {
	t.Helper()
	cfg, err := config.Load()
	require.NoError(t, err)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(a.db.AppDSN), MaxConns: 2})
	require.NoError(t, err)
	t.Cleanup(closePool)
	keys, err := crypto.TenantKeysFromConfig(cfg.Crypto, pgkeys.New(pool))
	require.NoError(t, err)
	mac, err := crypto.MACFromConfig(cfg.Crypto)
	require.NoError(t, err)
	return crypto.NewField(keys, mac, tenantdomain.AccountEmailField)
}

// insertMember — активный участник user организации tenantID с ролью role
// в обход API: адрес — шифротекстом и имитовставкой, как его пишет модуль
// tenant (R0.10.8).
func insertMember(t *testing.T, a addrs, tenantID string, user uuid.UUID, email, role string) {
	t.Helper()
	f, tenant := accountEmails(t, a), uuid.MustParse(tenantID)
	sealed, err := f.Seal(t.Context(), tenant, user, email)
	require.NoError(t, err)
	mac, err := f.Lookup(tenant, email)
	require.NoError(t, err)
	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	_, err = conn.Exec(t.Context(), `
		INSERT INTO tenants.users (user_id, tenant_id, idp_subject_id, email_ciphertext, email_hmac, org_role, status)
		VALUES ($1, $2, $3, $4, $5, $6, 'ACTIVE')`, user, tenant, user.String(), sealed, mac, role)
	require.NoError(t, err)
}

func get(ctx context.Context, url string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close() //nolint:errcheck // тест
	_, err = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, err
}

// startRun запускает run в горутине и ждёт готовности по /readyz.
func startRun(t *testing.T, a addrs) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- run(context.Background(), []string{"serve"}, io.Discard) }()
	require.Eventually(t, func() bool {
		code, err := get(t.Context(), "http://"+a.ops+"/readyz")
		return err == nil && code == http.StatusOK
	}, 10*time.Second, 50*time.Millisecond, "приложение не стало готовым")
	return done
}

// waitIngestion ждёт, пока подписчик конвейера приёма оформит подписку у
// брокера. Готовность процесса её не ждёт: подписка оформляется в фоне
// после подключения, и показание, отправленное раньше, брокер никому не
// доставит. Пауза фиксированной длины под нагрузкой полного прогона
// иногда оказывалась короче.
func waitIngestion(t *testing.T, a addrs) {
	t.Helper()
	api := a.broker.DashboardURL + "/api/v5/subscriptions?clientid=" + url.QueryEscape(a.mqttClient)
	require.Eventually(t, func() bool {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, api, nil)
		if err != nil {
			return false
		}
		req.SetBasicAuth(a.broker.APIKey, a.broker.APISecret)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close() //nolint:errcheck // тест
		var page struct {
			Data []json.RawMessage `json:"data"`
		}
		return resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&page) == nil && len(page.Data) > 0
	}, 30*time.Second, 100*time.Millisecond, "подписка конвейера приёма у брокера")
}

// Результат задачи R0.2.3: по SIGTERM запрос в полёте завершается
// полностью, готовность снимается до остановки, новые соединения не
// принимаются, Run возвращает nil.
//
// Приложение собирается из тех же провайдеров, что в InitializeApp, но
// с дополнительным медленным маршрутом на клиентском слушателе:
// обработчиков с долгой работой в приложении пока нет. Сигнал
// обрабатывается так же, как в run, — signal.NotifyContext.
func TestApp_SIGTERMCompletesInFlightRequest(t *testing.T) {
	a := setEnv(t)
	cfg, err := config.Load()
	require.NoError(t, err)
	tel, cleanup, err := otel.New(t.Context(), cfg, otel.WithLogOutput(io.Discard))
	require.NoError(t, err)
	defer cleanup()
	pw := newProblemWriter(tel.Logger)

	entered := make(chan struct{})
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/slow", func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		if r.Context().Err() != nil {
			http.Error(w, "контекст запроса отменён", http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, "готово") //nolint:errcheck // тестовый обработчик
	})
	public, err := apiStack(mux, cfg, tel, pw)
	require.NoError(t, err)
	authenticator, err := newAuthenticator(cfg)
	require.NoError(t, err)
	health := httpx.NewHealth()
	pool, closePool, err := newPool(t.Context(), cfg, health)
	require.NoError(t, err)
	defer closePool()
	cipher, err := newCipher(cfg)
	require.NoError(t, err)
	dlq, err := newDeadLetters(pool, cipher, newClock())
	require.NoError(t, err)
	bus, err := newBus(cfg, pool, newClock(), dlq, tel.Logger)
	require.NoError(t, err)
	chConn, closeCH, err := newClickHouse(t.Context(), cfg)
	require.NoError(t, err)
	defer closeCH()
	devices, err := newDeviceRegistry(pool, bus, DevicesClient{})
	require.NoError(t, err)
	rdb, closeRedis := newRedis(cfg, health)
	defer closeRedis()
	cache := newResolutionCache(rdb)
	tiered, err := newIngestionCache(cfg, cache)
	require.NoError(t, err)
	validator, err := newIngestionValidator(devices, tiered, tel)
	require.NoError(t, err)
	ingestion, err := newIngestion(cfg, pool, bus, chConn, validator, cache, tiered, rdb, newClock(), tel)
	require.NoError(t, err)
	hook, err := newBrokerAuthz(validator, tel)
	require.NoError(t, err)
	monitoringJobs, err := newMonitoringJobs(cfg, pool, tel.Logger)
	require.NoError(t, err)
	notificationJobs, closeNotificationJobs, err := newNotificationJobs(cfg, pool, tel.Logger)
	require.NoError(t, err)
	defer closeNotificationJobs()
	lifecycle, err := newAlertLifecycle(pool, bus, monitoringJobs, newClock())
	require.NoError(t, err)
	monitoring, err := newMonitoring(lifecycle, bus, newClock(), tel)
	require.NoError(t, err)
	keys, err := newTenantKeys(cfg, pool, nil)
	require.NoError(t, err)
	tenants, err := newTenantModule(cfg, pool, bus, cipher, keys, devices, newRuleRegistry(pool, MonitoringClient{}, newClock()), newClock(), tel.Logger)
	require.NoError(t, err)
	// Исполнитель доставки регистрирует модуль Notifications: клиент river
	// без исполнителей не запускается. Адресаты — участники организации
	// (R0.8.3): отбору нужны порт модуля tenant и контактные каналы.
	email, err := newEmail(cfg, newClock())
	require.NoError(t, err)
	push, err := newPushProviders(cfg)
	require.NoError(t, err)
	contacts, err := newContactChannels(cfg, pool, keys, rdb, newRateLimiter(rdb, newClock()), newTenants(tenants), push,
		newClock())
	require.NoError(t, err)
	// Отбор адресатов по области действия (R1.3.9) — встроенная
	// реализация порта авторизации.
	az := authz.NewEmbedded(tenants.RoleSource(), authz.Locators{Site: tenants.SiteLocator()})
	_, err = newNotifications(cfg, newNotificationAssembly(pool, bus, notificationJobs, email, push, contacts,
		newNotificationPreferences(pool, newClock()), newTenants(tenants), az, cipher, newClock(), tel))
	require.NoError(t, err)
	admin, err := newAdmin(pool, keys, newTenants(tenants), newClock(), tel)
	require.NoError(t, err)
	support, err := newSupportServer(cfg, tel, pw, authenticator, newClock(), ConsoleSessions{}, rdb, newTenants(tenants),
		admin, newBinder(newTenants(tenants), newClock(), tel.Logger), devices.DeviceRegistry, nil)
	require.NoError(t, err)
	tenantJobs, err := newTenantJobs(pool, tenants, tel.Logger)
	require.NoError(t, err)
	kc, err := newKeycloakAdmin(cfg)
	require.NoError(t, err)
	store := newRuntimeStore(rdb)
	cmds, err := newRuntimeCommands(cfg, pool, bus, store, rdb, devices.DeviceRegistry, newClock(), tel.Logger)
	require.NoError(t, err)
	runtime, err := newDeviceRuntime(cfg, pool, bus, rdb, store, cmds, newBoundDevices(pool, DevicesClient{}), newClock(), tel)
	require.NoError(t, err)
	// Очередь планировщика (R1.5.1): App.Run запускает её наравне с
	// остальными очередями. Заявок на данные тест не создаёт (R1.5.2):
	// из владельцев данных нужен только порт заявок модуля tenant.
	schedulerJobs, err := newSchedulerJobs(cfg, pool, bus, SchedulerSources{Tenants: newTenants(tenants)}, ExportBucket{},
		newClock(), tel)
	require.NoError(t, err)
	app := &App{
		Logger:         tel.Logger,
		Health:         health,
		DB:             pool,
		Bus:            bus,
		Ingestion:      ingestion,
		Monitoring:     monitoring,
		TenantJobs:     tenantJobs,
		MonitoringJobs: monitoringJobs,
		// Очередь доставки (R0.8.2): App.Run запускает её наравне с
		// остальными очередями.
		NotificationJobs: notificationJobs,
		SchedulerJobs:    schedulerJobs,
		Recovery:         newRecovery(cfg, kc, tel.Logger),
		Runtime:          runtime,
		GRPC:             GRPCServer{grpcx.NewServer(cfg.GRPC, tel.Logger)},
		Public:           PublicServer{httpx.NewServer("public", cfg.HTTP.Addr, public, cfg.HTTP, tel.Logger)},
		Support:          support,
		Ops:              newOpsServer(cfg, tel, health, pw, hook, Provisioning{}, runtime, newPlatformHealth(cfg, pool, newClock())),
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	require.Eventually(t, func() bool {
		code, err := get(t.Context(), "http://"+a.ops+"/readyz")
		return err == nil && code == http.StatusOK
	}, 10*time.Second, 50*time.Millisecond, "приложение не стало готовым")

	type result struct {
		status int
		body   string
		err    error
	}
	got := make(chan result, 1)
	go func() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+a.public+"/api/v1/slow", http.NoBody)
		if err != nil {
			got <- result{err: err}
			return
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			got <- result{err: err}
			return
		}
		defer resp.Body.Close() //nolint:errcheck // тест
		b, err := io.ReadAll(resp.Body)
		got <- result{status: resp.StatusCode, body: string(b), err: err}
	}()
	<-entered

	require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))

	// Готовность снимается первой, служебный слушатель ещё отвечает.
	require.Eventually(t, func() bool {
		code, err := get(t.Context(), "http://"+a.ops+"/readyz")
		return err == nil && code == http.StatusServiceUnavailable
	}, 5*time.Second, 20*time.Millisecond, "готовность не снята")

	// Новые соединения клиентский слушатель уже не принимает.
	var d net.Dialer
	require.Eventually(t, func() bool {
		c, err := d.DialContext(t.Context(), "tcp", a.public)
		if err != nil {
			return true
		}
		_ = c.Close() //nolint:errcheck // тест
		return false
	}, 5*time.Second, 20*time.Millisecond, "клиентский слушатель принимает соединения после SIGTERM")

	select {
	case err := <-done:
		t.Fatalf("приложение остановилось, не дождавшись запроса в полёте: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	close(release)
	r := <-got
	require.NoError(t, r.err, "запрос в полёте не потерян")
	assert.Equal(t, http.StatusOK, r.status)
	assert.Equal(t, "готово", r.body)

	select {
	case err := <-done:
		require.NoError(t, err, "корректная остановка — без ошибки")
	case <-time.After(10 * time.Second):
		t.Fatal("приложение не остановилось")
	}
	_, err = get(t.Context(), "http://"+a.ops+"/healthz")
	assert.Error(t, err, "служебный слушатель остановлен последним")
}

// Полная сборка (config.Load → InitializeApp → App.Run) по SIGTERM
// останавливается без ошибки: run возвращает nil, процесс выходит с
// кодом 0.
func TestRun_SIGTERMStopsCleanly(t *testing.T) {
	a := setEnv(t)
	done := startRun(t, a)

	// Маршруты клиентского API зарегистрированы (R0.3.7) и требуют токена;
	// путь вне контракта — 404.
	code, err := get(t.Context(), "http://"+a.public+"/api/v1/organizations/"+uuid.NewString()+"/telemetry/latest")
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnauthorized, code, "без токена")
	code, err = get(t.Context(), "http://"+a.public+"/api/v1/no-such-path")
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, code)

	require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(15 * time.Second):
		t.Fatal("run не завершился по SIGTERM")
	}
}

// Отказ одного слушателя останавливает остальные, и run возвращает
// ошибку (код выхода 1), а не продолжает работу без консоли поддержки.
func TestRun_ListenerFailureStopsAll(t *testing.T) {
	a := setEnv(t)
	busy, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer busy.Close() //nolint:errcheck // тест
	t.Setenv("ALVEOLA_HTTP__SUPPORT_ADDR", busy.Addr().String())

	done := make(chan error, 1)
	go func() { done <- run(context.Background(), nil, io.Discard) }()
	select {
	case err := <-done:
		require.Error(t, err)
		assert.Contains(t, err.Error(), "слушатель support")
	case <-time.After(15 * time.Second):
		t.Fatal("run не завершился при отказе слушателя")
	}
	_, err = get(t.Context(), "http://"+a.ops+"/healthz")
	assert.Error(t, err, "служебный слушатель тоже остановлен")
}

// Невалидная конфигурация — отказ старта до открытия слушателей.
func TestRun_InvalidConfigFailsFast(t *testing.T) {
	a := setEnv(t)
	t.Setenv("ALVEOLA_APP__ENV", "qa")

	err := run(context.Background(), nil, io.Discard)
	require.ErrorIs(t, err, config.ErrInvalid)
	assert.True(t, strings.Contains(err.Error(), "app.env"))
	_, err = get(t.Context(), "http://"+a.ops+"/healthz")
	assert.Error(t, err, "слушатели не открывались")
}

// alveola migrate status|up от владельца схем: база теста уже содержит
// все миграции (шаблон testkit), поэтому up ничего не применяет.
func TestRun_Migrate(t *testing.T) {
	setEnv(t)
	var out strings.Builder
	require.NoError(t, run(context.Background(), []string{"migrate", "status"}, &out))
	assert.Contains(t, out.String(), "0020401_platform_roles.sql")

	out.Reset()
	require.NoError(t, run(context.Background(), []string{"migrate", "up"}, &out))
	assert.Contains(t, out.String(), "новых миграций нет")
}

// Без pg.migrate_dsn подкоманда migrate отказывает с понятной ошибкой,
// а не пытается выполнить DDL от пользователя приложения.
func TestRun_MigrateRequiresOwnerDSN(t *testing.T) {
	setEnv(t)
	t.Setenv("ALVEOLA_PG__MIGRATE_DSN", "")
	err := run(context.Background(), []string{"migrate", "up"}, io.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pg.migrate_dsn не задан")
}

// Готовность зависит от базы и хранилища сессий: /readyz перечисляет
// проверки postgres и redis.
func TestRun_ReadinessIncludesPostgresAndRedis(t *testing.T) {
	a := setEnv(t)
	done := startRun(t, a)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+a.ops+"/readyz", http.NoBody)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, resp.Body.Close())
	require.NoError(t, err)
	assert.JSONEq(t, `{"status":"ready","checks":{"postgres":"ok","redis":"ok"}}`, string(body), "хранилище сессий BFF — с R0.4.2")

	require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
	require.NoError(t, <-done)
}
