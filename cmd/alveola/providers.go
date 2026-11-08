package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/redis/go-redis/v9"

	"alveola/internal/admin/adapter/alertmanager"
	adminbus "alveola/internal/admin/adapter/bus"
	adminrepo "alveola/internal/admin/adapter/repo"
	adminapp "alveola/internal/admin/app"
	adminactivity "alveola/internal/admin/app/activity"
	adminhealth "alveola/internal/admin/app/health"
	adminport "alveola/internal/admin/port"
	identityassembly "alveola/internal/device/identity/adapter/assembly"
	devicebus "alveola/internal/device/identity/adapter/bus"
	deviceclient "alveola/internal/device/identity/adapter/grpcclient"
	devicegrpc "alveola/internal/device/identity/adapter/grpcin"
	"alveola/internal/device/identity/app/binding"
	devicediagnostics "alveola/internal/device/identity/app/diagnostics"
	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/device/provisioning/adapter/crl"
	runtimeassembly "alveola/internal/device/runtime/adapter/assembly"
	"alveola/internal/device/runtime/adapter/brokerpresence"
	runtimecache "alveola/internal/device/runtime/adapter/cache"
	runtimeclient "alveola/internal/device/runtime/adapter/grpcclient"
	"alveola/internal/device/runtime/app/commands"
	runtimeport "alveola/internal/device/runtime/port"
	gatewaybus "alveola/internal/gateway/adapter/bus"
	gatewaycache "alveola/internal/gateway/adapter/cache"
	"alveola/internal/gateway/adapter/consoleui"
	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/adapter/idem"
	"alveola/internal/gateway/adapter/oidcclient"
	"alveola/internal/gateway/adapter/sessionstore"
	"alveola/internal/gateway/adapter/webui"
	gatewayonboarding "alveola/internal/gateway/app/onboarding"
	gatewayratelimit "alveola/internal/gateway/app/ratelimit"
	"alveola/internal/gateway/app/scope"
	"alveola/internal/gateway/app/session"
	"alveola/internal/gateway/app/staff"
	"alveola/internal/gateway/app/support"
	"alveola/internal/gateway/app/tenantctx"
	identitybus "alveola/internal/identity/adapter/bus"
	"alveola/internal/identity/adapter/idp"
	identityrepo "alveola/internal/identity/adapter/repo"
	identityapp "alveola/internal/identity/app"
	identityoffboarding "alveola/internal/identity/app/offboarding"
	identityonboarding "alveola/internal/identity/app/onboarding"
	identityprofiles "alveola/internal/identity/app/profiles"
	"alveola/internal/identity/app/recovery"
	identitysso "alveola/internal/identity/app/sso"
	identitydomain "alveola/internal/identity/domain"
	identityport "alveola/internal/identity/port"
	monitoringassembly "alveola/internal/monitoring/adapter/assembly"
	monitoringbus "alveola/internal/monitoring/adapter/bus"
	monitoringclient "alveola/internal/monitoring/adapter/grpcclient"
	monitoringgrpc "alveola/internal/monitoring/adapter/grpcin"
	monitoringrepo "alveola/internal/monitoring/adapter/repo"
	monitoringapp "alveola/internal/monitoring/app"
	"alveola/internal/monitoring/app/alertquery"
	monitoringalerts "alveola/internal/monitoring/app/alerts"
	monitoringrules "alveola/internal/monitoring/app/rules"
	monitoringport "alveola/internal/monitoring/port"
	notificationassembly "alveola/internal/notification/adapter/assembly"
	notificationbus "alveola/internal/notification/adapter/bus"
	notificationcache "alveola/internal/notification/adapter/cache"
	notificationemail "alveola/internal/notification/adapter/email"
	notificationgrpc "alveola/internal/notification/adapter/grpcclient"
	notificationpush "alveola/internal/notification/adapter/push"
	notificationrepo "alveola/internal/notification/adapter/repo"
	notificationapp "alveola/internal/notification/app"
	notificationchannels "alveola/internal/notification/app/channels"
	notificationdeliverylog "alveola/internal/notification/app/deliverylog"
	notificationpreferences "alveola/internal/notification/app/preferences"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/ch"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/baokeys"
	"alveola/internal/platform/crypto/keystore"
	"alveola/internal/platform/flags"
	"alveola/internal/platform/grpcx"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/ratelimit"
	"alveola/internal/platform/redisx"
	schedulerbus "alveola/internal/scheduler/adapter/bus"
	schedulerretention "alveola/internal/scheduler/app/retention"
	aggregationassembly "alveola/internal/telemetry/aggregation/adapter/assembly"
	aggregationgrpc "alveola/internal/telemetry/aggregation/adapter/grpcclient"
	aggregationport "alveola/internal/telemetry/aggregation/port"
	ingestionassembly "alveola/internal/telemetry/ingestion/adapter/assembly"
	"alveola/internal/telemetry/ingestion/adapter/brokerauthz"
	ingestionbus "alveola/internal/telemetry/ingestion/adapter/bus"
	ingestioncache "alveola/internal/telemetry/ingestion/adapter/cache"
	"alveola/internal/telemetry/ingestion/app/validate"
	tenantgrpc "alveola/internal/tenant/adapter/grpcin"
	tenantjobs "alveola/internal/tenant/adapter/jobs"
	tenantapp "alveola/internal/tenant/app"
	tenantdomain "alveola/internal/tenant/domain"
	tenantport "alveola/internal/tenant/port"
)

// Провайдеры Wire. Граф собирается в wire.go (тег wireinject); здесь —
// функции, которые он связывает. Инжектор живёт в cmd/, а не в
// internal/: правила depguard запрещают любому пакету internal/ вне
// модуля импортировать его app и adapter, а связывать реализации портов
// с потребителями может только место, которое видит все модули
// (go-module-structure.md, раздел 2.2: «Wire связывает их в cmd/»).

// newTelemetry создаёт провайдеры наблюдаемости и делает их
// глобальными: библиотеки инструментирования берут их оттуда.
func newTelemetry(ctx context.Context, cfg config.Config) (*otel.Telemetry, func(), error) {
	tel, cleanup, err := otel.New(ctx, cfg, otel.WithServiceVersion(version))
	if err != nil {
		return nil, nil, err
	}
	tel.SetGlobal()
	return tel, cleanup, nil
}

// newPool открывает пул PostgreSQL и добавляет его в проверку
// готовности: без базы реплика не принимает запросы.
func newPool(ctx context.Context, cfg config.Config, health *httpx.Health) (*pg.Pool, func(), error) {
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return nil, nil, err
	}
	health.AddCheck("postgres", pool.Ping)
	return pool, cleanup, nil
}

func newLogger(tel *otel.Telemetry) *slog.Logger { return tel.Logger }

// newClock — системные часы (00-conventions.md, раздел 7).
func newClock() clock.Clock { return clock.System{} }

// newCipher — шифрование ключом платформы crypto.master_key (R0.2.10).
// Ключ обязателен для serve: без него процесс не собирается.
func newCipher(cfg config.Config) (*crypto.Cipher, error) { return crypto.FromConfig(cfg.Crypto) }

// newDeadLetters — очередь неразобранных сообщений platform.failed_messages
// (R0.2.10). Модули, обрабатывающие поток вне шины (приём телеметрии,
// R0.6.1), получают её как msgbus.DeadLetterSink.
func newDeadLetters(pool *pg.Pool, cipher *crypto.Cipher, clk clock.Clock) (*msgbus.FailedMessages, error) {
	return msgbus.NewFailedMessages(pool, cipher, clk, nil)
}

// newBus — шина событий: внутрипроцессная (R0.2.9) или Kafka (R2.2.2), по
// bus.driver (bus.go). Модули получают из неё публикатор своей исходящей
// таблицы (bus.Publisher(outbox.Table(...))) и регистрируют подписки
// (bus.Subscribe) в своих провайдерах — до запуска App.Run. Число
// обработчиков внутрипроцессной шины — bus.max_workers (R0.10.3).
func newBus(cfg config.Config, pool *pg.Pool, clk clock.Clock, dlq *msgbus.FailedMessages, logger *slog.Logger) (EventBus, error) {
	return newEventBus(cfg, pool, clk, dlq, logger)
}

func newProblemWriter(logger *slog.Logger) httpx.ProblemWriter { return problem.New(logger) }

