package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/redis/go-redis/v9"

	admingrpc "alveola/internal/admin/adapter/grpcclient"
	devicegrpc "alveola/internal/device/identity/adapter/grpcclient"
	runtimegrpc "alveola/internal/device/runtime/adapter/grpcclient"
	gatewayassembly "alveola/internal/gateway/adapter/assembly"
	gatewaybus "alveola/internal/gateway/adapter/bus"
	gatewaycache "alveola/internal/gateway/adapter/cache"
	"alveola/internal/gateway/adapter/exportlink"
	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/app/session"
	"alveola/internal/gateway/app/tenantctx"
	identitygrpc "alveola/internal/identity/adapter/grpcclient"
	monitoringgrpc "alveola/internal/monitoring/adapter/grpcclient"
	notificationgrpc "alveola/internal/notification/adapter/grpcclient"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/grpcx"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/kafka"
	"alveola/internal/platform/objectstore"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/ratelimit"
	"alveola/internal/platform/redisx"
	"alveola/internal/platform/svc"
	schedulerassembly "alveola/internal/scheduler/adapter/assembly"
	aggregationgrpc "alveola/internal/telemetry/aggregation/adapter/grpcclient"
	tenantgrpc "alveola/internal/tenant/adapter/grpcclient"
)

// Значения, без которых Gateway работал бы молча неверно: на
// внутрипроцессной шине он не узнал бы ни об одной смене роли (сессии и
// решения о доступе не сбрасывались бы), встроенной реализации решений о
// доступе нужны таблицы модулей, которых у Gateway нет.
var (
	errNoKafka   = errors.New("bus.driver: сервису нужна шина Kafka: смены ролей и привязок приходят из неё")
	errNoPermify = errors.New("authz.engine: Gateway принимает решения о доступе только через Permify (permify)")
)

func newTelemetry(ctx context.Context, cfg config.Config) (*otel.Telemetry, func(), error) {
	tel, cleanup, err := otel.New(ctx, cfg, otel.WithServiceVersion(version))
	if err != nil {
		return nil, nil, err
	}
	tel.SetGlobal()
	return tel, cleanup, nil
}

func newLogger(tel *otel.Telemetry) *slog.Logger { return tel.Logger }

func newClock() clock.Clock { return clock.System{} }

// newPool — свой пул под пользователем alveola_gateway (R2.5.6): схемы
// домена нет; права — журнал доставок своих подписок (префикс gateway.) и
// очередь неразобранных (И-7).
func newPool(ctx context.Context, cfg config.Config, health *httpx.Health) (*pg.Pool, func(), error) {
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return nil, nil, err
	}
	health.AddCheck("postgres", pool.Ping)
	return pool, cleanup, nil
}

// newCipher — шифрование тел очереди неразобранных и сессий BFF ключом
// платформы.
func newCipher(cfg config.Config) (*crypto.Cipher, error) { return crypto.FromConfig(cfg.Crypto) }

// newDeadLetters — строка очереди неразобранных рядом с топиком *.dlq.v1
// (R2.2.4); служебная роль И-7.
func newDeadLetters(pool *pg.Pool, cipher *crypto.Cipher, clk clock.Clock) (*msgbus.FailedMessages, error) {
	return msgbus.NewFailedMessages(pool, cipher, clk, nil)
}

// newBus — шина Kafka принципалом gateway: только подписки, исходящей
// таблицы нет.
func newBus(cfg config.Config, pool *pg.Pool, clk clock.Clock, dlq *msgbus.FailedMessages, logger *slog.Logger) (*kafka.Bus, error) {
	if cfg.Bus.Driver != "kafka" {
		return nil, errNoKafka
	}
	opts, err := kafka.FromConfig(cfg.Kafka, "gateway/"+version)
	if err != nil {
		return nil, err
	}
	opts.ConsumerPrincipal = func(string) (string, bool) { return gatewayassembly.KafkaPrincipal, true }
	opts.DeadLetters = dlq
	opts.Logger = logger
	return kafka.New(pool, clk, opts)
}

// newRedis — Redis приложения: сессии BFF, ключи идемпотентности, кэш
// решений о доступе, счётчики ограничения частоты.
func newRedis(cfg config.Config, health *httpx.Health) (redis.UniversalClient, func()) {
	c := redisx.New(cfg.Redis)
	health.AddCheck("redis", func(ctx context.Context) error { return c.Ping(ctx).Err() })
	return c, func() { _ = c.Close() } //nolint:errcheck // закрытие при остановке процесса
}

