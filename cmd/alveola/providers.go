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
	devicebus "alveola/internal/device/identity/adapter/bus"
	devicerepo "alveola/internal/device/identity/adapter/repo"
	deviceapp "alveola/internal/device/identity/app"
	"alveola/internal/device/identity/app/binding"
	"alveola/internal/device/identity/app/claim"
	devicediagnostics "alveola/internal/device/identity/app/diagnostics"
	"alveola/internal/device/identity/app/interval"
	"alveola/internal/device/identity/app/tenantstatus"
	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/device/provisioning/adapter/crl"
	runtimebroker "alveola/internal/device/runtime/adapter/broker"
	"alveola/internal/device/runtime/adapter/brokerpresence"
	runtimebus "alveola/internal/device/runtime/adapter/bus"
	runtimecache "alveola/internal/device/runtime/adapter/cache"
	"alveola/internal/device/runtime/adapter/heartbeats"
	runtimemqtt "alveola/internal/device/runtime/adapter/mqtt"
	runtimerepo "alveola/internal/device/runtime/adapter/repo"
	runtimeapp "alveola/internal/device/runtime/app"
	"alveola/internal/device/runtime/app/commands"
	"alveola/internal/device/runtime/app/liveness"
	runtimestatus "alveola/internal/device/runtime/app/status"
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
	monitoringbus "alveola/internal/monitoring/adapter/bus"
	monitoringjobs "alveola/internal/monitoring/adapter/jobs"
	monitoringrepo "alveola/internal/monitoring/adapter/repo"
	monitoringapp "alveola/internal/monitoring/app"
	"alveola/internal/monitoring/app/alertquery"
	monitoringalerts "alveola/internal/monitoring/app/alerts"
	monitoringrepeat "alveola/internal/monitoring/app/repeat"
	monitoringrules "alveola/internal/monitoring/app/rules"
	monitoringport "alveola/internal/monitoring/port"
	notificationbus "alveola/internal/notification/adapter/bus"
	notificationcache "alveola/internal/notification/adapter/cache"
	notificationemail "alveola/internal/notification/adapter/email"
	notificationjobs "alveola/internal/notification/adapter/jobs"
	notificationpush "alveola/internal/notification/adapter/push"
	notificationrepo "alveola/internal/notification/adapter/repo"
	notificationapp "alveola/internal/notification/app"
	notificationchannels "alveola/internal/notification/app/channels"
	notificationdelivery "alveola/internal/notification/app/delivery"
	notificationdeliverylog "alveola/internal/notification/app/deliverylog"
	notificationpreferences "alveola/internal/notification/app/preferences"
	notificationrecipients "alveola/internal/notification/app/recipients"
	notificationsystem "alveola/internal/notification/app/system"
	notificationdomain "alveola/internal/notification/domain"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/platform/ch"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/baokeys"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/flags"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/kafka"
	"alveola/internal/platform/openbao"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/ratelimit"
	schedulerbus "alveola/internal/scheduler/adapter/bus"
	schedulerretention "alveola/internal/scheduler/app/retention"
	"alveola/internal/telemetry/aggregation/adapter/chquery"
	aggregationapp "alveola/internal/telemetry/aggregation/app"
	aggregationhistory "alveola/internal/telemetry/aggregation/app/history"
	aggregationlatest "alveola/internal/telemetry/aggregation/app/latest"
	aggregationlifecycle "alveola/internal/telemetry/aggregation/app/lifecycle"
	aggregationport "alveola/internal/telemetry/aggregation/port"
	"alveola/internal/telemetry/ingestion/adapter/brokerauthz"
	ingestionbus "alveola/internal/telemetry/ingestion/adapter/bus"
	ingestioncache "alveola/internal/telemetry/ingestion/adapter/cache"
	"alveola/internal/telemetry/ingestion/adapter/chsink"
	ingestionmqtt "alveola/internal/telemetry/ingestion/adapter/mqtt"
	"alveola/internal/telemetry/ingestion/adapter/rawkafka"
	"alveola/internal/telemetry/ingestion/app/pipeline"
	"alveola/internal/telemetry/ingestion/app/validate"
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
func newTelemetryAggregation(conn driver.Conn, tenants tenantport.Tenant, devices deviceport.DeviceRegistry,
	alerts monitoringport.MonitoringRules, clk clock.Clock) aggregationport.TelemetryAggregation {
	reader := chquery.New(conn)
	return aggregationapp.New(aggregationlatest.New(reader, devices, alerts, clk), aggregationhistory.New(reader, tenants, clk),
		aggregationlifecycle.New(reader, reader))
}