// apiStack — middleware клиентского слушателя и слушателя поддержки в
// порядке 00-conventions.md, раздел 14. Аутентификация ставится на
// маршруты операций при регистрации (httpin.Register, R0.3.7) — после
// журнала запроса и до разбора параметров.
func apiStack(mux *http.ServeMux, cfg config.Config, tel *otel.Telemetry, pw httpx.ProblemWriter) (http.Handler, error) {
	trusted, err := httpx.ParseTrustedProxies(cfg.HTTP.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("http.trusted_proxies: %w", err)
	}
	return httpx.Chain(mux,
		httpx.Recoverer(pw, tel.Logger),
		httpx.RequestID(),
		httpx.ClientIP(trusted),
		httpx.Trace(mux, tel),
		httpx.AccessLog(tel.Logger),
	), nil
}

// newAuthenticator — проверка токенов OIDC областей Keycloak (R0.2.13).
// Без настроенной области процесс не собирается: клиентский API без
// аутентификации не обслуживается. К сети при создании не обращается —
// недоступный Keycloak не мешает подняться (authn.New).
func newAuthenticator(cfg config.Config) (*authn.Authenticator, error) { return authn.New(cfg.OIDC) }

// newTelemetryAggregation — порт модуля telemetry/aggregation: текущие
// показания из ClickHouse (R0.3.7; перечень и интервалы устройств — из
// реестра, открытые тревоги — из Monitoring & Rules, R0.6.7), смена срока
// хранения (R0.6.5) и история (R0.6.6; срок хранения тарифа — из порта
// Tenant Management).
//
// При заданном services.telemetry_aggregation — клиент выделенного сервиса
// (R2.5.3): Gateway и планировщик не меняются, порт зеркалит .proto, а
// выгрузка истории идёт потоком частей CSV в тот же io.Writer.
func newTelemetryAggregation(cfg config.Config, conn driver.Conn, tenants tenantport.Tenant,
	devices deviceport.DeviceRegistry, alerts monitoringport.MonitoringRules,
	clk clock.Clock) (aggregationport.TelemetryAggregation, func(), error) {
	if cfg.Services.TelemetryAggregation != "" {
		return aggregationgrpc.Dial(cfg.Services.TelemetryAggregation, cfg.GRPC)
	}
	return aggregationassembly.New(conn, tenants, devices, alerts, clk), func() {}, nil
}

// monitoringRemote — модуль Monitoring & Rules работает выделенным
// сервисом monitoring (services.monitoring, R2.5.4): правила, тревоги,
// подписки модуля, очередь напоминаний и публикатор rules.outbox в этом
// процессе не собираются, а Gateway, планировщик и Tenant вызывают сервис.
// Пустое значение возвращает модуль в процесс (откат, 13-runbook.md, 4.54).
func monitoringRemote(cfg config.Config) bool { return cfg.Services.Monitoring != "" }

// errMonitoringNeedsKafka — сервис на внутрипроцессной шине не получил бы
// ни одного показания, и тревоги молча перестали бы порождаться.
var errMonitoringNeedsKafka = errors.New("services.monitoring: выделенному сервису нужна шина Kafka (bus.driver=kafka)")

// MonitoringClient — клиент сервиса monitoring; nil в поле — модуль в
// процессе. Одно соединение на процесс: его берут и порт для Gateway, и
// порт правил модуля tenant.
type MonitoringClient struct{ *monitoringclient.Client }

// newMonitoringClient — соединение с сервисом monitoring при выделенном
// модуле.
func newMonitoringClient(cfg config.Config) (MonitoringClient, func(), error) {
	if !monitoringRemote(cfg) {
		return MonitoringClient{}, func() {}, nil
	}
	if cfg.Bus.Driver != kafkaDriver {
		return MonitoringClient{}, nil, errMonitoringNeedsKafka
	}
	c, closeConn, err := monitoringclient.Dial(cfg.Services.Monitoring, cfg.GRPC)
	if err != nil {
		return MonitoringClient{}, nil, err
	}
	return MonitoringClient{c}, closeConn, nil
}

// newMonitoringRules — порт модуля monitoring: правила (R0.7.1; предел
// правил на устройство — из порта модуля tenant, принадлежность
// устройства — из реестра устройств, закрытие тревог удалённого правила —
// жизненный цикл тревог, R0.7.3), чтение тревог (R0.6.7, R0.7.2) и
// подтверждение (R0.7.5); monitoringassembly.Rules. При выделенном
// модуле — клиент сервиса (R2.5.4).
func newMonitoringRules(pool *pg.Pool, bus EventBus, tenants tenantport.Tenant, devices DeviceLookup,
	alerts *monitoringalerts.Service, client MonitoringClient, clk clock.Clock) (monitoringport.MonitoringRules, error) {
	if client.Client != nil {
		return client.Client, nil
	}
	return monitoringassembly.Rules(pool, bus, tenants, devices, alerts, clk)
}

// RuleRegistry — правила для модуля tenant: перечень правил площадки
// перед её удалением (FR-59). Свой тип: Wire различает компоненты по типу.
type RuleRegistry struct{ monitoringport.MonitoringRules }

// newRuleRegistry — модуль monitoring без порта пределов и реестра
// устройств. Отдельно от newMonitoringRules: правила зависят от модуля
// tenant (предел), а модуль tenant — от перечня правил площадки, и один
// провайдер замкнул бы граф Wire в цикл (как newDeviceRegistry и
// newDeviceBinding). Занятое правилами для отчёта об использовании модуль
// tenant читает из своей проекции rules.changed (R2.5.4). При выделенном
// модуле — тот же клиент сервиса.
func newRuleRegistry(pool *pg.Pool, client MonitoringClient, clk clock.Clock) RuleRegistry {
	if client.Client != nil {
		return RuleRegistry{client.Client}
	}
	repo := monitoringrepo.New()
	return RuleRegistry{monitoringapp.New(monitoringrules.New(pool, repo, nil, nil, nil, clk), alertquery.New(pool, repo), nil)}
}

// newRedis — клиент Redis: серверные сессии BFF (R0.4.2), далее ключи
// идемпотентности. Входит в проверку готовности: без хранилища сессий
// веб-клиент не обслуживается.
func newRedis(cfg config.Config, health *httpx.Health) (redis.UniversalClient, func()) {
	c := redisx.New(cfg.Redis)
	health.AddCheck("redis", func(ctx context.Context) error { return c.Ping(ctx).Err() })
	return c, func() { _ = c.Close() } //nolint:errcheck // закрытие при остановке процесса
}

// newTenantModule — модуль tenant процесса serve (R0.4.3): публикатор
// исходящей таблицы tenants.outbox регистрируется в шине — события
// регистрации организации (tenant.member.changed) и запросы писем
// приглашения (notifications.requested, R0.4.7) передаёт она. Токены
// приглашений запечатываются ключом платформы. Занятое устройствами и
// правилами для отчёта об использовании (R0.4.12, R0.7.1) — у Device
// Identity и Monitoring & Rules через их порты (экземпляры без привязки
// по коду и без создания правил: оба сами зависят от модуля tenant,
// newDeviceBinding и newMonitoringRules). Адреса участников и
// приглашений — шифротекстом ключом организации и имитовставкой с ключом
// crypto.hmac_key (FR-28c, R0.10.8).
func newTenantModule(cfg config.Config, pool *pg.Pool, bus EventBus, cipher *crypto.Cipher, keys *crypto.TenantKeys,
	devices DeviceLookup, rules RuleRegistry, clk clock.Clock, logger *slog.Logger) (*tenantapp.Service, error) {
	events, err := bus.Publisher(tenantsOutbox)
	if err != nil {
		return nil, err
	}
	mac, err := crypto.MACFromConfig(cfg.Crypto)
	if err != nil {
		return nil, err
	}
	emails := crypto.NewField(keys, mac, tenantdomain.AccountEmailField)
	return newTenantService(pool, events, cipher, emails, devices.DeviceRegistry, rules.MonitoringRules, clk, logger)
}

// newTenantJobs — очередь заданий модуля tenant в схеме tenants (R0.4.4):
// периодическое окончание пробного периода (FR-42). Задание ставит лидер
// очереди — одна реплика из всех.
func newTenantJobs(pool *pg.Pool, svc *tenantapp.Service, logger *slog.Logger) (*TenantJobs, error) {
	c, err := jobs.New(pool, jobs.Config{Schema: "tenants", Logger: logger})
	if err != nil {
		return nil, err
	}
	if err := tenantjobs.Register(c, svc.Trials()); err != nil {
		return nil, err
	}
	return &TenantJobs{c}, nil
}