func newProblemWriter(logger *slog.Logger) httpx.ProblemWriter { return problem.New(logger) }

// newAuthenticator — проверка токенов OIDC областей Keycloak.
func newAuthenticator(cfg config.Config) (*authn.Authenticator, error) { return authn.New(cfg.OIDC) }

// Clients — порты модулей по gRPC. Каждый обслуживает операции
// клиентского API или консоли поддержки, поэтому все адреса обязательны:
// без любого из них часть API отвечала бы ошибкой молча, а не при запуске.
type Clients struct {
	Tenants       *tenantgrpc.Client
	Identity      *identitygrpc.Client
	Admin         *admingrpc.Client
	Devices       *devicegrpc.Client
	Runtime       *runtimegrpc.Client
	Rules         *monitoringgrpc.Client
	Notifications *notificationgrpc.Client
	Telemetry     *aggregationgrpc.Client
}

// newClients — соединения с сервисами модулей. В готовность не входят:
// отказ соседа не снимает реплику Gateway с балансировки, операции
// зависимого модуля отвечают 503.
func newClients(cfg config.Config) (Clients, func(), error) {
	var (
		c       Clients
		closers []func()
	)
	closeAll := func() {
		for _, f := range closers {
			f()
		}
	}
	s := cfg.Services
	steps := []struct {
		key, addr string
		f         func(string, config.GRPC) (func(), error)
	}{
		{"tenant", s.Tenant, func(a string, g config.GRPC) (cl func(), err error) {
			c.Tenants, cl, err = tenantgrpc.Dial(a, g)
			return
		}},
		{"identity", s.Identity, func(a string, g config.GRPC) (cl func(), err error) {
			c.Identity, cl, err = identitygrpc.Dial(a, g)
			return
		}},
		{"admin", s.Admin, func(a string, g config.GRPC) (cl func(), err error) { c.Admin, cl, err = admingrpc.Dial(a, g); return }},
		{"devices", s.Devices, func(a string, g config.GRPC) (cl func(), err error) {
			c.Devices, cl, err = devicegrpc.Dial(a, g)
			return
		}},
		{"device_runtime", s.DeviceRuntime, func(a string, g config.GRPC) (cl func(), err error) {
			c.Runtime, cl, err = runtimegrpc.Dial(a, g)
			return
		}},
		{"monitoring", s.Monitoring, func(a string, g config.GRPC) (cl func(), err error) {
			c.Rules, cl, err = monitoringgrpc.Dial(a, g)
			return
		}},
		{"notifications", s.Notifications, func(a string, g config.GRPC) (cl func(), err error) {
			c.Notifications, cl, err = notificationgrpc.Dial(a, g)
			return
		}},
		{"telemetry_aggregation", s.TelemetryAggregation, func(a string, g config.GRPC) (cl func(), err error) {
			c.Telemetry, cl, err = aggregationgrpc.Dial(a, g)
			return
		}},
	}
	for _, st := range steps {
		if st.addr == "" {
			closeAll()
			return Clients{}, nil, fmt.Errorf("services.%s: обязательное значение: адрес сервиса модуля", st.key)
		}
		closeConn, err := st.f(st.addr, cfg.GRPC)
		if err != nil {
			closeAll()
			return Clients{}, nil, err
		}
		closers = append(closers, closeConn)
	}
	return c, closeAll, nil
}

// newBinder — контекст организации запроса с кэшем её состояния.
func newBinder(c Clients, clk clock.Clock, logger *slog.Logger) *tenantctx.Binder {
	return tenantctx.NewBinder(c.Tenants, clk, tenantctx.DefaultTTL, logger)
}

// newDecisionCache — кэш положительных решений о доступе в Redis.
func newDecisionCache(rdb redis.UniversalClient) *gatewaycache.RedisCache {
	return gatewaycache.New(rdb)
}

// newAuthorizer — решения о доступе через Permify с кэшем Gateway.
func newAuthorizer(cfg config.Config, cache *gatewaycache.RedisCache, tel *otel.Telemetry) (authz.Authorizer, error) {
	if cfg.Authz.Engine != "permify" {
		return nil, errNoPermify
	}
	return gatewayassembly.PermifyAuthorizer(cfg, cache, tel)
}

