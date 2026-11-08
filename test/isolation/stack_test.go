//go:build isolation

package isolation

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	adminrepo "alveola/internal/admin/adapter/repo"
	adminapp "alveola/internal/admin/app"
	adminactivity "alveola/internal/admin/app/activity"
	devicerepo "alveola/internal/device/identity/adapter/repo"
	deviceapp "alveola/internal/device/identity/app"
	"alveola/internal/device/identity/app/binding"
	"alveola/internal/device/identity/app/claim"
	devicediagnostics "alveola/internal/device/identity/app/diagnostics"
	runtimecache "alveola/internal/device/runtime/adapter/cache"
	runtimerepo "alveola/internal/device/runtime/adapter/repo"
	runtimeapp "alveola/internal/device/runtime/app"
	"alveola/internal/device/runtime/app/commands"
	runtimestatus "alveola/internal/device/runtime/app/status"
	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/app/staff"
	"alveola/internal/gateway/app/support"
	"alveola/internal/gateway/app/tenantctx"
	monitoringrepo "alveola/internal/monitoring/adapter/repo"
	monitoringapp "alveola/internal/monitoring/app"
	"alveola/internal/monitoring/app/alertquery"
	"alveola/internal/monitoring/app/alerts"
	"alveola/internal/monitoring/app/rules"
	notificationcache "alveola/internal/notification/adapter/cache"
	notificationrepo "alveola/internal/notification/adapter/repo"
	notificationapp "alveola/internal/notification/app"
	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/app/deliverylog"
	"alveola/internal/notification/app/preferences"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/authz"
	authzmocks "alveola/internal/platform/authz/mocks"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/ratelimit"
	"alveola/internal/platform/testkit"
	"alveola/internal/telemetry/aggregation/adapter/chquery"
	aggregationapp "alveola/internal/telemetry/aggregation/app"
	aggregationhistory "alveola/internal/telemetry/aggregation/app/history"
	aggregationlatest "alveola/internal/telemetry/aggregation/app/latest"
	aggregationlifecycle "alveola/internal/telemetry/aggregation/app/lifecycle"
	tenantrepo "alveola/internal/tenant/adapter/repo"
	tenantapp "alveola/internal/tenant/app"
	"alveola/internal/tenant/app/deviceusage"
	"alveola/internal/tenant/app/ruleusage"
	tenantdomain "alveola/internal/tenant/domain"
	chmigrations "alveola/migrations/clickhouse"
)

// roleMode — источник ролей движка авторизации стенда. Слои защиты
// проверяются по отдельности (10-test-strategy.md, раздел 5, шаг 7:
// «тест обязан падать на каждой из них по отдельности»), поэтому тест
// слоя выключает слои, которые иначе замаскировали бы его отказ.
type roleMode int

const (
	// rolesReal — роли из tenants.users (модуль tenant, как в cmd/):
	// все три слоя включены.
	rolesReal roleMode = iota
	// rolesPermissive — любой пользователь — владелец любой организации:
	// движок авторизации не различает организации по ролям, и
	// межорганизационную границу держит только сверка {orgId} в
	// tenantctx (тест слоя Gateway).
	rolesPermissive
	// rolesUnavailable — источник ролей отказывает: движок авторизации
	// недоступен (TC-FR51-03, TC-NFR-SEC7-04).
	rolesUnavailable
)

// stack — клиентский API Gateway поверх настоящих модулей над базой с
// фикстурой двух организаций (шаг 1): организации, участники,
// приглашения, подписка и отчёт об использовании — модуль tenant;
// устройства и привязка по коду — device/identity; состояние связи —
// device/runtime над Redis; правила и тревоги — Monitoring & Rules;
// показания — Telemetry Aggregation над ClickHouse; контактные каналы и
// журнал доставки — Notifications. Сборка повторяет провайдеры
// cmd/alveola (providers.go): процесс serve собирается так же.
type stack struct {
	*env
	srv *httptest.Server
	// support — слушатель консоли поддержки (R1.4): операции /support/**
	// со staff.Middleware над теми же модулями.
	support   *httptest.Server
	idp       *testkit.OIDCProvider
	ch        driver.Conn
	authz     authz.Authorizer
	devices   *deviceapp.Service
	tenantSvc *tenantapp.Service
	// emails — поле адреса учётной записи (R0.10.8): участники, которых
	// тест заводит в обход API, получают адрес шифротекстом.
	emails *crypto.Field
}