// newDeviceTenantStatus — подписчик tenant.status.changed модуля
// device/identity (R0.4.4): копия статуса организации у устройств
// (devices.tenant_status, И-4). Подписка регистрируется до запуска шины;
// nil — модуль выделен в сервис devices (R2.5.5).
func newDeviceTenantStatus(cfg config.Config, pool *pg.Pool, bus EventBus) (*devicebus.TenantStatus, error) {
	if devicesRemote(cfg) {
		return nil, nil //nolint:nilnil // nil — модуль не в этом процессе
	}
	return identityassembly.TenantStatus(pool, bus)
}

// newSchedulerRetention — подписка планировщика на tenant.status.changed
// (R0.6.5): срок хранения существующих показаний приводится к сроку
// тарифа организации (решение Р-7) через порт Telemetry Aggregation.
func newSchedulerRetention(tenants tenantport.Tenant, telemetry aggregationport.TelemetryAggregation, bus EventBus,
	logger *slog.Logger) (*schedulerbus.TenantStatus, error) {
	c := schedulerbus.NewTenantStatus(schedulerretention.New(tenants, telemetry, logger))
	if err := bus.Subscribe(c.Subscription()); err != nil {
		return nil, err
	}
	return c, nil
}

// newTenants — порт модуля tenant для Gateway: регистрация, состояние
// организации (tenantctx), название и роль в GET /me.
func newTenants(svc *tenantapp.Service) tenantport.Tenant { return svc }

// newAuthorizer — решения о доступе (platform/authz), реализация — по
// authz.engine (R1.3.3; риск R-13): embedded — библиотека в процессе, роли
// из tenants.users (R0.4.3), принадлежность устройств — из devices.devices
// (R0.5.2); permify — движок Permify (отношения переносят публикаторы
// outbox, R1.3.2) с кэшем положительных решений Gateway в Redis (25 с,
// 10a/07). Вызывающий код (httpin, authz.Require) один для обеих.
// Принадлежность площадок встроенной реализации — модуль tenant
// (R1.3.5).
func newAuthorizer(cfg config.Config, svc *tenantapp.Service, devices DeviceLookup, cache *gatewaycache.RedisCache,
	tel *otel.Telemetry) (authz.Authorizer, error) {
	if cfg.Authz.Engine != "permify" {
		return authz.NewEmbedded(svc.RoleSource(), authz.Locators{Device: devices.Locator, Site: svc.SiteLocator()}), nil
	}
	client, err := permify.New(cfg.Permify, nil)
	if err != nil {
		return nil, err
	}
	engine, err := permify.NewAuthorizer(client, tel.MeterProvider)
	if err != nil {
		return nil, err
	}
	cached, err := scope.NewCached(engine, cache, tel.Logger, tel.MeterProvider)
	if err != nil {
		return nil, err
	}
	// Окно отзыва прав (R1.3.11): метки ставит подписчик tenant.member.changed.
	cached.TrackRevocations(cache)
	return cached, nil
}

// newDecisionCache — кэш положительных решений о доступе в Redis
// приложения (10a/07, R1.3.3): общий для реплик, сбрасывается подписками
// Gateway на смену ролей и привязок.
func newDecisionCache(rdb redis.UniversalClient) *gatewaycache.RedisCache {
	return gatewaycache.New(rdb)
}

// newKeycloakAdmin — административный API управляемой области (R0.4.3):
// один клиент (и один кэш токена сервисной учётной записи) на модуль
// identity.
func newKeycloakAdmin(cfg config.Config) (*idp.KeycloakAdmin, error) {
	return idp.New(cfg.KeycloakAdmin, nil)
}

// newRecovery — восстановление доступа модуля identity (R0.4.5): очередь
// запросов, цикл обработки которой запускает App.Run. После смены пароля
// Keycloak возвращает пользователя на вход веб-клиента.
func newRecovery(cfg config.Config, kc *idp.KeycloakAdmin, logger *slog.Logger) *recovery.Service {
	return recovery.New(kc, cfg.OIDC.ClientID, loginURL(cfg), logger)
}

// loginURL — вход веб-клиента: куда Keycloak возвращает пользователя после
// подтверждения адреса и смены пароля.
func loginURL(cfg config.Config) string {
	return strings.TrimSuffix(cfg.HTTP.PublicBaseURL, "/") + httpin.BaseURL + "/auth/login"
}

// newIdentity — порт модуля identity: профили пользователей (R0.4.3;
// адрес — шифротекстом ключом организации, R0.10.8), восстановление
// доступа (R0.4.5), удаление учётных записей и профилей организации через
// административный API Keycloak (R1.5.3), федерация корпоративного
// провайдера идентификации (R1.8.3): регистрация провайдера организации в
// управляемом realm и допуск входа по признаку corporate-sso (flagd) и
// тарифу. Метаданные провайдера по http:// — только в dev.
func newIdentity(cfg config.Config, pool *pg.Pool, keys *crypto.TenantKeys, rec *recovery.Service, kc *idp.KeycloakAdmin,
	tenants tenantport.Tenant, features flags.Flags, clk clock.Clock, logger *slog.Logger) identityport.Identity {
	federation := identitysso.New(identitysso.Deps{
		Pool: pool, Repo: identityrepo.NewSSORepo(), Broker: kc, Flags: features, Tenants: tenants, Clock: clk,
		Logger: logger, PublicBaseURL: cfg.HTTP.PublicBaseURL, AllowHTTPMetadata: cfg.App.Env == "dev",
	})
	return identityapp.New(pool, identityrepo.NewProfileRepo(), profileEmails(keys), rec, kc, clk).WithSSO(federation)
}

// newFlags — признаки функциональности по организации (flagd через
// OpenFeature, R1.8.3); без flags.ofrep_url все признаки выключены.
func newFlags(ctx context.Context, cfg config.Config) (flags.Flags, error) {
	return flags.New(ctx, cfg.Flags)
}

// profileEmails — поле адреса профиля (FR-28c, R0.10.8): только
// шифротекст, поиска по адресу профиля нет.
func profileEmails(keys *crypto.TenantKeys) *crypto.Field {
	return crypto.NewField(keys, nil, identitydomain.EmailField)
}

// newIdentityMembers — подписчик tenant.member.changed модуля identity:
// привязка учётной записи к организации и письмо подтверждения адреса при
// добавлении участника (R0.4.3), отключение учётной записи и
// обезличивание профиля при исключении (R0.4.8) — через административный
// API Keycloak. После подтверждения адреса Keycloak возвращает
// пользователя на вход веб-клиента. Подписка регистрируется до запуска
// шины.
func newIdentityMembers(cfg config.Config, pool *pg.Pool, kc *idp.KeycloakAdmin, bus EventBus, clk clock.Clock,
	logger *slog.Logger) (*identitybus.Members, error) {
	onb := identityonboarding.New(kc, cfg.OIDC.ClientID, loginURL(cfg), logger)
	off := identityoffboarding.New(kc, identityprofiles.New(pool, identityrepo.NewProfileRepo(), nil, clk), logger)
	members := identitybus.NewMembers(onb, off)
	if err := bus.Subscribe(members.Subscription()); err != nil {
		return nil, err
	}
	return members, nil
}

// newGatewayMembers — подписчик tenant.member.changed Gateway (R0.4.8):
// при смене роли и исключении участника все его сессии BFF завершаются
// (10a/03, invalidationRule), а положительные решения о доступе
// сбрасываются (R1.3.3); отзыв прав ставит метку для измерения окна отзыва
// (R1.3.11). Без входа через BFF (sessions == nil) подписка остаётся, а
// завершать нечего.
func newGatewayMembers(sessions *session.Manager, cache *gatewaycache.RedisCache, bus EventBus,
	logger *slog.Logger) (*gatewaybus.Members, error) {
	var s gatewaybus.Sessions
	if sessions != nil {
		s = sessions
	}
	members := gatewaybus.NewMembers(s, cache, logger)
	members.TrackRevocations(cache)
	if err := bus.Subscribe(members.Subscription()); err != nil {
		return nil, err
	}
	return members, nil
}