// newMonitoringRules — порт модуля monitoring: правила (R0.7.1; предел
// правил на устройство — из порта модуля tenant, принадлежность
// устройства — из реестра устройств, закрытие тревог удалённого правила —
// жизненный цикл тревог, R0.7.3), чтение тревог (R0.6.7, R0.7.2) и
// подтверждение (R0.7.5). Создание правила, переведшее занятое на
// устройстве через порог предупреждения, пишет usage.threshold.reached в
// rules.outbox (R1.6.5).
func newMonitoringRules(pool *pg.Pool, bus EventBus, tenants tenantport.Tenant, devices *deviceapp.Service,
	alerts *monitoringalerts.Service, clk clock.Clock) (monitoringport.MonitoringRules, error) {
	repo := monitoringrepo.New()
	events, err := bus.Publisher(rulesOutbox)
	if err != nil {
		return nil, err
	}
	rules := monitoringrules.New(pool, repo, devices, tenants, alerts, clk)
	rules.SetEvents(events)
	return monitoringapp.New(rules, alertquery.New(pool, repo), alerts), nil
}

// newRuleRegistry — модуль monitoring без порта пределов и реестра
// устройств: подсчёт правил для отчёта об использовании модуля tenant
// (R0.7.1). Отдельно от newMonitoringRules: правила зависят от модуля
// tenant (предел), а модуль tenant — от числа правил, и один провайдер
// замкнул бы граф Wire в цикл (как newDeviceRegistry и newDeviceBinding).
func newRuleRegistry(pool *pg.Pool, clk clock.Clock) *monitoringapp.Service {
	repo := monitoringrepo.New()
	return monitoringapp.New(monitoringrules.New(pool, repo, nil, nil, nil, clk), alertquery.New(pool, repo), nil)
}

// newRedis — клиент Redis: серверные сессии BFF (R0.4.2), далее ключи
// идемпотентности. Входит в проверку готовности: без хранилища сессий
// веб-клиент не обслуживается.
func newRedis(cfg config.Config, health *httpx.Health) (redis.UniversalClient, func()) {
	c := redisClient(cfg.Redis)
	health.AddCheck("redis", func(ctx context.Context) error { return c.Ping(ctx).Err() })
	return c, func() { _ = c.Close() } //nolint:errcheck // закрытие при остановке процесса
}

