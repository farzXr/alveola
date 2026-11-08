package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/redis/go-redis/v9"

	devicegrpc "alveola/internal/device/identity/adapter/grpcclient"
	runtimeassembly "alveola/internal/device/runtime/adapter/assembly"
	"alveola/internal/device/runtime/adapter/brokerpresence"
	runtimecache "alveola/internal/device/runtime/adapter/cache"
	runtimegrpc "alveola/internal/device/runtime/adapter/grpcin"
	"alveola/internal/device/runtime/app/commands"
	"alveola/internal/device/runtime/port"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/grpcx"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/kafka"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/redisx"
	"alveola/internal/platform/svc"
)

// Значения, без которых сервис работал бы молча неверно или не ответил бы
// ни на один вызов: на внутрипроцессной шине он не получил бы ни признаков
// живости, ни привязок; без Device Identity не проверил бы принадлежность
// устройства команды.
var (
	errNoKafka   = errors.New("bus.driver: сервису нужна шина Kafka: признаки живости и события приходят из неё")
	errNoDevices = errors.New("services.devices: обязательное значение: адрес Device Identity")
	errNoGRPC    = errors.New("grpc.addr: обязательное значение")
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

// newPool — свой пул под пользователем alveola_runtime (R2.5.4): права —
// только на схему runtime, журнал своих доставок и засев индекса (И-8).
func newPool(ctx context.Context, cfg config.Config, health *httpx.Health) (*pg.Pool, func(), error) {
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return nil, nil, err
	}
	health.AddCheck("postgres", pool.Ping)
	return pool, cleanup, nil
}

// newRedis — индекс присутствия, состояния связи, отметки недоставленных
// команд и состав участников обхода. Входит в готовность: без Redis
// модуль не отвечает ни на один вызов.
func newRedis(cfg config.Config, health *httpx.Health) (redis.UniversalClient, func()) {
	c := redisx.New(cfg.Redis)
	health.AddCheck("redis", func(ctx context.Context) error { return c.Ping(ctx).Err() })
	return c, func() { _ = c.Close() } //nolint:errcheck // закрытие при остановке процесса
}

// newDevices — Device Identity по gRPC: принадлежность устройства команды
// и привязанные устройства для засева индекса обхода (R2.5.5, И-8 у
// владельца схемы devices). В готовность не входит.
func newDevices(cfg config.Config) (*devicegrpc.Client, func(), error) {
	if cfg.Services.Devices == "" {
		return nil, nil, errNoDevices
	}
	return devicegrpc.Dial(cfg.Services.Devices, cfg.GRPC)
}

// newCipher — шифрование тел очереди неразобранных ключом платформы.
func newCipher(cfg config.Config) (*crypto.Cipher, error) { return crypto.FromConfig(cfg.Crypto) }

// newDeadLetters — строка очереди неразобранных рядом с топиком *.dlq.v1
// (R2.2.4); служебная роль И-7.
func newDeadLetters(pool *pg.Pool, cipher *crypto.Cipher, clk clock.Clock) (*msgbus.FailedMessages, error) {
	return msgbus.NewFailedMessages(pool, cipher, clk, nil)
}

// newBus — шина Kafka принципалом контекста: подписки модуля и публикатор
// runtime.outbox под ролью своей таблицы (И-20), а не общей И-3.
func newBus(cfg config.Config, pool *pg.Pool, clk clock.Clock, dlq *msgbus.FailedMessages, logger *slog.Logger) (*kafka.Bus, error) {
	if cfg.Bus.Driver != "kafka" {
		return nil, errNoKafka
	}
	opts, err := kafka.FromConfig(cfg.Kafka, "device-runtime/"+version)
	if err != nil {
		return nil, err
	}
	opts.TablePrincipals = map[outbox.Table]string{runtimeassembly.Outbox: runtimeassembly.KafkaPrincipal}
	opts.ConsumerPrincipal = func(string) (string, bool) { return runtimeassembly.KafkaPrincipal, true }
	opts.Outbox.Role = pg.RoleRuntimePublisher
	opts.DeadLetters = dlq
	opts.Logger = logger
	return kafka.New(pool, clk, opts)
}

// newCommands — команды устройствам (runtimeassembly.Commands).
func newCommands(cfg config.Config, pool *pg.Pool, bus *kafka.Bus, store *runtimecache.RedisStatusStore,
	rdb redis.UniversalClient, devices *devicegrpc.Client, clk clock.Clock, logger *slog.Logger) (*commands.Service, error) {
	return runtimeassembly.Commands(cfg, pool, bus, store, rdb, devices, clk, logger)
}

// newLoops — циклы модуля, те же, что у монолита; засев обхода — через
// порт Device Identity.
func newLoops(cfg config.Config, pool *pg.Pool, bus *kafka.Bus, rdb redis.UniversalClient,
	store *runtimecache.RedisStatusStore, cmds *commands.Service, devices *devicegrpc.Client, clk clock.Clock,
	tel *otel.Telemetry) (*runtimeassembly.Loops, error) {
	return runtimeassembly.NewLoops(runtimeassembly.Deps{Config: cfg, Pool: pool, Bus: bus, Redis: rdb, Store: store,
		Commands: cmds, Bound: devices, Clock: clk, Telemetry: tel, ClientID: "device-runtime/" + version})
}

// newWorkers — шина и циклы модуля. Подписки зарегистрированы к этому
// моменту (newLoops).
func newWorkers(loops *runtimeassembly.Loops, bus *kafka.Bus) []svc.Worker {
	return []svc.Worker{bus, loops}
}

// newOps — служебный слушатель с вебхуком присутствия брокера (R1.2.5):
// его вызывает EMQX пространства имён devices (deploy/staging/emqx.yaml).
func newOps(cfg config.Config, tel *otel.Telemetry, health *httpx.Health, loops *runtimeassembly.Loops) *httpx.Server {
	return svc.NewOpsWith(cfg, tel, health, []svc.Route{
		{Pattern: "POST " + brokerpresence.Path, Handler: brokerpresence.Handler(loops.Tracker, tel.Logger)},
	})
}

// newGRPCServer — контракт модуля для Gateway и планировщика монолита.
func newGRPCServer(cfg config.Config, runtime port.DeviceRuntime, logger *slog.Logger) (*grpcx.Server, error) {
	if cfg.GRPC.Addr == "" {
		return nil, errNoGRPC
	}
	s := grpcx.NewServer(cfg.GRPC, logger)
	runtimegrpc.New(runtime).Register(s.Registrar())
	return s, nil
}
