// Package assembly — сборка Gateway (BFF), общая у монолита и сервиса
// gateway (R2.5.6): клиентский API и BFF, консоль поддержки, сессии входа,
// подписки Gateway (сброс сессий и решений о доступе). Порты модулей — у
// вызывающего: в монолите модули в процессе, в сервисе — gRPC-клиенты.
// cmd/ решает, какой процесс её запускает; состав один, иначе поведение API
// до и после выделения различалось бы.
package assembly

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"

	"github.com/redis/go-redis/v9"

	adminport "alveola/internal/admin/port"
	deviceport "alveola/internal/device/identity/port"
	runtimeport "alveola/internal/device/runtime/port"
	gatewaybus "alveola/internal/gateway/adapter/bus"
	gatewaycache "alveola/internal/gateway/adapter/cache"
	"alveola/internal/gateway/adapter/consoleui"
	"alveola/internal/gateway/adapter/httpin"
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
	identityport "alveola/internal/identity/port"
	monitoringport "alveola/internal/monitoring/port"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/ratelimit"
	aggregationport "alveola/internal/telemetry/aggregation/port"
	tenantport "alveola/internal/tenant/port"
)

// KafkaPrincipal — принципал Kafka подписок Gateway (префикс gateway.,
// deploy/staging/kafka-users.yaml).
const KafkaPrincipal = "gateway"

// APIStack — middleware клиентского слушателя и слушателя поддержки в
// порядке 00-conventions.md, раздел 14. Аутентификация ставится на
// маршруты операций при регистрации (httpin.Register, R0.3.7) — после
// журнала запроса и до разбора параметров.
func APIStack(mux *http.ServeMux, cfg config.Config, tel *otel.Telemetry, pw httpx.ProblemWriter) (http.Handler, error) {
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

// PublicServer — клиентский API и BFF. Маршруты /api/v1 — все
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
func PublicServer(cfg config.Config, tel *otel.Telemetry, pw httpx.ProblemWriter, a *authn.Authenticator,
	sessions *session.Manager, tenants tenantport.Tenant, binder *tenantctx.Binder, authorizer authz.Authorizer,
	identity identityport.Identity, rdb redis.UniversalClient, telemetry aggregationport.TelemetryAggregation,
	devices deviceport.DeviceRegistry, limiter *ratelimit.Limiter, runtime runtimeport.DeviceRuntime,
	monitoring monitoringport.MonitoringRules, notifications notificationport.Notifications,
	links httpin.ExportLinks, revoker httpin.CertificateRevoker, health adminport.PlatformHealth,
	activity adminport.ActivityLog) (*httpx.Server, error) {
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
			return nil, err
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
			return nil, err
		}
		mux.Handle("GET /", webui.Handler(web, tel.Logger))
	}
	h, err := APIStack(mux, cfg, tel, pw)
	if err != nil {
		return nil, err
	}
	return httpx.NewServer("public", cfg.HTTP.Addr, h, cfg.HTTP, tel.Logger), nil
}

// SupportServer — консоль поддержки (/support/**): отдельный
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
func SupportServer(cfg config.Config, tel *otel.Telemetry, pw httpx.ProblemWriter, a *authn.Authenticator,
	clk clock.Clock, sessions *session.Manager, rdb redis.UniversalClient, tenants tenantport.Tenant,
	audit adminport.PlatformAdmin, binder *tenantctx.Binder, devices deviceport.DeviceRegistry,
	runtime runtimeport.DeviceRuntime) (*httpx.Server, error) {
	mux := http.NewServeMux()
	cookies := session.NewConsoleCookies(cfg.Session)
	bff := httpin.NewBFF(sessions, cookies, pw)
	// Блокировка организации сбрасывает кэш её состояния у клиентского API
	// этого процесса (R1.4.3).
	console := support.New(support.Deps{Tenants: tenants, Audit: audit, Devices: devices, Runtime: runtime,
		TenantCache: binder, Logger: tel.Logger})
	httpin.Register(mux, httpin.NewServer(httpin.Deps{Support: console}), pw, tel.Logger, httpin.Options{
		// Отклонённые попытки сотрудников (нет второго фактора или роли)
		// записываются в журнал аудита (R1.4.2).
		Auth: staff.Middleware(a, clk, pw, staff.WithSessions(sessions, cookies, session.ConsoleOrigins(cfg)),
			staff.WithRefusals(console.RecordRefusal)),
		// Ключ идемпотентности сотрудника — без организации (у оператора
		// её нет): сотрудник и ключ клиента.
		Idempotency: idem.New(idem.NewRedisStore(rdb), pw).Middleware(),
		Public:      bff.Public(),
		Custom:      bff.Custom(),
		Include:     httpin.IsConsole,
	})
	mux.Handle("GET /", consoleui.Handler())
	h, err := APIStack(mux, cfg, tel, pw)
	if err != nil {
		return nil, err
	}
	return httpx.NewServer("support", cfg.HTTP.SupportAddr, h, cfg.HTTP, tel.Logger), nil
}