func newStack(t *testing.T, mode roleMode) *stack {
	t.Helper()
	e := newEnv(t, 8)
	idp := testkit.OIDC(t)
	a, err := authn.New(idp.Config())
	require.NoError(t, err)
	logger := slog.New(slog.DiscardHandler)
	pw := problem.New(logger)
	clk := clock.System{}

	cipher, err := crypto.New(testkit.TestMasterKey)
	require.NoError(t, err)
	mac, err := crypto.NewMAC(testkit.TestHMACKey)
	require.NoError(t, err)
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, pgkeys.New(e.pool))
	require.NoError(t, err)
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	chConn := clickHouse(t)

	// Публикаторы исходящих таблиц модулей без шины: доставка событий
	// подписчикам стенду не нужна, записи остаются в outbox.
	publisher := func(schema string) msgbus.Publisher {
		p, err := inproc.OutboxPublisher(outbox.Table(schema), clk)
		require.NoError(t, err)
		return p
	}

	// Записи отношений движка авторизации (R1.3.2) — тоже только в outbox.
	relations := func(schema string) *relation.Writer {
		w, err := relation.NewWriter(outbox.Table(schema), clk)
		require.NoError(t, err)
		return w
	}

	// Реестр устройств без привязки — для отчёта об использовании и
	// решений о доступе; с привязкой — для Gateway (как
	// newDeviceRegistry и newDevices).
	devRepo := devicerepo.NewDeviceRepo()
	registry := deviceapp.New(e.pool, devRepo, nil)
	monRepo := monitoringrepo.New()
	ruleCounter := monitoringapp.New(rules.New(e.pool, monRepo, nil, nil, nil, clk), alertquery.New(e.pool, monRepo), nil)
	emails := crypto.NewField(keys, mac, tenantdomain.AccountEmailField)
	tenants := tenantapp.New(tenantapp.Deps{
		Pool: e.pool, Tenants: tenantrepo.NewTenantRepo(), Members: tenantrepo.NewMemberRepo(),
		Invitations: tenantrepo.NewInvitationRepo(), Sites: tenantrepo.NewSiteRepo(), SiteRoles: tenantrepo.NewSiteRoleRepo(), Plans: tenantdomain.DefaultPlanCatalog(),
		Devices: registry, Rules: ruleCounter, RuleUsage: ruleusage.New(e.pool, tenantrepo.RuleUsageRepo{}),
		DeviceUsage: deviceusage.New(e.pool, tenantrepo.DeviceUsageRepo{}),
		Events:      publisher("tenants"), Relations: relations("tenants"),
		DataRequests: tenantrepo.NewDataRequestRepo(),
		Sealer:       cipher, Emails: emails,
		Clock: clk, Logger: logger,
	})
	limiter := ratelimit.New(rdb, clk)
	bind := binding.New(e.pool, devRepo, tenants, publisher("devices"), relations("devices"), mac,
		claim.New(e.pool, devRepo, limiter, clk, logger), clk)
	// Поиск по серийному номеру для консоли поддержки (R1.4.4): отказы
	// обработки — из очереди неразобранных; выпуска сертификатов у стенда
	// нет.
	dlq, err := msgbus.NewFailedMessages(e.pool, cipher, clk, nil)
	require.NoError(t, err)
	devices := deviceapp.New(e.pool, devRepo, bind,
		deviceapp.WithDiagnostics(devicediagnostics.New(e.pool, devRepo, nil, dlq, tenants, clk)))

	lifecycle := alerts.New(alerts.Deps{Pool: e.pool, Rules: monRepo, States: monRepo, Alerts: monRepo,
		Events: publisher("rules"), Clock: clk})
	monitoring := monitoringapp.New(rules.New(e.pool, monRepo, registry, tenants, lifecycle, clk),
		alertquery.New(e.pool, monRepo), lifecycle)
	reader := chquery.New(chConn)
	telemetry := aggregationapp.New(aggregationlatest.New(reader, registry, monitoring, clk),
		aggregationhistory.New(reader, tenants, clk), aggregationlifecycle.New(reader, reader))
	notifications := notificationapp.New(channels.New(channels.Deps{Pool: e.pool, Repo: notificationrepo.NewChannels(),
		Keys: keys, MAC: mac, Codes: notificationcache.NewCodes(rdb), Attempts: limiter,
		Members: tenants, Clock: clk, Preferences: notificationrepo.NewPreferences(), Policies: notificationrepo.NewPolicies()}),
		deliverylog.New(e.pool, notificationrepo.New()),
		preferences.New(e.pool, notificationrepo.NewPreferences(), notificationrepo.NewChannels(), clk))

	var decider authz.Authorizer
	locators := authz.Locators{Device: registry.Locator(), Site: tenants.SiteLocator()}
	switch mode {
	case rolesReal:
		decider = authz.NewEmbedded(tenants.RoleSource(), locators)
	case rolesPermissive:
		roles := authzmocks.NewRoleSource(t)
		roles.EXPECT().Roles(mock.Anything, mock.Anything, mock.Anything).Return(authz.Roles{Org: authz.OrgOwner}, nil).Maybe()
		decider = authz.NewEmbedded(roles, locators)
	case rolesUnavailable:
		roles := authzmocks.NewRoleSource(t)
		roles.EXPECT().Roles(mock.Anything, mock.Anything, mock.Anything).
			Return(authz.Roles{}, errors.New("источник ролей недоступен")).Maybe()
		decider = authz.NewEmbedded(roles, locators)
	}

	// Device Runtime (R1.2.3): состояние связи и команды; брокера у стенда
	// нет — команды принимаются и ждут.
	store := runtimecache.New(rdb)
	runtime := runtimeapp.New(runtimestatus.New(store), commands.New(commands.Deps{Pool: e.pool, Repo: runtimerepo.Commands{},
		Events: publisher("runtime"), Marks: runtimecache.NewCommandMarks(rdb), Locator: store, Devices: devices, Clock: clk,
		Logger: logger}))

	// Журнал действий организации (R2.7.1) — настоящий модуль admin над
	// audit.activity_log.
	activity := adminactivity.New(adminrepo.NewActivity(e.pool), tenants, clk, logger)

	binder := tenantctx.NewBinder(tenants, clk, time.Minute, logger)
	mux := http.NewServeMux()
	httpin.Register(mux, httpin.NewServer(httpin.Deps{
		Telemetry: telemetry, Tenants: tenants, Devices: devices, Runtime: runtime,
		Monitoring: monitoring, Notifications: notifications, Authz: decider, Confirmer: binder,
		Activity: activity,
	}), pw, logger, httpin.Options{Auth: authn.Middleware(a, pw, authn.RealmClient), Tenant: binder.Middleware(pw)})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	// Консоль поддержки (R1.4.1): свой слушатель, как newSupportServer.
	// Журнал операторов — настоящий модуль admin (R1.4.2).
	audit := adminapp.New(adminapp.Deps{Repo: adminrepo.NewAuditRepo(e.pool), Reader: adminrepo.NewAuditReader(e.pool),
		Keys: keys, Tenants: tenants, Clock: clk, Logger: logger})
	console := support.New(support.Deps{Tenants: tenants, Audit: audit, Devices: devices, Runtime: runtime,
		TenantCache: binder, Logger: logger})
	supportMux := http.NewServeMux()
	httpin.Register(supportMux, httpin.NewServer(httpin.Deps{Support: console}), pw, logger,
		httpin.Options{Auth: staff.Middleware(a, clk, pw, staff.WithRefusals(console.RecordRefusal)), Include: httpin.IsConsole})
	supportSrv := httptest.NewServer(supportMux)
	t.Cleanup(supportSrv.Close)
	return &stack{env: e, srv: srv, support: supportSrv, idp: idp, ch: chConn, authz: decider, devices: registry,
		tenantSvc: tenants, emails: emails}
}

