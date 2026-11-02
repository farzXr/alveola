package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/redis/go-redis/v9"

	notificationassembly "alveola/internal/notification/adapter/assembly"
	notificationbus "alveola/internal/notification/adapter/bus"
	notificationcache "alveola/internal/notification/adapter/cache"
	notificationemail "alveola/internal/notification/adapter/email"
	notificationgrpc "alveola/internal/notification/adapter/grpcin"
	notificationpush "alveola/internal/notification/adapter/push"
	notificationrepo "alveola/internal/notification/adapter/repo"
	notificationapp "alveola/internal/notification/app"
	notificationchannels "alveola/internal/notification/app/channels"
	notificationdeliverylog "alveola/internal/notification/app/deliverylog"
	notificationpreferences "alveola/internal/notification/app/preferences"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/grpcx"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/kafka"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/ratelimit"
	"alveola/internal/platform/redisx"
	"alveola/internal/platform/svc"
	tenantgrpc "alveola/internal/tenant/adapter/grpcclient"
)

// Значения, без которых сервис работал бы молча неверно: внутрипроцессная
// шина не доставила бы ни одного события, а встроенной авторизации нужны
// таблицы других модулей.
var (
	errNoTenant  = errors.New("services.tenant: обязательное значение: адрес модуля Tenant")
	errNoKafka   = errors.New("bus.driver: сервису нужна шина Kafka: события приходят из других процессов")
	errNoPermify = errors.New("authz.engine: сервису нужен Permify: встроенная реализация читает таблицы модуля tenant")
)

// kafkaPrincipal — принципал сервиса (deploy/staging/kafka-users.yaml):
// только его пароль смонтирован в под, и только на него у сервиса есть ACL.
const kafkaPrincipal = "notifications"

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

// newPool — свой пул сервиса под своим пользователем базы (pg.dsn и
// pg.max_conns сервиса, R2.5.1): права — только на схему notifications.
func newPool(ctx context.Context, cfg config.Config, health *httpx.Health) (*pg.Pool, func(), error) {
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return nil, nil, err
	}
	health.AddCheck("postgres", pool.Ping)
	return pool, cleanup, nil
}

// newRedis — коды подтверждения и ограничитель попыток.
func newRedis(cfg config.Config, health *httpx.Health) (redis.UniversalClient, func()) {
	c := redisx.New(cfg.Redis)
	health.AddCheck("redis", func(ctx context.Context) error { return c.Ping(ctx).Err() })
	return c, func() { _ = c.Close() } //nolint:errcheck // закрытие при остановке процесса
}

// newTenants — Tenant по gRPC. В проверку готовности не входит:
// недоступность соседа не снимает реплику с балансировки, иначе отказ
// одного сервиса каскадом выводил бы остальные.
func newTenants(cfg config.Config) (*tenantgrpc.Client, func(), error) {
	if cfg.Services.Tenant == "" {
		return nil, nil, errNoTenant
	}
	return tenantgrpc.Dial(cfg.Services.Tenant, cfg.GRPC)
}

// newCipher — шифрование ключом платформы: запечатанные токены приглашений
// и тела очереди неразобранных.
func newCipher(cfg config.Config) (*crypto.Cipher, error) { return crypto.FromConfig(cfg.Crypto) }

// newDeadLetters — строка очереди неразобранных рядом с топиком *.dlq.v1
// (R2.2.4); служебная роль И-7.
func newDeadLetters(pool *pg.Pool, cipher *crypto.Cipher, clk clock.Clock) (*msgbus.FailedMessages, error) {
	return msgbus.NewFailedMessages(pool, cipher, clk, nil)
}

// newBus — шина Kafka: только чтение, исходящей таблицы у модуля нет.
func newBus(cfg config.Config, pool *pg.Pool, clk clock.Clock, dlq *msgbus.FailedMessages, logger *slog.Logger) (*kafka.Bus, error) {
	if cfg.Bus.Driver != "kafka" {
		return nil, errNoKafka
	}
	opts, err := kafka.FromConfig(cfg.Kafka, "notification/"+version)
	if err != nil {
		return nil, err
	}
	opts.ConsumerPrincipal = func(string) (string, bool) { return kafkaPrincipal, true }
	opts.DeadLetters = dlq
	opts.Logger = logger
	return kafka.New(pool, clk, opts)
}