func newRateLimiter(rdb redis.UniversalClient, clk clock.Clock) *ratelimit.Limiter {
	return ratelimit.New(rdb, clk)
}

// newSessions — сессии BFF веб-клиента; профиль сверяется с Identity по gRPC.
func newSessions(cfg config.Config, rdb redis.UniversalClient, cipher *crypto.Cipher, a *authn.Authenticator,
	c Clients, clk clock.Clock, logger *slog.Logger) (*session.Manager, error) {
	return gatewayassembly.Sessions(cfg, rdb, cipher, a, c.Identity, clk, logger)
}

// ConsoleSessions — сессии консоли поддержки; свой тип: Wire различает
// компоненты по типу.
type ConsoleSessions struct{ *session.Manager }

func newConsoleSessions(cfg config.Config, rdb redis.UniversalClient, cipher *crypto.Cipher, a *authn.Authenticator,
	clk clock.Clock, logger *slog.Logger) (ConsoleSessions, error) {
	m, err := gatewayassembly.ConsoleSessions(cfg, rdb, cipher, a, clk, logger)
	return ConsoleSessions{m}, err
}

// newBucket — бакет архивов выгрузки: Gateway подписывает ссылки на
// скачивание; архивы пишет планировщик.
func newBucket(cfg config.Config, logger *slog.Logger) (*objectstore.Bucket, error) {
	return schedulerassembly.ExportBucket(cfg, logger)
}

func newExportLinks(cfg config.Config, b *objectstore.Bucket) httpin.ExportLinks {
	if b == nil {
		return nil
	}
	return exportlink.New(b, cfg.DataLifecycle.LinkTTL)
}

// Subscriptions — подписки Gateway; регистрируются на шине до её запуска.
type Subscriptions struct {
	Members      *gatewaybus.Members
	Bindings     *gatewaybus.Bindings
	TenantStatus *gatewaybus.TenantStatus
}

func newSubscriptions(sessions *session.Manager, cache *gatewaycache.RedisCache, binder *tenantctx.Binder,
	bus *kafka.Bus, logger *slog.Logger) (Subscriptions, error) {
	members, err := gatewayassembly.Members(sessions, cache, bus, logger)
	if err != nil {
		return Subscriptions{}, err
	}
	bindings, err := gatewayassembly.Bindings(cache, bus)
	if err != nil {
		return Subscriptions{}, err
	}
	status, err := gatewayassembly.TenantStatus(binder, bus)
	if err != nil {
		return Subscriptions{}, err
	}
	return Subscriptions{members, bindings, status}, nil
}

// newListeners — клиентский API с веб-клиентом и консоль поддержки.
func newListeners(cfg config.Config, tel *otel.Telemetry, pw httpx.ProblemWriter, a *authn.Authenticator,
	sessions *session.Manager, console ConsoleSessions, c Clients, binder *tenantctx.Binder, authorizer authz.Authorizer,
	rdb redis.UniversalClient, limiter *ratelimit.Limiter, links httpin.ExportLinks, clk clock.Clock) ([]svc.Listener, error) {
	public, err := gatewayassembly.PublicServer(cfg, tel, pw, a, sessions, c.Tenants, binder, authorizer, c.Identity, rdb,
		c.Telemetry, c.Devices, limiter, c.Runtime, c.Rules, c.Notifications, links, c.Devices.NewProvisioning(),
		c.Admin, c.Admin)
	if err != nil {
		return nil, err
	}
	support, err := gatewayassembly.SupportServer(cfg, tel, pw, a, clk, console.Manager, rdb, c.Tenants, c.Admin, binder,
		c.Devices, c.Runtime)
	if err != nil {
		return nil, err
	}
	return []svc.Listener{public, support}, nil
}

// newWorkers — шина. Подписки зарегистрированы к этому моменту
// (newSubscriptions).
func newWorkers(_ Subscriptions, bus *kafka.Bus) []svc.Worker { return []svc.Worker{bus} }

// newGRPCServer — контракта у Gateway нет: сервер без адреса не слушает.
func newGRPCServer(cfg config.Config, logger *slog.Logger) *grpcx.Server {
	g := cfg.GRPC
	g.Addr = ""
	return grpcx.NewServer(g, logger)
}