// staffCall — запрос к слушателю консоли поддержки с токеном token.
func (s *stack) staffCall(t *testing.T, token, method, path, body string) response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, s.support.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", uuid.NewString())
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	out, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return response{status: resp.StatusCode, header: resp.Header, body: out}
}

// clickHouse — база телеметрии стенда со схемой из migrations/clickhouse.
func clickHouse(t *testing.T) driver.Conn {
	t.Helper()
	db := testkit.ClickHouse(t)
	require.NoError(t, chmigrations.Run(t.Context(), db.Options(), chmigrations.CommandUp, io.Discard))
	conn, err := clickhouse.Open(db.Options())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close()) })
	return conn
}

// reading — показание в ClickHouse от имени организации tenant (так его
// записывает приёмник конвейера, R0.3.4).
func (s *stack) reading(t *testing.T, tenant, device uuid.UUID, at time.Time, co2 float32) {
	t.Helper()
	require.NoError(t, s.ch.Exec(t.Context(), `
		INSERT INTO readings (tenant_id, device_id, observed_at, co2_ppm, temperature_c, humidity_pct, aqi,
		                      aqi_dominant_metric, aqi_formula_version, retention_days, buffered)
		VALUES (?, ?, ?, ?, 22.5, 41, 120, 'CO2_PPM', 2, 14, 0)`, tenant, device, at.UTC(), co2))
}