// newAuthorizer — движок Permify без кэша решений: кэш положительных
// решений принадлежит Gateway, а проверка перед отправкой обязана видеть
// отзыв роли сразу.
func newAuthorizer(cfg config.Config, tel *otel.Telemetry) (*permify.Authorizer, error) {
	if cfg.Authz.Engine != "permify" {
		return nil, errNoPermify
	}
	client, err := permify.New(cfg.Permify, nil)
	if err != nil {
		return nil, err
	}
	return permify.NewAuthorizer(client, tel.MeterProvider)
}

// newJobs — очередь доставки в схеме notifications и, при rabbitmq.url,
// потребители очередей RabbitMQ.
func newJobs(cfg config.Config, pool *pg.Pool, logger *slog.Logger) (*notificationassembly.Jobs, func(), error) {
	return notificationassembly.NewJobs(cfg, "notification", pool, logger)
}

// newAssembly — зависимости потоков модуля, те же, что у монолита.
func newAssembly(pool *pg.Pool, bus *kafka.Bus, q *notificationassembly.Jobs, sender *notificationemail.Adapter,
	push *notificationpush.Providers, ch *notificationchannels.Manager, prefs *notificationpreferences.Service,
	tenants *tenantgrpc.Client, az *permify.Authorizer, cipher *crypto.Cipher, clk clock.Clock,
	tel *otel.Telemetry) notificationassembly.Deps {
	return notificationassembly.Deps{Pool: pool, Bus: bus, Jobs: q, Email: sender, Push: push, Channels: ch,
		Preferences: prefs, Tenants: tenants, Access: az, Cipher: cipher, Clock: clk, Telemetry: tel}
}

// consumers — подписки модуля. Значение нужно только затем, чтобы граф
// Wire собрал их до запуска шины.
type consumers struct {
	alerts  *notificationbus.Consumer
	system  *notificationbus.System
	members *notificationbus.Members
}

func newConsumers(d notificationassembly.Deps) (consumers, error) {
	alerts, err := notificationassembly.Delivery(d)
	if err != nil {
		return consumers{}, err
	}
	system, err := notificationassembly.System(d)
	if err != nil {
		return consumers{}, err
	}
	members, err := notificationassembly.Members(d)
	if err != nil {
		return consumers{}, err
	}
	return consumers{alerts: alerts, system: system, members: members}, nil
}

// newWorkers — фоновые циклы: шина и очередь доставки. Подписки и
// исполнители зарегистрированы к этому моменту (consumers).
func newWorkers(_ consumers, bus *kafka.Bus, q *notificationassembly.Jobs) []svc.Worker {
	return []svc.Worker{bus, q}
}

// newChannels — контактные каналы (набор зависимостей тот же, что в
// монолите).
func newChannels(cfg config.Config, pool *pg.Pool, keys *crypto.TenantKeys, rdb redis.UniversalClient,
	limiter *ratelimit.Limiter, tenants *tenantgrpc.Client, push *notificationpush.Providers,
	clk clock.Clock) (*notificationchannels.Manager, error) {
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

func newPreferences(pool *pg.Pool, clk clock.Clock) *notificationpreferences.Service {
	return notificationpreferences.New(pool, notificationrepo.NewPreferences(), notificationrepo.NewChannels(), clk)
}

func newPort(pool *pg.Pool, ch *notificationchannels.Manager, prefs *notificationpreferences.Service) notificationport.Notifications {
	return notificationapp.New(ch, notificationdeliverylog.New(pool, notificationrepo.New()), prefs)
}

// newGRPCServer — контракт сервиса. Слушатель обязателен: сервис без него
// ничего не делает.
func newGRPCServer(cfg config.Config, notifications notificationport.Notifications, logger *slog.Logger) (*grpcx.Server, error) {
	if cfg.GRPC.Addr == "" {
		return nil, errors.New("grpc.addr: обязательное значение")
	}
	s := grpcx.NewServer(cfg.GRPC, logger)
	notificationgrpc.New(notifications).Register(s.Registrar())
	return s, nil
}