// newGatewayBindings — подписчик device.binding.changed Gateway (R1.3.3):
// сброс положительных решений по устройству при смене привязки и площадки
// (10a/07, invalidateResourceRule).
func newGatewayBindings(cache *gatewaycache.RedisCache, bus EventBus) (*gatewaybus.Bindings, error) {
	b := gatewaybus.NewBindings(cache)
	if err := bus.Subscribe(b.Subscription()); err != nil {
		return nil, err
	}
	return b, nil
}

// newSessions — менеджер сессий BFF (R0.4.2). Без oidc.redirect_url вход
// через BFF выключен: менеджер nil, клиентский API принимает только токен
// в заголовке. После входа профиль пользователя сверяется с Identity &
// Access (R0.4.3).
func newSessions(cfg config.Config, c redis.UniversalClient, cipher *crypto.Cipher, a *authn.Authenticator,
	identity identityport.Identity, clk clock.Clock, logger *slog.Logger) (*session.Manager, error) {
	if cfg.OIDC.RedirectURL == "" {
		return nil, nil
	}
	exchanger, err := oidcclient.New(cfg.OIDC, nil)
	if err != nil {
		return nil, err
	}
	profiles := gatewayonboarding.NewProfiles(identity, logger)
	return session.NewManager(sessionstore.New(c, cipher), exchanger, a, clk, cfg.Session.TTL, logger,
		session.WithPrincipalHook(profiles.Sync), session.WithFederation(gatewayonboarding.NewFederation(identity))), nil
}

// newConsoleSessions — сессии входа в консоль поддержки через BFF
// (R1.4.1): конфиденциальный клиент alveola-support области сотрудников
// (oidc.platform_client_secret, platform_redirect_url), каждый вход —
// свежий, с паролем и одноразовым кодом (oidcclient.NewConsole), сессии —
// в том же хранилище Redis, что у веб-клиента, но принимают только токены
// области сотрудников (session.WithRealm). Без
// oidc.platform_redirect_url вход выключен: консоль принимает только
// токен сотрудника в заголовке.
func newConsoleSessions(cfg config.Config, c redis.UniversalClient, cipher *crypto.Cipher, a *authn.Authenticator,
	clk clock.Clock, logger *slog.Logger) (ConsoleSessions, error) {
	if cfg.OIDC.PlatformRedirectURL == "" {
		return ConsoleSessions{}, nil
	}
	exchanger, err := oidcclient.NewConsole(cfg.OIDC, nil)
	if err != nil {
		return ConsoleSessions{}, err
	}
	return ConsoleSessions{session.NewManager(sessionstore.New(c, cipher), exchanger, a, clk, cfg.Session.TTL, logger,
		session.WithRealm(authn.RealmPlatform))}, nil
}

// newAdmin — журнал операторов (модуль admin, R1.4.2): запись ролью
// alveola_audit_writer (только INSERT), чтение — alveola_audit_reader
// (И-9), персональные данные — шифротекстом ключа организации; отказы
// записи — счётчик для AL-AUDIT-FAIL (R1.7.3).
func newAdmin(pool *pg.Pool, keys *crypto.TenantKeys, tenants tenantport.Tenant, clk clock.Clock,
	tel *otel.Telemetry) (adminport.PlatformAdmin, error) {
	repo, err := adminrepo.NewAuditRepo(pool).WithMetrics(tel.MeterProvider)
	if err != nil {
		return nil, err
	}
	return adminapp.New(adminapp.Deps{Repo: repo, Reader: adminrepo.NewAuditReader(pool),
		Keys: keys, Tenants: tenants, Clock: clk, Logger: tel.Logger}), nil
}

// newActivityLog — журнал действий внутри организации (модуль admin,
// R2.7.1): записи — по событию activity.recorded модулей-источников, срок
// хранения — по тарифу организации (пересчёт — по tenant.status.changed).
func newActivityLog(pool *pg.Pool, tenants tenantport.Tenant, clk clock.Clock, logger *slog.Logger) *adminactivity.Service {
	return adminactivity.New(adminrepo.NewActivity(pool), tenants, clk, logger)
}

// newActivityLogPort — входящий порт журнала действий организации для
// Gateway и выгрузки данных.
func newActivityLogPort(s *adminactivity.Service) adminport.ActivityLog { return s }