// redisClient — клиент одного узла либо, при заданном redis.master_name,
// клиент Sentinel (R2.1.4; 13a-technology-stack.md, раздел 11.5): адрес
// главной реплики — у Sentinel, после переключения клиент
// переподключается к новой главной. Пароль Sentinel — тот же, что у
// узлов Redis. Чтение с ведомых не включается: сессии и коды
// подтверждения читаются сразу после записи, а репликация асинхронная.
func redisClient(cfg config.Redis) redis.UniversalClient {
	if cfg.MasterName != "" {
		return redis.NewFailoverClient(&redis.FailoverOptions{
			MasterName: cfg.MasterName, SentinelAddrs: cfg.SentinelAddrs,
			SentinelPassword: cfg.Password.Reveal(), Password: cfg.Password.Reveal(), DB: cfg.DB,
		})
	}
	return redis.NewClient(&redis.Options{Addr: cfg.Addr, Password: cfg.Password.Reveal(), DB: cfg.DB})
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
	devices *deviceapp.Service, rules *monitoringapp.Service, clk clock.Clock, logger *slog.Logger) (*tenantapp.Service, error) {
	events, err := bus.Publisher(tenantsOutbox)
	if err != nil {
		return nil, err
	}
	mac, err := crypto.MACFromConfig(cfg.Crypto)
	if err != nil {
		return nil, err
	}
	emails := crypto.NewField(keys, mac, tenantdomain.AccountEmailField)
	return newTenantService(pool, events, cipher, emails, devices, rules, clk, logger)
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
// (devices.tenant_status, И-4). Подписка регистрируется до запуска шины.
func newDeviceTenantStatus(pool *pg.Pool, bus EventBus) (*devicebus.TenantStatus, error) {
	c := devicebus.NewTenantStatus(tenantstatus.New(pool, devicerepo.NewDeviceRepo()))
	if err := bus.Subscribe(c.Subscription()); err != nil {
		return nil, err
	}
	return c, nil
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
func newAuthorizer(cfg config.Config, svc *tenantapp.Service, devices *deviceapp.Service, cache *gatewaycache.RedisCache,
	tel *otel.Telemetry) (authz.Authorizer, error) {
	if cfg.Authz.Engine != "permify" {
		return authz.NewEmbedded(svc.RoleSource(), authz.Locators{Device: devices.Locator(), Site: svc.SiteLocator()}), nil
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

// errNoSubjectLookup — реализация порта авторизации без обратного запроса:
// отбор получателей по области действия невозможен (дефект сборки).
var errNoSubjectLookup = errors.New("authz: реализация порта не поддерживает обратный запрос субъектов")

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
	links httpin.ExportLinks, prov Provisioning, health adminport.PlatformHealth,
	activity adminport.ActivityLog, push *PushProviders) (PublicServer, error) {
	mux := http.NewServeMux()
	cookies := session.NewCookies(cfg.Session)
	bff := httpin.NewBFF(sessions, cookies, pw)
	srv := httpin.NewServer(httpin.Deps{
		Telemetry: telemetry, Tenants: tenants, Devices: devices, Runtime: runtime, Monitoring: monitoring,
		Provisioning: prov.Port, Notifications: notifications, WebPushPublicKey: cfg.WebPush.VAPIDPublicKey,
		PushProviders: push.List(),
		Authz:         authorizer, Sessions: sessions, Confirmer: binder, ExportLinks: links, Identity: identity,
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
	// Hook брокера (R0.6.1) с проверкой сертификата сессии (R1.1.6).
	mux.Handle("POST "+brokerauthz.Path, provisioning.Hook(hook, tel.Logger))
	// Вебхук присутствия брокера (R1.2.5): подключение и отключение
	// клиентов — тем же путём сети, что hook.
	mux.Handle("POST "+brokerpresence.Path, brokerpresence.Handler(runtime.Tracker, tel.Logger))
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

// newDeviceRegistry — модуль device/identity (R0.3.2) без привязки по
// коду: разрешение устройства для конвейера приёма, число устройств для
// отчёта об использовании модуля tenant (R0.4.12), принадлежность
// устройств для решений о доступе (R0.5.2). Здесь же регистрируется
// публикатор исходящей таблицы devices.outbox: события привязки — и
// записанные служебной подкомандой alveola device register — передаёт
// подписчикам шина этого процесса.
func newDeviceRegistry(pool *pg.Pool, bus EventBus) (*deviceapp.Service, error) {
	if _, err := bus.Publisher(devicesOutbox); err != nil {
		return nil, err
	}
	return deviceapp.New(pool, devicerepo.NewDeviceRepo(), nil), nil
}

// newDeviceBinding — привязка устройства по коду (R0.5.2): статус
// организации и предел устройств — из порта модуля tenant, событие BOUND
// — в devices.outbox, коды — имитовставкой с ключом crypto.hmac_key
// (обязателен процессу serve). Отдельно от newDeviceRegistry: модуль
// tenant сам зависит от реестра устройств (отчёт об использовании), и
// один провайдер замкнул бы граф Wire в цикл.
//
// Неуспешные попытки ограничиваются по устройству (счётчик в
// devices.device_claims) и по пользователю, организации и адресу
// (счётчики Redis общего ограничителя частоты, R0.5.3). Здесь же —
// подписка device.compromised: блокировка устройства, сертификат которого
// отозван как скомпрометированный (R1.6.2).
func newDeviceBinding(cfg config.Config, pool *pg.Pool, bus EventBus, tenants tenantport.Tenant,
	limiter *ratelimit.Limiter, clk clock.Clock, logger *slog.Logger) (*binding.Manager, error) {
	mac, err := crypto.MACFromConfig(cfg.Crypto)
	if err != nil {
		return nil, err
	}
	events, err := bus.Publisher(devicesOutbox)
	if err != nil {
		return nil, err
	}
	// Отношения движка авторизации (R1.3.2) — в ту же таблицу; публикует их
	// не шина, а отдельный процесс alveola outbox-publisher device.
	relations, err := relation.NewWriter(devicesOutbox, clk)
	if err != nil {
		return nil, err
	}
	repo := devicerepo.NewDeviceRepo()
	attempts := claim.New(pool, repo, limiter, clk, logger)
	m := binding.New(pool, repo, tenants, events, relations, mac, attempts, clk)
	// Отзыв сертификата с причиной COMPROMISED блокирует устройство
	// (R1.6.2, T-18c).
	if err := bus.Subscribe(devicebus.NewCompromised(m).Subscription()); err != nil {
		return nil, err
	}
	return m, nil
}

// runtimeOutbox — исходящая таблица модуля device/runtime
// (0050501_runtime_outbox.sql).
const runtimeOutbox = outbox.Table("runtime")

// newRuntimeStore — хранилище состояний связи и индекс обхода в Redis
// (R0.5.5).
func newRuntimeStore(rdb redis.UniversalClient) *runtimecache.RedisStatusStore {
	return runtimecache.New(rdb)
}

// newDeviceRuntime собирает Device Runtime (R0.5.5): подписчик признаков
// живости MQTT → индекс присутствия в Redis; обход индекса раз в 5 с с
// засевом из реестра (И-8); device.status.changed — через runtime.outbox;
// подписки на device.binding.changed и device.certificate.revoked
// (R1.6.2) регистрируются в шине до её запуска; задержка обнаружения
// потери связи — гистограмма (R1.7.3).
func newDeviceRuntime(cfg config.Config, pool *pg.Pool, bus EventBus, store *runtimecache.RedisStatusStore,
	cmds *commands.Service, clk clock.Clock, tel *otel.Telemetry) (*DeviceRuntime, error) {
	logger := tel.Logger
	events, err := bus.Publisher(runtimeOutbox)
	if err != nil {
		return nil, err
	}
	producer := runtimebus.NewStatusChangeProducer(pool, events)
	tracker := liveness.NewTracker(store, producer, clk, logger)
	// Команды устройствам (R1.2.3): доставка по признаку живости и при
	// возврате на связь.
	tracker.SetCommands(cmds)
	if err := bus.Subscribe(runtimebus.NewBindings(tracker).Subscription()); err != nil {
		return nil, err
	}
	// Отзыв сертификата без отвязки (R1.6.2): OFFLINE с причиной
	// CERTIFICATE_REVOKED.
	if err := bus.Subscribe(runtimebus.NewRevocations(tracker).Subscription()); err != nil {
		return nil, err
	}
	heartbeats, err := newHeartbeats(cfg, tracker, clk, logger)
	if err != nil {
		return nil, err
	}
	acks, err := runtimemqtt.NewAcks(cfg.MQTT, cmds, runtimemqtt.Options{
		InstanceID: cfg.App.InstanceID, Clock: clk, Logger: logger,
	})
	if err != nil {
		return nil, err
	}
	// Задержка обнаружения потери связи (R1.7.3, AL-OFFLINE-DETECT).
	sweeper, err := liveness.NewSweeper(store, producer, pool, runtimerepo.BoundDevices{}, clk, logger).
		WithMetrics(tel.MeterProvider)
	if err != nil {
		return nil, err
	}
	sweeper.OnSeed(cmds.RestoreMarks)
	return &DeviceRuntime{Heartbeats: heartbeats, Acks: acks, Sweeper: sweeper, Tracker: tracker}, nil
}

// newRuntimeCommands — команды устройствам модуля device/runtime (R1.2.3):
// runtime.device_commands, события device.command.changed в
// runtime.outbox, доставка через HTTP API брокера (ключ — тот же, что у
// отзыва сертификатов, provisioning.broker_api_*; без него команды
// принимаются и ждут), отметки недоставленных — в Redis.
func newRuntimeCommands(cfg config.Config, pool *pg.Pool, bus EventBus, store *runtimecache.RedisStatusStore,
	rdb redis.UniversalClient, devices deviceport.DeviceRegistry, clk clock.Clock, logger *slog.Logger) (*commands.Service, error) {
	events, err := bus.Publisher(runtimeOutbox)
	if err != nil {
		return nil, err
	}
	d := commands.Deps{Pool: pool, Repo: runtimerepo.Commands{}, Events: events, Marks: runtimecache.NewCommandMarks(rdb),
		Locator: store, Devices: devices, Clock: clk, Logger: logger}
	if p := cfg.Provisioning; p.BrokerAPIURL != "" {
		broker, err := runtimebroker.New(runtimebroker.Config{URL: p.BrokerAPIURL, Key: p.BrokerAPIKey, Secret: p.BrokerAPISecret.Reveal()})
		if err != nil {
			return nil, err
		}
		d.Broker = broker
	} else {
		logger.Warn("команды устройствам не доставляются: provisioning.broker_api_url не задан")
	}
	return commands.New(d), nil
}

// newDeviceCommands — подписчик device.command.changed модуля
// device/identity (R1.2.3): запрошенный и подтверждённый интервал в
// карточке устройства. Подписка регистрируется до запуска шины.
func newDeviceCommands(pool *pg.Pool, bus EventBus) (*devicebus.Commands, error) {
	c := devicebus.NewCommands(interval.New(pool, devicerepo.NewDeviceRepo()))
	if err := bus.Subscribe(c.Subscription()); err != nil {
		return nil, err
	}
	return c, nil
}

// newDeviceRuntimePort — порт Device Runtime для Gateway: состояние связи
// устройств (R0.5.5) и команды (R1.2.3).
func newDeviceRuntimePort(store *runtimecache.RedisStatusStore, cmds *commands.Service) runtimeport.DeviceRuntime {
	return runtimeapp.New(runtimestatus.New(store), cmds)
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
// обработки из очереди неразобранных (роль alveola_dlq_reader).
func newDevices(pool *pg.Pool, b *binding.Manager, tenants tenantport.Tenant, provisioning Provisioning,
	dlq *msgbus.FailedMessages, clk clock.Clock) deviceport.DeviceRegistry {
	repo := devicerepo.NewDeviceRepo()
	var certs devicediagnostics.Certificates
	if provisioning.Port != nil {
		certs = provisioning.Port
	}
	return deviceapp.New(pool, repo, b, deviceapp.WithDiagnostics(devicediagnostics.New(pool, repo, certs, dlq, tenants, clk)))
}

// ingestionOutbox — исходящая таблица конвейера приёма
// (0030401_ingestion_outbox.sql).
const ingestionOutbox = outbox.Table("ingestion")

// newIngestionValidator — проверка принадлежности устройства через порт
// Device Identity (R0.3.4): одна на конвейер приёма и авторизационный
// hook брокера (R0.6.1), чтобы оба решали по одному разрешению. Кэш
// разрешения — Redis с номером привязки (R0.6.3); его инвалидацию по
// device.binding.changed регистрирует newIngestion.
func newIngestionValidator(devices *deviceapp.Service, cache *ingestioncache.Resolutions,
	tel *otel.Telemetry) (*validate.Validator, error) {
	return validate.New(devices, validate.Options{Cache: cache, Logger: tel.Logger, MeterProvider: tel.MeterProvider})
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

// newIngestion собирает конвейер приёма телеметрии (R0.3.4): подписчик
// MQTT → проверка принадлежности (порт Device Identity) → индекс →
// публикация telemetry.validated через ingestion.outbox. Приёмник
// ClickHouse подписывается на telemetry.validated отдельным потребителем.
// Повторы DEVICE_UNKNOWN подавляются окном в Redis (R0.6.1); кэш
// разрешения сбрасывается подписчиком device.binding.changed (R0.6.3);
// позиция в шине — счётчик в Redis (R0.6.4).
func newIngestion(cfg config.Config, pool *pg.Pool, bus EventBus, chConn driver.Conn, v *validate.Validator,
	cache *ingestioncache.Resolutions, rdb redis.UniversalClient, clk clock.Clock,
	tel *otel.Telemetry) (*ingestionbus.RawConsumer, error) {
	sink, err := chsink.New(chConn, clk, tel.MeterProvider)
	if err != nil {
		return nil, err
	}
	if err := bus.Subscribe(sink.Subscription()); err != nil {
		return nil, err
	}
	if err := bus.Subscribe(ingestionbus.NewBindings(cache).Subscription()); err != nil {
		return nil, err
	}
	events, err := bus.Publisher(ingestionOutbox)
	if err != nil {
		return nil, err
	}
	p, err := pipeline.New(ingestionmqtt.Decoder{}, v, pool, events, bus.DeadLetters(),
		ingestioncache.NewUnknownDevices(rdb, tel.Logger), tel.MeterProvider)
	if err != nil {
		return nil, err
	}
	if cfg.Bus.Driver == kafkaDriver {
		// Показания приходят через мост (R2.2.5): позиция в шине — реальное
		// смещение telemetry.raw.v1, счётчик в Redis не нужен.
		return ingestionbus.NewRawConsumer(rawkafka.NewSource(func() (rawkafka.Reader, error) {
			return openReader(cfg, "telemetry-ingestion", rawkafka.Topic, rawkafka.Group, false)
		}), p, ingestionbus.DefaultRetry, tel.Logger), nil
	}
	// Позиция в шине для сверки с брокером (R0.6.4, AL-INGEST-LOSS).
	position, err := ingestioncache.NewPosition(rdb, tel.MeterProvider, tel.Logger)
	if err != nil {
		return nil, err
	}
	p.WithPosition(position)
	src, err := ingestionmqtt.NewSource(cfg.MQTT, ingestionmqtt.Options{
		InstanceID: cfg.App.InstanceID, Clock: clk, Logger: tel.Logger,
	})
	if err != nil {
		return nil, err
	}
	return ingestionbus.NewRawConsumer(src, p, ingestionbus.DefaultRetry, tel.Logger), nil
}

// newHeartbeats — подписчик признаков живости по bus.driver: подписчик MQTT
// в процессе либо топик моста (R2.2.5).
func newHeartbeats(cfg config.Config, tracker *liveness.Tracker, clk clock.Clock,
	logger *slog.Logger) (interface{ Run(context.Context) error }, error) {
	if cfg.Bus.Driver == kafkaDriver {
		return heartbeats.New(func() (heartbeats.Reader, error) {
			return openReader(cfg, "device-runtime", heartbeats.Topic, heartbeats.Group, true)
		}, tracker, clk, logger), nil
	}
	return runtimemqtt.New(cfg.MQTT, tracker, runtimemqtt.Options{
		InstanceID: cfg.App.InstanceID, Clock: clk, Logger: logger,
	})
}

// openReader — чтение топика моста MQTT → Kafka принципалом контекста.
func openReader(cfg config.Config, principal, topic, group string, startAtEnd bool) (*kafka.Reader, error) {
	opts, err := kafkaOptions(cfg)
	if err != nil {
		return nil, err
	}
	return kafka.NewReader(opts, principal, topic, group, startAtEnd)
}

// rulesOutbox — исходящая таблица модуля monitoring (0030501_rules_schema.sql).
const rulesOutbox = outbox.Table("rules")

// newMonitoringJobs — очередь заданий модуля monitoring в схеме rules
// (решение Р-3, R0.7.4): напоминания по неподтверждённым тревогам.
// Таблицы — Go-миграция 0030502_rules_river.go (R0.3.5).
func newMonitoringJobs(pool *pg.Pool, logger *slog.Logger) (*MonitoringJobs, error) {
	c, err := jobs.New(pool, jobs.Config{Schema: "rules", Logger: logger})
	if err != nil {
		return nil, err
	}
	return &MonitoringJobs{c}, nil
}

// newAlertLifecycle — оценка показаний и жизненный цикл тревог модуля
// Monitoring & Rules (R0.3.5, R0.7.3): один экземпляр на процесс для
// подписчика показаний и для закрытия тревог удалённого правила
// (newMonitoringRules). События тревог — в rules.outbox; напоминания —
// задания очереди rules (R0.7.4), исполнитель регистрируется здесь, до
// запуска очереди.
func newAlertLifecycle(pool *pg.Pool, bus EventBus, q *MonitoringJobs, clk clock.Clock) (*monitoringalerts.Service, error) {
	events, err := bus.Publisher(rulesOutbox)
	if err != nil {
		return nil, err
	}
	repo := monitoringrepo.New()
	svc := monitoringalerts.New(monitoringalerts.Deps{Pool: pool, Rules: repo, States: repo, Alerts: repo, Events: events,
		Reminders: monitoringrepeat.New(q.Client, clk), Clock: clk})
	if err := monitoringjobs.Register(q.Client, svc); err != nil {
		return nil, err
	}
	return svc, nil
}

// newMonitoring собирает модуль Monitoring & Rules (R0.3.5): оценка
// telemetry.validated с порождением тревоги и AlertTriggered через
// rules.outbox, сквозная гистограмма задержки «приём → тревога» (R0.3.8).
// Правила создаёт пользователь (newMonitoringRules, R0.7.1). Подписки
// регистрируются здесь, до запуска шины (App.Run).
func newMonitoring(alerts *monitoringalerts.Service, bus EventBus, clk clock.Clock,
	tel *otel.Telemetry) (*monitoringbus.Consumers, error) {
	consumers, err := monitoringbus.New(alerts, clk, tel.MeterProvider)
	if err != nil {
		return nil, err
	}
	for _, s := range consumers.Subscriptions() {
		if err := bus.Subscribe(s); err != nil {
			return nil, err
		}
	}
	return consumers, nil
}

// newEmail — канал электронной почты модуля Notifications (R0.3.6): один
// адаптер на процесс для оповещений о тревогах и системных уведомлений
// (R0.4.7). Шаблоны писем разбираются здесь: ошибка шаблона — отказ
// запуска, а не отказ первого оповещения (10d/08).
func newEmail(cfg config.Config, clk clock.Clock) (*notificationemail.Adapter, error) {
	tmpl, err := notificationemail.ParseTemplates()
	if err != nil {
		return nil, err
	}
	relay, err := notificationemail.NewSMTPRelay(cfg.SMTP, clk)
	if err != nil {
		return nil, err
	}
	return notificationemail.New(relay, tmpl, notificationemail.Config{
		From: cfg.SMTP.From, BaseURL: cfg.HTTP.PublicBaseURL,
	}), nil
}

// newNotificationJobs — очередь доставки модуля Notifications в схеме
// notifications (R0.8.2): таблица-очередь оповещений с очередями critical
// и default. Таблицы — Go-миграция 0080201_notifications_river.go.
func newNotificationJobs(pool *pg.Pool, logger *slog.Logger) (*NotificationJobs, error) {
	c, err := jobs.New(pool, jobs.Config{Schema: "notifications", Logger: logger})
	if err != nil {
		return nil, err
	}
	return &NotificationJobs{c}, nil
}

// newNotifications собирает модуль Notifications (R0.3.6, R0.8.2, R0.8.3):
// подписка на alerts.events — отбор адресатов по участникам организации
// (порт модуля tenant) с каналом EMAIL — адресом учётной записи, по
// записи журнала доставки и заданию очереди notifications на каждый канал
// в одной транзакции; исполнитель задания расшифровывает адрес канала и
// отправляет письмо. Подписка и исполнитель регистрируются до запуска
// шины и очереди. Адресаты — в пределах области действия (R1.3.9):
// обратный запрос и проверка перед отправкой — тот же порт авторизации,
// что у Gateway (встроенная реализация либо Permify под кэшем; кэш
// обратный запрос не кэширует). Каналы адресата — по его предпочтениям и
// окну «Не беспокоить» (R1.6.4).
func newNotifications(pool *pg.Pool, bus EventBus, q *NotificationJobs, sender *notificationemail.Adapter,
	push *PushProviders, ch *notificationchannels.Manager, prefs *notificationpreferences.Service,
	tenants tenantport.Tenant, az authz.Authorizer, clk clock.Clock, tel *otel.Telemetry) (*notificationbus.Consumer, error) {
	senders := map[notificationdomain.Channel]notificationdelivery.Sender{notificationdomain.ChannelEmail: sender}
	if d := push.Dispatcher(); d != nil {
		// R0.8.6 — подписки браузеров, R2.7.3 — токены приложения: один
		// отправитель канала, адаптер — по провайдеру записи.
		senders[notificationdomain.ChannelPush] = d
	}
	lookup, ok := az.(authz.SubjectLookup)
	if !ok {
		return nil, errNoSubjectLookup
	}
	selector, err := notificationrecipients.New(notificationrecipients.Deps{Members: tenants, Channels: ch, Scope: lookup,
		Preferences: prefs, Clock: clk, MeterProvider: tel.MeterProvider, Logger: tel.Logger})
	if err != nil {
		return nil, err
	}
	svc := notificationdelivery.New(notificationdelivery.Deps{Pool: pool, Deliveries: notificationrepo.New(),
		Queue: q.Client, Recipients: selector, Addresses: ch, Senders: senders, Access: az,
		Clock: clk, Logger: tel.Logger})
	if err := notificationjobs.Register(q.Client, svc, notificationjobs.Options{Clock: clk, Meter: tel.MeterProvider}); err != nil {
		return nil, err
	}
	consumer := notificationbus.New(svc)
	if err := bus.Subscribe(consumer.Subscription()); err != nil {
		return nil, err
	}
	return consumer, nil
}

// newNotificationSystem — второй вход модуля Notifications (R0.4.7):
// подписка на notifications.requested — письмо-приглашение. Токен
// приглашения приходит запечатанным ключом платформы и распечатывается
// тем же ключом. Подписка регистрируется до запуска шины. Здесь же —
// подписка notification.quota на usage.threshold.reached: письмо
// владельцам о достижении 80 % предела тарифа (R1.6.5).
func newNotificationSystem(pool *pg.Pool, bus EventBus, sender *notificationemail.Adapter, cipher *crypto.Cipher,
	tenants tenantport.Tenant, clk clock.Clock, logger *slog.Logger) (*notificationbus.System, error) {
	svc := notificationsystem.New(pool, notificationrepo.New(), sender, clk, logger)
	svc.SetTenants(tenants)
	consumer := notificationbus.NewSystem(svc, cipher)
	if err := bus.Subscribe(consumer.Subscription()); err != nil {
		return nil, err
	}
	if err := bus.Subscribe(notificationbus.NewQuota(svc).Subscription()); err != nil {
		return nil, err
	}
	return consumer, nil
}

// newTenantKeys — ключи организаций (R0.8.1): конвертное шифрование
// персональных данных организации под мастер-ключом crypto.master_key;
// обёрнутые ключи — platform.tenant_keys, при crypto.keystore = openbao
// — OpenBao (R2.1.4).
func newTenantKeys(cfg config.Config, pool *pg.Pool, vault *baokeys.Store) (*crypto.TenantKeys, error) {
	if vault != nil {
		return crypto.TenantKeysFromConfig(cfg.Crypto, vault)
	}
	return crypto.TenantKeysFromConfig(cfg.Crypto, pgkeys.New(pool))
}

// newKeyVault — ключи организаций в OpenBao (crypto.keystore = openbao,
// R2.1.4; G5-19) с чтением ещё не перенесённых из platform.tenant_keys;
// при postgres — nil.
func newKeyVault(cfg config.Config, pool *pg.Pool) (*baokeys.Store, error) {
	if cfg.Crypto.KeyStore != "openbao" {
		return nil, nil
	}
	c, err := openbao.New(cfg.OpenBao)
	if err != nil {
		return nil, err
	}
	return baokeys.New(c.KV(cfg.OpenBao.KeysMount), pgkeys.New(pool)), nil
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
	limiter *ratelimit.Limiter, tenants tenantport.Tenant, push *PushProviders,
	clk clock.Clock) (*notificationchannels.Manager, error) {
	mac, err := crypto.MACFromConfig(cfg.Crypto)
	if err != nil {
		return nil, err
	}
	return notificationchannels.New(notificationchannels.Deps{
		Pool: pool, Repo: notificationrepo.NewChannels(), Keys: keys, MAC: mac,
		Codes: notificationcache.NewCodes(rdb), Attempts: limiter, Members: tenants, Providers: push.ChannelProviders(),
		Clock: clk, Preferences: notificationrepo.NewPreferences(), Policies: notificationrepo.NewPolicies(),
	}), nil
}

// newNotificationPreferences — предпочтения оповещений модуля
// Notifications (R1.6.4): операции предпочтений порта и отбор каналов
// адресатов тревоги по предпочтениям и окну «Не беспокоить».
func newNotificationPreferences(pool *pg.Pool, clk clock.Clock) *notificationpreferences.Service {
	return notificationpreferences.New(pool, notificationrepo.NewPreferences(), notificationrepo.NewChannels(), clk)
}

// PushProviders — подключённые провайдеры push модуля Notifications:
// Web Push (R0.8.6) — канал веб-клиента и PWA; RuStore Push и FCM
// (R2.7.3) — каналы приложения для Android. Выключенный конфигурацией
// провайдер — nil: канал с ним добавить нельзя, оповещения идут
// остальными каналами.
type PushProviders struct {
	WebPush *notificationpush.WebPush
	RuStore *notificationpush.RuStore
	FCM     *notificationpush.FCM
}

// newPushProviders — провайдеры по разделам webpush, rustore_push и fcm.
// Ключи проверяются здесь, при запуске: пара VAPID, поля ключа
// сервисного аккаунта FCM.
func newPushProviders(cfg config.Config) (*PushProviders, error) {
	var p PushProviders
	wp, err := notificationpush.New(cfg.WebPush, notificationpush.Config{})
	switch {
	case err == nil:
		p.WebPush = wp
	case !errors.Is(err, notificationpush.ErrNotConfigured):
		return nil, err
	}
	rs, err := notificationpush.NewRuStore(cfg.RuStorePush, nil)
	switch {
	case err == nil:
		p.RuStore = rs
	case !errors.Is(err, notificationpush.ErrRuStoreNotConfigured):
		return nil, err
	}
	fcm, err := notificationpush.NewFCM(cfg.FCM, nil)
	switch {
	case err == nil:
		p.FCM = fcm
	case !errors.Is(err, notificationpush.ErrFCMNotConfigured):
		return nil, err
	}
	return &p, nil
}

// senders — подключённые провайдеры как отправители.
func (p *PushProviders) senders() map[notificationdomain.PushProvider]notificationdelivery.Sender {
	out := map[notificationdomain.PushProvider]notificationdelivery.Sender{}
	if p.WebPush != nil {
		out[notificationdomain.PushWebPush] = p.WebPush
	}
	if p.RuStore != nil {
		out[notificationdomain.PushRuStore] = p.RuStore
	}
	if p.FCM != nil {
		out[notificationdomain.PushFCM] = p.FCM
	}
	return out
}

// Dispatcher — отправитель канала push (10d/10); nil — ни одного
// провайдера: канал push выключен.
func (p *PushProviders) Dispatcher() *notificationpush.Dispatcher {
	s := p.senders()
	if len(s) == 0 {
		return nil
	}
	return notificationpush.NewDispatcher(s)
}

// ChannelProviders — способы доставки канала push для менеджера
// каналов: проверка адреса, маска, код подтверждения.
func (p *PushProviders) ChannelProviders() map[notificationchannels.ProviderKey]notificationchannels.Provider {
	out := map[notificationchannels.ProviderKey]notificationchannels.Provider{}
	key := func(pp notificationdomain.PushProvider) notificationchannels.ProviderKey {
		return notificationchannels.ProviderKey{Channel: notificationdomain.ChannelPush, Push: pp}
	}
	if p.WebPush != nil {
		out[key(notificationdomain.PushWebPush)] = p.WebPush
	}
	if p.RuStore != nil {
		out[key(notificationdomain.PushRuStore)] = p.RuStore
	}
	if p.FCM != nil {
		out[key(notificationdomain.PushFCM)] = p.FCM
	}
	return out
}

// List — подключённые провайдеры (getPushConfig.providers).
func (p *PushProviders) List() []notificationport.PushProvider {
	out := []notificationport.PushProvider{}
	for pp := range p.senders() {
		out = append(out, pp)
	}
	return out
}

// newNotificationPort — входящий порт модуля Notifications для Gateway:
// контактные каналы (R0.8.1), журнал доставки (R0.8.5) и предпочтения
// (R1.6.4).
func newNotificationPort(pool *pg.Pool, ch *notificationchannels.Manager,
	prefs *notificationpreferences.Service) notificationport.Notifications {
	return notificationapp.New(ch, notificationdeliverylog.New(pool, notificationrepo.New()), prefs)
}

// newNotificationMembers — подписка модуля Notifications на
// tenant.member.changed (R0.8.1): канал EMAIL нового участника, отзыв
// каналов исключённого. Подписка регистрируется до запуска шины.
func newNotificationMembers(ch *notificationchannels.Manager, bus EventBus,
	logger *slog.Logger) (*notificationbus.Members, error) {
	consumer := notificationbus.NewMembers(ch, logger)
	if err := bus.Subscribe(consumer.Subscription()); err != nil {
		return nil, err
	}
	return consumer, nil
}