// Sessions — менеджер сессий BFF (R0.4.2). Без oidc.redirect_url вход
// через BFF выключен: менеджер nil, клиентский API принимает только токен
// в заголовке. После входа профиль пользователя сверяется с Identity &
// Access (R0.4.3).
func Sessions(cfg config.Config, c redis.UniversalClient, cipher *crypto.Cipher, a *authn.Authenticator,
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

// ConsoleSessions — сессии входа в консоль поддержки через BFF
// (R1.4.1): конфиденциальный клиент alveola-support области сотрудников
// (oidc.platform_client_secret, platform_redirect_url), каждый вход —
// свежий, с паролем и одноразовым кодом (oidcclient.NewConsole), сессии —
// в том же хранилище Redis, что у веб-клиента, но принимают только токены
// области сотрудников (session.WithRealm). Без
// oidc.platform_redirect_url вход выключен: консоль принимает только
// токен сотрудника в заголовке.
func ConsoleSessions(cfg config.Config, c redis.UniversalClient, cipher *crypto.Cipher, a *authn.Authenticator,
	clk clock.Clock, logger *slog.Logger) (*session.Manager, error) {
	if cfg.OIDC.PlatformRedirectURL == "" {
		return nil, nil //nolint:nilnil // nil — вход в консоль через BFF выключен
	}
	exchanger, err := oidcclient.NewConsole(cfg.OIDC, nil)
	if err != nil {
		return nil, err
	}
	return session.NewManager(sessionstore.New(c, cipher), exchanger, a, clk, cfg.Session.TTL, logger,
		session.WithRealm(authn.RealmPlatform)), nil
}

// Members — подписчик tenant.member.changed Gateway (R0.4.8):
// при смене роли и исключении участника все его сессии BFF завершаются
// (10a/03, invalidationRule), а положительные решения о доступе
// сбрасываются (R1.3.3); отзыв прав ставит метку для измерения окна отзыва
// (R1.3.11). Без входа через BFF (sessions == nil) подписка остаётся, а
// завершать нечего.
func Members(sessions *session.Manager, cache *gatewaycache.RedisCache, bus msgbus.Subscriber,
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

// Bindings — подписчик device.binding.changed Gateway (R1.3.3):
// сброс положительных решений по устройству при смене привязки и площадки
// (10a/07, invalidateResourceRule).
func Bindings(cache *gatewaycache.RedisCache, bus msgbus.Subscriber) (*gatewaybus.Bindings, error) {
	b := gatewaybus.NewBindings(cache)
	if err := bus.Subscribe(b.Subscription()); err != nil {
		return nil, err
	}
	return b, nil
}

// TenantStatus — широковещательная подписка на tenant.status.changed: сброс
// процессного кэша состояния организации на каждой реплике (EN-R2.2b,
// R2.2.2).
func TenantStatus(binder *tenantctx.Binder, bus msgbus.Subscriber) (*gatewaybus.TenantStatus, error) {
	s := gatewaybus.NewTenantStatus(binder)
	if err := bus.Subscribe(s.Subscription()); err != nil {
		return nil, err
	}
	return s, nil
}

// PermifyAuthorizer — решения о доступе движком Permify (R1.3.3; отношения
// переносят публикаторы outbox, R1.3.2) с кэшем положительных решений в
// Redis (25 с, 10a/07). Встроенная реализация (authz.engine=embedded)
// читает роли и принадлежность из таблиц модулей и есть только у монолита.
func PermifyAuthorizer(cfg config.Config, cache *gatewaycache.RedisCache, tel *otel.Telemetry) (authz.Authorizer, error) {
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