// response — ответ API: код, заголовки и тело.
type response struct {
	status int
	header http.Header
	body   []byte
}

// as — запрос пользователя user организации tenant (токен клиентской
// области). Изменяющим запросам — Idempotency-Key и If-Match, как у
// веб-клиента; правила без верного ETag отвергаются только после
// проверки доступа (R0.7.1).
func (s *stack) as(t *testing.T, user, tenant uuid.UUID, method, path, body string) response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, s.srv.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+s.idp.Token(t, user, tenant))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Idempotency-Key", uuid.NewString())
	req.Header.Set("If-Match", `"any"`)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	out, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return response{status: resp.StatusCode, header: resp.Header, body: out}
}

// call — запрос владельца организации A (фикстура).
func (s *stack) call(t *testing.T, method, path, body string) (int, []byte) {
	t.Helper()
	r := s.as(t, s.tenants.A.UserIDs[0], s.tenants.A.ID, method, path, body)
	return r.status, r.body
}

// orgA — префикс маршрутов организации A.
func (s *stack) orgA() string { return "/api/v1/organizations/" + s.tenants.A.ID.String() }

// problemFields — поля тела ответа об ошибке, по которым сравниваются
// «чужой» и «несуществующий» (10-test-strategy.md, TC-FR10-01: type,
// title, status, detail; traceId и instance различаются у любых двух
// запросов).
func problemFields(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var p map[string]any
	require.NoError(t, json.Unmarshal(body, &p), string(body))
	delete(p, "traceId")
	delete(p, "instance")
	return p
}

// variableHeaders — заголовки, различающиеся у любых двух ответов.
var variableHeaders = []string{"Date"}

// headerNames — имена заголовков ответа без переменных: отличающийся
// набор (Retry-After, ETag, Location) выдал бы существование ресурса
// (tenant-isolation.md, раздел 6, «отсутствие любых признаков
// существования объекта»).
func headerNames(h http.Header) []string {
	names := make([]string, 0, len(h))
	for k := range h {
		if !slices.Contains(variableHeaders, k) {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	return names
}

// assertIndistinguishable — ответ для чужого ресурса неотличим от ответа
// для заведомо несуществующего (шаги 3–4): оба 404, совпадают поля type,
// title, status, detail, набор заголовков и длина тела. Длина
// сравнивается целиком: переменные traceId (32 шестнадцатеричных знака)
// и instance (путь запроса с идентификатором той же длины) длину не
// меняют, а отличающийся detail или лишнее поле — меняют.
func assertIndistinguishable(t *testing.T, what string, foreign, missing response) bool {
	t.Helper()
	ok := assert.Equal(t, http.StatusNotFound, foreign.status, "%s: чужой ресурс — 404: %s", what, foreign.body)
	ok = assert.Equal(t, http.StatusNotFound, missing.status, "%s: несуществующий — 404: %s", what, missing.body) && ok
	if !ok {
		return false
	}
	ok = assert.Equal(t, problemFields(t, missing.body), problemFields(t, foreign.body),
		"%s: тело для чужого ресурса отличается от тела для несуществующего", what) && ok
	ok = assert.Equal(t, headerNames(missing.header), headerNames(foreign.header), "%s: набор заголовков", what) && ok
	return assert.Len(t, foreign.body, len(missing.body), "%s: длина тела", what) && ok
}