// newAdminActivity — подписки модуля admin на activity.recorded (запись в
// журнал организации) и tenant.status.changed (срок хранения по тарифу).
// Подписки регистрируются до запуска шины.
func newAdminActivity(s *adminactivity.Service, bus EventBus) (*adminbus.Activity, error) {
	c := adminbus.NewActivity(s, s)
	for _, sub := range c.Subscriptions() {
		if err := bus.Subscribe(sub); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// newPlatformHealth — сводка состояния платформы (модуль admin, R1.7.2):
// инциденты и окна обслуживания в схеме audit, ссылка на дашборд —
// status.dashboard_url.
func newPlatformHealth(cfg config.Config, pool *pg.Pool, clk clock.Clock) adminport.PlatformHealth {
	return adminhealth.New(adminrepo.NewHealth(pool), clk, cfg.Status.DashboardURL)
}

// newBinder — контекст организации запроса с кэшем её состояния
// (tenantctx, R0.4.2) и подтверждением адреса владельца (R0.4.3).
func newBinder(tenants tenantport.Tenant, clk clock.Clock, logger *slog.Logger) *tenantctx.Binder {
	return tenantctx.NewBinder(tenants, clk, tenantctx.DefaultTTL, logger)
}

// newPublicServer — клиентский API и BFF. Маршруты /api/v1 — все
// операции контракта (Gateway, R0.3.7): реализованные обслуживаются,
// остальные отвечают 404 (httpin.Unimplemented). Аутентификация — токен
// доступа области клиентов в заголовке Authorization (bearerAuth) либо
// сессия BFF в куке (bffSession, R0.4.2); контекст организации и её
// состояние — tenantctx; ключ Idempotency-Key изменяющих операций — в
// Redis (R0.4.3); восстановление доступа — без аутентификации (R0.4.5), с
// ограничением частоты по адресу (R0.5.3). Ограничение частоты
// клиентского API (R1.3.11) — пределы организации по тарифу, анонимных
// путей и дорогих операций на счётчиках Redis приложения; ratelimit.enabled
// = false его выключает. Отзыв сертификатов устройств организацией
// (R1.6.2) — через порт модуля выпуска; без точки входа устройств — 503.
// Журнал действий организации (R2.7.1) — через порт модуля admin.
func newPublicServer(cfg config.Config, tel *otel.Telemetry, pw httpx.ProblemWriter, a *authn.Authenticator,
	sessions *session.Manager, tenants tenantport.Tenant, binder *tenantctx.Binder, authorizer authz.Authorizer,
	identity identityport.Identity, rdb redis.UniversalClient, telemetry aggregationport.TelemetryAggregation,
	devices deviceport.DeviceRegistry, limiter *ratelimit.Limiter, runtime runtimeport.DeviceRuntime,
	monitoring monitoringport.MonitoringRules, notifications notificationport.Notifications,
	links httpin.ExportLinks, revoker httpin.CertificateRevoker, health adminport.PlatformHealth,
	activity adminport.ActivityLog) (PublicServer, error) {
	mux := http.NewServeMux()
	cookies := session.NewCookies(cfg.Session)
	bff := httpin.NewBFF(sessions, cookies, pw)
	srv := httpin.NewServer(httpin.Deps{
		Telemetry: telemetry, Tenants: tenants, Devices: devices, Runtime: runtime, Monitoring: monitoring,
		Provisioning: revoker, Notifications: notifications,
		Authz: authorizer, Sessions: sessions, Confirmer: binder, ExportLinks: links, Identity: identity,
		Activity: activity,
	})
	public := bff.Public()
	for pattern, h := range httpin.NewRecovery(identity, pw, limiter, tel.Logger).Public() {
		public[pattern] = h
	}
	// Сводка состояния платформы (R1.7.2) — без аутентификации.
	for pattern, h := range httpin.NewPlatformStatus(health, pw, tel.Logger).Public() {
		public[pattern] = h
	}
	var rateLimit httpx.Middleware
	if cfg.RateLimit.Enabled {
		rl, err := gatewayratelimit.New(gatewayratelimit.Deps{Counter: limiter, Classify: httpin.RateClass,
			Replicas: cfg.RateLimit.Replicas, Clock: clock.System{}, MeterProvider: tel.MeterProvider, Logger: tel.Logger})
		if err != nil {
			return PublicServer{}, err
		}
		rateLimit = rl.Middleware(pw)
	}
	httpin.Register(mux, srv, pw, tel.Logger, httpin.Options{
		Auth:        session.Middleware(sessions, cookies, session.Origins(cfg), authn.Middleware(a, pw, authn.RealmClient), pw),
		Tenant:      binder.Middleware(pw),
		RateLimit:   rateLimit,
		Idempotency: idem.New(idem.NewRedisStore(rdb), pw).Middleware(),
		Public:      public,
		Custom:      bff.Custom(),
		// Консоль поддержки — только на своём слушателе (T-71); выпуск и
		// ротация сертификата устройства — на точке входа устройств
		// (R1.1.2, Р-9).
		Include: func(pattern string) bool { return !httpin.IsSupport(pattern) && !httpin.IsDevice(pattern) },
	})
	if cfg.HTTP.WebDir != "" {
		// Веб-клиент — с того же источника, что API и BFF (R0.10.5): всё,
		// кроме операций /api/v1, — файлы сборки и маршруты SPA. Шаблон
		// «GET /» наименее конкретен и операций не затеняет.
		web := os.DirFS(cfg.HTTP.WebDir)
		if err := webui.Check(web); err != nil {
			return PublicServer{}, err
		}
		mux.Handle("GET /", webui.Handler(web, tel.Logger))
	}
	h, err := apiStack(mux, cfg, tel, pw)
	if err != nil {
		return PublicServer{}, err
	}
	return PublicServer{httpx.NewServer("public", cfg.HTTP.Addr, h, cfg.HTTP, tel.Logger)}, nil
}

// newSupportServer — консоль поддержки (/support/**): отдельный
// слушатель и отдельный периметр с первого релиза (T-71). Операции
// консоли — только сотруднику области alveola-platform с подтверждённым
// вторым фактором не старше 15 минут и ролью platform:support
// (staff.Middleware, R0.4.6): с токеном в заголовке либо с сессией
// консоли после входа через BFF (R1.4.1; кука __Host-support-sid, вход и
// выход — /api/v1/auth/* этого же слушателя). Страница консоли — «GET /»
// (consoleui). Изменяющие операции — с Idempotency-Key (idem.Guard,
// ключ — сотрудник и ключ клиента). Чтения и действия сотрудников, в том
// числе отклонённые попытки, — в журнал аудита (R1.4.2). Операции консоли,
// которые ещё не реализованы задачами R1.4.x, отвечают 404.
func newSupportServer(cfg config.Config, tel *otel.Telemetry, pw httpx.ProblemWriter, a *authn.Authenticator,
	clk clock.Clock, sessions ConsoleSessions, rdb redis.UniversalClient, tenants tenantport.Tenant,
	audit adminport.PlatformAdmin, binder *tenantctx.Binder, devices deviceport.DeviceRegistry,
	runtime runtimeport.DeviceRuntime) (SupportServer, error) {
	mux := http.NewServeMux()
	cookies := session.NewConsoleCookies(cfg.Session)
	bff := httpin.NewBFF(sessions.Manager, cookies, pw)
	// Блокировка организации сбрасывает кэш её состояния у клиентского API
	// этого процесса (R1.4.3).
	console := support.New(support.Deps{Tenants: tenants, Audit: audit, Devices: devices, Runtime: runtime,
		TenantCache: binder, Logger: tel.Logger})
	httpin.Register(mux, httpin.NewServer(httpin.Deps{Support: console}), pw, tel.Logger, httpin.Options{
		// Отклонённые попытки сотрудников (нет второго фактора или роли)
		// записываются в журнал аудита (R1.4.2).
		Auth: staff.Middleware(a, clk, pw, staff.WithSessions(sessions.Manager, cookies, session.ConsoleOrigins(cfg)),
			staff.WithRefusals(console.RecordRefusal)),
		// Ключ идемпотентности сотрудника — без организации (у оператора
		// её нет): сотрудник и ключ клиента.
		Idempotency: idem.New(idem.NewRedisStore(rdb), pw).Middleware(),
		Public:      bff.Public(),
		Custom:      bff.Custom(),
		Include:     httpin.IsConsole,
	})
	mux.Handle("GET /", consoleui.Handler())
	h, err := apiStack(mux, cfg, tel, pw)
	if err != nil {
		return SupportServer{}, err
	}
	return SupportServer{httpx.NewServer("support", cfg.HTTP.SupportAddr, h, cfg.HTTP, tel.Logger)}, nil
}

// newOpsServer — зонды Kubernetes, метрики Prometheus, авторизационный
// hook брокера MQTT (R0.6.1), список отзыва сертификатов устройств
// (R1.1.5) и вебхук присутствия устройств в брокере (R1.2.5). Без трассировки и журнала запросов: зонды
// приходят каждые несколько секунд, а hook — на каждую публикацию
// устройства, и заполнили бы ими Tempo и Loki.
//
// Hook — на служебном слушателе, а не на клиентском: его спрашивает
// только брокер изнутри кластера, и наружу он не публикуется.
func newOpsServer(cfg config.Config, tel *otel.Telemetry, health *httpx.Health, pw httpx.ProblemWriter,
	hook *brokerauthz.Handler, provisioning Provisioning, runtime *DeviceRuntime, status adminport.PlatformHealth) OpsServer {
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.Liveness())
	mux.Handle("GET /readyz", health.Readiness())
	mux.Handle("GET /metrics", tel.MetricsHandler())
	// Hook брокера (R0.6.1) с проверкой сертификата сессии (R1.1.6). При
	// выделенном Device Identity (R2.5.5) hook и список отзыва — на
	// служебном слушателе сервиса devices.
	if !devicesRemote(cfg) {
		mux.Handle("POST "+brokerauthz.Path, provisioning.Hook(hook, tel.Logger))
	}
	// Вебхук присутствия брокера (R1.2.5): подключение и отключение
	// клиентов — тем же путём сети, что hook. При выделенном Device Runtime
	// (R2.5.4) вебхук — на служебном слушателе сервиса.
	if runtime != nil {
		mux.Handle("POST "+brokerpresence.Path, brokerpresence.Handler(runtime.Tracker, tel.Logger))
	}
	if provisioning.CRL != nil {
		// Список отзыва сертификатов устройств (R1.1.5): его забирает брокер
		// по адресу crlDistributionPoints сертификата — с того же
		// служебного слушателя, что hook, и тем же путём сети.
		mux.Handle("GET "+crl.Path, provisioning.CRL)
	}
	if token := cfg.Status.WebhookToken.Reveal(); token != "" {
		// Вебхук Alertmanager (R1.7.2): оповещения с меткой status_page —
		// инциденты сводки состояния платформы. Источник — Alertmanager
		// пространства имён observability, тем же путём сети, что опрос
		// метрик (networkPolicy.metricsFrom).
		mux.Handle("POST "+alertmanager.Path, alertmanager.Handler(status, token, tel.Logger))
	}
	// Доступность зависимостей готовности как метрика (R1.7.3,
	// AL-REDIS-DOWN): отказ регистрации — без метрики, но не без
	// служебного слушателя.
	if err := health.Instrument(tel.MeterProvider); err != nil {
		tel.Logger.Warn("метрика доступности зависимостей не зарегистрирована", "err", err)
	}
	h := httpx.Chain(mux, httpx.Recoverer(pw, tel.Logger))
	return OpsServer{httpx.NewServer("ops", cfg.HTTP.OpsAddr, h, cfg.HTTP, tel.Logger)}
}

// newClickHouse — соединение с базой телеметрии (R0.3.4). В проверку
// готовности не входит: недоступность ClickHouse задерживает запись
// показаний (их повторяет шина), но не мешает остальному API.
func newClickHouse(ctx context.Context, cfg config.Config) (driver.Conn, func(), error) {
	return ch.New(ctx, cfg.CH)
}

// devicesRemote — модули Device Identity и Device Provisioning работают
// выделенным сервисом devices (services.devices, R2.5.5): реестр, привязка
// по коду, подписки модулей, выпуск и отзыв сертификатов, точка входа
// устройств, hook брокера, список отзыва и публикатор devices.outbox в
// этом процессе не собираются, а Gateway, Tenant, планировщик, решения о
// доступе и hook конвейера вызывают сервис. Пустое значение возвращает
// модули в процесс (откат, 13-runbook.md, 4.55).
func devicesRemote(cfg config.Config) bool { return cfg.Services.Devices != "" }

// errDevicesNeedsKafka — сервис на внутрипроцессной шине не получил бы ни
// смен статуса организаций, ни команд, а его события привязки — никто.
var errDevicesNeedsKafka = errors.New("services.devices: выделенному сервису нужна шина Kafka (bus.driver=kafka)")

// DevicesClient — клиент сервиса devices; nil в поле — модули в процессе.
// Одно соединение на процесс: его берут реестр, порт для Gateway, засев
// обхода Device Runtime и отзыв сертификатов.
type DevicesClient struct{ *deviceclient.Client }

// newDevicesClient — соединение с сервисом devices при выделенных модулях.
func newDevicesClient(cfg config.Config) (DevicesClient, func(), error) {
	if !devicesRemote(cfg) {
		return DevicesClient{}, func() {}, nil
	}
	if cfg.Bus.Driver != kafkaDriver {
		return DevicesClient{}, nil, errDevicesNeedsKafka
	}
	c, closeConn, err := deviceclient.Dial(cfg.Services.Devices, cfg.GRPC)
	if err != nil {
		return DevicesClient{}, nil, err
	}
	return DevicesClient{c}, closeConn, nil
}

// DeviceLookup — реестр устройств без привязки по коду: разрешение
// устройства для конвейера приёма и hook брокера, перечень устройств
// площадки для модуля tenant (FR-59), карточка для правил и
// принадлежность устройств для встроенной реализации решений о доступе
// (R0.5.2). Свой тип: Wire различает компоненты по типу, а полный порт
// (newDevices) зависит от модуля tenant.
type DeviceLookup struct {
	deviceport.DeviceRegistry
	// Locator — принадлежность устройства площадке (authz.Locators).
	Locator authz.ResourceLocator
}

// newDeviceRegistry — модуль device/identity (R0.3.2) без привязки по
// коду (identityassembly.Registry): здесь же регистрируется публикатор
// исходящей таблицы devices.outbox — события привязки, и записанные
// служебной подкомандой alveola device register, передаёт подписчикам
// шина этого процесса. При выделенном модуле — клиент сервиса devices.
func newDeviceRegistry(pool *pg.Pool, bus EventBus, client DevicesClient) (DeviceLookup, error) {
	if client.Client != nil {
		return DeviceLookup{DeviceRegistry: client.Client, Locator: client.Locator()}, nil
	}
	svc, err := identityassembly.Registry(pool, bus)
	if err != nil {
		return DeviceLookup{}, err
	}
	return DeviceLookup{DeviceRegistry: svc, Locator: svc.Locator()}, nil
}

// newDeviceBinding — привязка устройства по коду (R0.5.2;
// identityassembly.Binding): статус организации, предел устройств и
// площадка — из порта модуля tenant, коды — имитовставкой с ключом
// crypto.hmac_key (обязателен процессу serve), попытки — общим
// ограничителем частоты (R0.5.3), подписка device.compromised (R1.6.2).
// Отдельно от newDeviceRegistry: модуль tenant сам зависит от реестра
// устройств (перечень площадки), и один провайдер замкнул бы граф Wire в
// цикл. nil — модуль выделен в сервис devices.
func newDeviceBinding(cfg config.Config, pool *pg.Pool, bus EventBus, tenants tenantport.Tenant,
	limiter *ratelimit.Limiter, clk clock.Clock, logger *slog.Logger) (*binding.Manager, error) {
	if devicesRemote(cfg) {
		return nil, nil //nolint:nilnil // nil — модуль не в этом процессе
	}
	return identityassembly.Binding(cfg, pool, bus, tenants, limiter, clk, logger)
}

// newBoundDevices — привязанные устройства для засева индекса обхода
// Device Runtime (R2.5.5, И-8 у владельца схемы devices): модуль в
// процессе или клиент сервиса devices.
func newBoundDevices(pool *pg.Pool, client DevicesClient) deviceport.BoundDevices {
	if client.Client != nil {
		return client.Client
	}
	return identityassembly.Bound(pool)
}

// runtimeOutbox — исходящая таблица модуля device/runtime
// (0050501_runtime_outbox.sql).
const runtimeOutbox = runtimeassembly.Outbox

// runtimeRemote — модуль Device Runtime работает выделенным сервисом
// device-runtime (services.device_runtime, R2.5.4): признаки живости,
// обход индекса присутствия, команды, вебхук присутствия брокера и
// публикатор runtime.outbox в этом процессе не собираются, а Gateway и
// планировщик вызывают сервис. Пустое значение возвращает модуль в процесс.
func runtimeRemote(cfg config.Config) bool { return cfg.Services.DeviceRuntime != "" }

// errRuntimeNeedsKafka — сервис на внутрипроцессной шине не получил бы ни
// привязок, ни отзывов сертификатов.
var errRuntimeNeedsKafka = errors.New("services.device_runtime: выделенному сервису нужна шина Kafka (bus.driver=kafka)")

// newRuntimeStore — хранилище состояний связи и индекс обхода в Redis
// (R0.5.5).
func newRuntimeStore(rdb redis.UniversalClient) *runtimecache.RedisStatusStore {
	return runtimeassembly.Store(rdb)
}

// DeviceRuntime — фоновые циклы модуля device/runtime
// (runtimeassembly.Loops); nil — модуль выделен в сервис (R2.5.4), Run с
// nil сразу возвращается.
type DeviceRuntime = runtimeassembly.Loops

// newDeviceRuntime собирает циклы Device Runtime (runtimeassembly.NewLoops):
// признаки живости, обход индекса присутствия с координатором шардов
// (R2.5.4), подписки на привязки и отзывы сертификатов. nil — модуль
// выделен в сервис.
func newDeviceRuntime(cfg config.Config, pool *pg.Pool, bus EventBus, rdb redis.UniversalClient,
	store *runtimecache.RedisStatusStore, cmds *commands.Service, bound deviceport.BoundDevices, clk clock.Clock,
	tel *otel.Telemetry) (*DeviceRuntime, error) {
	if runtimeRemote(cfg) {
		return nil, nil //nolint:nilnil // nil — модуль не в этом процессе
	}
	return runtimeassembly.NewLoops(runtimeassembly.Deps{Config: cfg, Pool: pool, Bus: bus, Redis: rdb, Store: store,
		Commands: cmds, Bound: bound, Clock: clk, Telemetry: tel, ClientID: "alveola/" + version})
}

// newRuntimeCommands — команды устройствам модуля device/runtime (R1.2.3;
// runtimeassembly.Commands). nil — модуль выделен в сервис.
func newRuntimeCommands(cfg config.Config, pool *pg.Pool, bus EventBus, store *runtimecache.RedisStatusStore,
	rdb redis.UniversalClient, devices deviceport.DeviceRegistry, clk clock.Clock, logger *slog.Logger) (*commands.Service, error) {
	if runtimeRemote(cfg) {
		return nil, nil //nolint:nilnil // nil — модуль не в этом процессе
	}
	return runtimeassembly.Commands(cfg, pool, bus, store, rdb, devices, clk, logger)
}

// newDeviceCommands — подписчик device.command.changed модуля
// device/identity (R1.2.3): запрошенный и подтверждённый интервал в
// карточке устройства. Подписка регистрируется до запуска шины; nil —
// модуль выделен в сервис devices (R2.5.5).
func newDeviceCommands(cfg config.Config, pool *pg.Pool, bus EventBus) (*devicebus.Commands, error) {
	if devicesRemote(cfg) {
		return nil, nil //nolint:nilnil // nil — модуль не в этом процессе
	}
	return identityassembly.Commands(pool, bus)
}

// newDeviceRuntimePort — порт Device Runtime для Gateway и планировщика:
// состояние связи устройств (R0.5.5) и команды (R1.2.3). При выделенном
// модуле — клиент сервиса device-runtime (R2.5.4).
func newDeviceRuntimePort(cfg config.Config, store *runtimecache.RedisStatusStore,
	cmds *commands.Service) (runtimeport.DeviceRuntime, func(), error) {
	if runtimeRemote(cfg) {
		if cfg.Bus.Driver != kafkaDriver {
			return nil, nil, errRuntimeNeedsKafka
		}
		return runtimeclient.Dial(cfg.Services.DeviceRuntime, cfg.GRPC)
	}
	return runtimeassembly.Port(store, cmds), func() {}, nil
}

// newRateLimiter — общий ограничитель частоты на Redis (R0.5.3;
// 13a-technology-stack.md, раздел 11.3): попытки привязки устройства и
// восстановление доступа.
func newRateLimiter(rdb redis.UniversalClient, clk clock.Clock) *ratelimit.Limiter {
	return ratelimit.New(rdb, clk)
}

// newDevices — порт модуля device/identity для Gateway (R0.5.2):
// привязка по коду, карточка и перечень устройств; поиск по серийному
// номеру для консоли поддержки (R1.4.4) — реестр, сертификат (порт Device
// Provisioning; выпуск выключен — без сертификата), организация и отказы
// обработки из очереди неразобранных (роль alveola_dlq_reader). При
// выделенном модуле — клиент сервиса devices (R2.5.5).
func newDevices(pool *pg.Pool, b *binding.Manager, tenants tenantport.Tenant, provisioning Provisioning,
	dlq *msgbus.FailedMessages, client DevicesClient, clk clock.Clock) deviceport.DeviceRegistry {
	if client.Client != nil {
		return client.Client
	}
	var certs devicediagnostics.Certificates
	if provisioning.Port != nil {
		certs = provisioning.Port
	}
	return identityassembly.Devices(pool, b, tenants, certs, dlq, clk)
}

// newCertificateRevoker — отзыв сертификата по запросу организации для
// Gateway (R1.6.2): модуль выпуска в процессе либо сервис devices
// (R2.5.5); nil — точка входа устройств выключена.
func newCertificateRevoker(provisioning Provisioning, client DevicesClient) httpin.CertificateRevoker {
	if client.Client != nil {
		return client.NewProvisioning()
	}
	if provisioning.Port == nil {
		return nil
	}
	return provisioning.Port
}

// ingestionOutbox — исходящая таблица конвейера приёма
// (0030401_ingestion_outbox.sql).
const ingestionOutbox = ingestionassembly.Outbox

// ingestionRemote — конвейер приёма работает выделенным сервисом
// telemetry-ingestion (services.telemetry_ingestion, R2.5.3): его
// подписки, публикатор ingestion.outbox и источник показаний в этом
// процессе не собираются. Авторизационный hook брокера остаётся здесь до
// R2.5.5 и решает по той же проверке с общим кэшем в Redis.
func ingestionRemote(cfg config.Config) bool { return cfg.Services.TelemetryIngestion }

// errIngestionNeedsKafka — сервис на внутрипроцессной шине не получил бы
// ни одного показания.
var errIngestionNeedsKafka = errors.New("services.telemetry_ingestion: выделенному сервису нужна шина Kafka (bus.driver=kafka)")

// IngestionCache — кэш разрешения проверки и его процессный уровень
// (assembly.Cache).
type IngestionCache struct {
	Cache validate.Cache
	Local *ingestioncache.Local
}

// newIngestionCache — два уровня на шине Kafka, пока конвейер здесь
// (R2.5.3, G4-22); при выделенном конвейере — только Redis: процессный
// уровень монолита некому сбрасывать.
func newIngestionCache(cfg config.Config, shared *ingestioncache.Resolutions) (IngestionCache, error) {
	if ingestionRemote(cfg) {
		if cfg.Bus.Driver != kafkaDriver {
			return IngestionCache{}, errIngestionNeedsKafka
		}
		return IngestionCache{Cache: shared}, nil
	}
	c, local := ingestionassembly.Cache(cfg, shared)
	return IngestionCache{Cache: c, Local: local}, nil
}

// newIngestionValidator — проверка принадлежности устройства через порт
// Device Identity (R0.3.4): одна на конвейер приёма и авторизационный
// hook брокера (R0.6.1), чтобы оба решали по одному разрешению. Кэш
// разрешения — Redis с номером привязки (R0.6.3) и, на шине Kafka,
// процессный уровень (R2.5.3); их инвалидацию регистрирует newIngestion.
func newIngestionValidator(devices DeviceLookup, c IngestionCache,
	tel *otel.Telemetry) (*validate.Validator, error) {
	return ingestionassembly.Validator(devices, c.Cache, tel)
}

// newResolutionCache — кэш разрешения устройства конвейера приёма в Redis
// (R0.6.3; 13a, раздел 11.5).
func newResolutionCache(rdb redis.UniversalClient) *ingestioncache.Resolutions {
	return ingestioncache.NewResolutions(rdb)
}

// newBrokerAuthz — авторизационный hook брокера (R0.6.1): запрет
// публикации показаний непривязанным устройствам и устройствам
// приостановленных организаций на брокере (06-data-contracts.md, раздел
// 3.8).
func newBrokerAuthz(v *validate.Validator, tel *otel.Telemetry) (*brokerauthz.Handler, error) {
	return brokerauthz.New(v, tel.MeterProvider, tel.Logger)
}

// newIngestion собирает конвейер приёма телеметрии (R0.3.4;
// ingestionassembly.Streams): источник показаний → проверка
// принадлежности → индекс → публикация telemetry.validated через
// ingestion.outbox; приёмник ClickHouse и сброс кэша разрешения —
// подписчики шины. nil — конвейер работает выделенным сервисом (R2.5.3).
func newIngestion(cfg config.Config, pool *pg.Pool, bus EventBus, chConn driver.Conn, v *validate.Validator,
	shared *ingestioncache.Resolutions, c IngestionCache, rdb redis.UniversalClient, clk clock.Clock,
	tel *otel.Telemetry) (*ingestionbus.RawConsumer, error) {
	if ingestionRemote(cfg) {
		return nil, nil //nolint:nilnil // nil — конвейер не в этом процессе
	}
	return ingestionassembly.Streams(ingestionassembly.Deps{Config: cfg, Pool: pool, Bus: bus, CH: chConn,
		Validator: v, Shared: shared, Local: c.Local, Redis: rdb, Clock: clk, Telemetry: tel,
		ClientID: "alveola/" + version})
}

// rulesOutbox — исходящая таблица модуля monitoring (0030501_rules_schema.sql).
const rulesOutbox = monitoringassembly.Outbox

// MonitoringJobs — очередь заданий модуля monitoring (схема rules,
// R0.7.4): напоминания по неподтверждённым тревогам. nil — модуль выделен
// в сервис (R2.5.4): Run сразу возвращается.
type MonitoringJobs struct{ *jobs.Client }

// Run выполняет очередь до отмены ctx.
func (q *MonitoringJobs) Run(ctx context.Context) error {
	if q == nil {
		return nil
	}
	return q.Client.Run(ctx)
}

// newMonitoringJobs — очередь заданий модуля monitoring в схеме rules
// (решение Р-3, R0.7.4; monitoringassembly.NewJobs). nil — модуль выделен
// в сервис.
func newMonitoringJobs(cfg config.Config, pool *pg.Pool, logger *slog.Logger) (*MonitoringJobs, error) {
	if monitoringRemote(cfg) {
		return nil, nil //nolint:nilnil // nil — модуль не в этом процессе
	}
	c, err := monitoringassembly.NewJobs(pool, logger)
	if err != nil {
		return nil, err
	}
	return &MonitoringJobs{c}, nil
}

// newAlertLifecycle — оценка показаний и жизненный цикл тревог модуля
// Monitoring & Rules (R0.3.5, R0.7.3; monitoringassembly.Alerts). nil —
// модуль выделен в сервис.
func newAlertLifecycle(pool *pg.Pool, bus EventBus, q *MonitoringJobs, clk clock.Clock) (*monitoringalerts.Service, error) {
	if q == nil {
		return nil, nil //nolint:nilnil // nil — модуль не в этом процессе
	}
	return monitoringassembly.Alerts(pool, bus, q.Client, clk)
}

// newMonitoring — подписки модуля Monitoring & Rules (R0.3.5;
// monitoringassembly.Consumers): оценка telemetry.validated, тревоги
// потери связи, проекция площадки устройства. Регистрируются до запуска
// шины (App.Run). nil — модуль выделен в сервис.
func newMonitoring(alerts *monitoringalerts.Service, bus EventBus, clk clock.Clock,
	tel *otel.Telemetry) (*monitoringbus.Consumers, error) {
	if alerts == nil {
		return nil, nil //nolint:nilnil // nil — модуль не в этом процессе
	}
	return monitoringassembly.Consumers(alerts, bus, clk, tel)
}

// notificationsRemote — модуль Notifications работает выделенным сервисом
// (services.notifications, R2.5.1): его подписки, очередь доставки и
// отправители в этом процессе не собираются и не запускаются (R2.5.2), а
// Gateway и планировщик вызывают сервис. Пустое значение возвращает модуль
// в процесс: так работают dev и окружения до первого выката сервиса, и так
// выглядит откат (13-runbook.md, 4.52).
func notificationsRemote(cfg config.Config) bool { return cfg.Services.Notifications != "" }

// errNotificationsNeedKafka — сервис на внутрипроцессной шине не получил бы
// ни одного события, и оповещения молча пропали бы.
var errNotificationsNeedKafka = errors.New("services.notifications: выделенному сервису нужна шина Kafka (bus.driver=kafka)")

// NotificationJobs — очередь доставки модуля Notifications (assembly.Jobs).
type NotificationJobs = notificationassembly.Jobs

// newNotificationJobs — очередь доставки в процессе; nil при выделенном
// сервисе: очередь схемы notifications обрабатывает он.
func newNotificationJobs(cfg config.Config, pool *pg.Pool, logger *slog.Logger) (*NotificationJobs, func(), error) {
	if notificationsRemote(cfg) {
		return nil, func() {}, nil
	}
	return notificationassembly.NewJobs(cfg, "alveola", pool, logger)
}

// newEmail — канал электронной почты модуля; nil при выделенном сервисе.
func newEmail(cfg config.Config, clk clock.Clock) (*notificationemail.Adapter, error) {
	if notificationsRemote(cfg) {
		return nil, nil //nolint:nilnil // nil — модуль не в этом процессе
	}
	return notificationassembly.NewEmail(cfg, clk)
}

// newNotificationAssembly — зависимости потоков модуля Notifications.
func newNotificationAssembly(pool *pg.Pool, bus EventBus, q *NotificationJobs, sender *notificationemail.Adapter,
	push *notificationpush.Providers, ch *notificationchannels.Manager, prefs *notificationpreferences.Service,
	tenants tenantport.Tenant, az authz.Authorizer, cipher *crypto.Cipher, clk clock.Clock,
	tel *otel.Telemetry) notificationassembly.Deps {
	return notificationassembly.Deps{Pool: pool, Bus: bus, Jobs: q, Email: sender, Push: push, Channels: ch,
		Preferences: prefs, Tenants: tenants, Access: az, Cipher: cipher, Clock: clk, Telemetry: tel}
}

// newNotifications — доставка оповещений о тревогах (assembly.Delivery).
func newNotifications(cfg config.Config, d notificationassembly.Deps) (*notificationbus.Consumer, error) {
	if notificationsRemote(cfg) {
		return nil, nil //nolint:nilnil // nil — модуль не в этом процессе
	}
	return notificationassembly.Delivery(d)
}

// newNotificationSystem — системные письма (assembly.System).
func newNotificationSystem(cfg config.Config, d notificationassembly.Deps) (*notificationbus.System, error) {
	if notificationsRemote(cfg) {
		return nil, nil //nolint:nilnil // nil — модуль не в этом процессе
	}
	return notificationassembly.System(d)
}

// newTenantKeys — ключи организаций (keystore.TenantKeys).
func newTenantKeys(cfg config.Config, pool *pg.Pool, vault *baokeys.Store) (*crypto.TenantKeys, error) {
	return keystore.TenantKeys(cfg, pool, vault)
}

// newKeyVault — ключи организаций в OpenBao (keystore.Vault).
func newKeyVault(cfg config.Config, pool *pg.Pool) (*baokeys.Store, error) {
	return keystore.Vault(cfg, pool)
}

// newContactChannels — контактные каналы модуля Notifications (R0.8.1):
// адреса — шифротекстом ключом организации, поиск дубликатов — по
// имитовставке с ключом crypto.hmac_key, коды подтверждения — в Redis,
// попытки — ограничителем частоты. Адрес учётной записи участника — из
// порта модуля tenant. Провайдеры канала, добавляемого пользователем, —
// подключённые провайдеры push (PushProviders: Web Push — R0.8.6,
// RuStore Push и FCM — R2.7.3); добавление push — по настройке push
// организации (R2.7.3, EN-R2.7c).
func newContactChannels(cfg config.Config, pool *pg.Pool, keys *crypto.TenantKeys, rdb redis.UniversalClient,
	limiter *ratelimit.Limiter, tenants tenantport.Tenant, push *notificationpush.Providers,
	clk clock.Clock) (*notificationchannels.Manager, error) {
	if notificationsRemote(cfg) {
		return nil, nil //nolint:nilnil // nil — модуль не в этом процессе
	}
	mac, err := crypto.MACFromConfig(cfg.Crypto)
	if err != nil {
		return nil, err
	}
	return notificationchannels.New(notificationchannels.Deps{
		Pool: pool, Repo: notificationrepo.NewChannels(), Keys: keys, MAC: mac,
		Codes: notificationcache.NewCodes(rdb), Attempts: limiter, Members: tenants, Providers: push.ChannelProviders(),
		VAPIDPublicKey: cfg.WebPush.VAPIDPublicKey, Clock: clk, Preferences: notificationrepo.NewPreferences(), Policies: notificationrepo.NewPolicies(),
	}), nil
}

// newNotificationPreferences — предпочтения оповещений модуля
// Notifications (R1.6.4): операции предпочтений порта и отбор каналов
// адресатов тревоги по предпочтениям и окну «Не беспокоить».
func newNotificationPreferences(pool *pg.Pool, clk clock.Clock) *notificationpreferences.Service {
	return notificationpreferences.New(pool, notificationrepo.NewPreferences(), notificationrepo.NewChannels(), clk)
}

// newPushProviders — подключённые провайдеры push модуля Notifications
// (notificationpush.Providers).
func newPushProviders(cfg config.Config) (*notificationpush.Providers, error) {
	return notificationpush.NewProviders(cfg)
}

// newNotificationPort — входящий порт модуля Notifications для Gateway и
// планировщика: контактные каналы (R0.8.1), журнал доставки (R0.8.5) и
// предпочтения (R1.6.4). При заданном services.notifications — клиент
// выделенного сервиса (R2.5.1): вызывающие не меняются, порт зеркалит
// .proto. Готовность монолита от сервиса не зависит: без него отвечают
// 503 только его операции, каскада нет.
func newNotificationPort(cfg config.Config, pool *pg.Pool, ch *notificationchannels.Manager,
	prefs *notificationpreferences.Service) (notificationport.Notifications, func(), error) {
	if notificationsRemote(cfg) {
		if cfg.Bus.Driver != kafkaDriver {
			return nil, nil, errNotificationsNeedKafka
		}
		client, closeConn, err := notificationgrpc.Dial(cfg.Services.Notifications, cfg.GRPC)
		if err != nil {
			return nil, nil, err
		}
		return client, closeConn, nil
	}
	return notificationapp.New(ch, notificationdeliverylog.New(pool, notificationrepo.New()), prefs), func() {}, nil
}

// newGRPCServer — слушатель gRPC монолита (grpc.addr, R2.5.1): контракты
// модулей, оставшихся здесь, для выделенных сервисов. Без grpc.addr
// выключен.
//
// R2.5.3: реестр устройств (разрešение — без x-tenant-id, организацию
// здесь и ищут) и тревоги — для сервисов телеметрии. R2.5.4: карточка
// устройства — для сервисов monitoring и device-runtime; контракт
// Monitoring — только пока модуль в процессе (иначе его обслуживает
// сервис, а монолит лишь клиент).
func newGRPCServer(cfg config.Config, tenants tenantport.Tenant, devices deviceport.DeviceRegistry,
	bound deviceport.BoundDevices, rules monitoringport.MonitoringRules, logger *slog.Logger) GRPCServer {
	s := grpcx.NewServer(cfg.GRPC, logger, grpcx.WithoutTenant(devicegrpc.SystemMethods...))
	tenantgrpc.New(tenants).Register(s.Registrar())
	if !devicesRemote(cfg) {
		devicegrpc.New(devices, bound).Register(s.Registrar())
	}
	if !monitoringRemote(cfg) {
		monitoringgrpc.New(rules).Register(s.Registrar())
	}
	return GRPCServer{s}
}

// newNotificationMembers — каналы участников (assembly.Members).
func newNotificationMembers(cfg config.Config, d notificationassembly.Deps) (*notificationbus.Members, error) {
	if notificationsRemote(cfg) {
		return nil, nil //nolint:nilnil // nil — модуль не в этом процессе
	}
	return notificationassembly.Members(d)
}
