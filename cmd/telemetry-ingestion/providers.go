package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/redis/go-redis/v9"

	devicegrpc "alveola/internal/device/identity/adapter/grpcclient"
	"alveola/internal/platform/ch"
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
	ingestionassembly "alveola/internal/telemetry/ingestion/adapter/assembly"
	ingestionbus "alveola/internal/telemetry/ingestion/adapter/bus"
	ingestioncache "alveola/internal/telemetry/ingestion/adapter/cache"
	"alveola/internal/telemetry/ingestion/app/validate"
)

// Значения, без которых сервис работал бы молча неверно: на внутрипроцессной
// шине он не получил бы ни одного показания, а без реестра устройств не
// разрешил бы ни одного.
var (
	errNoDevices = errors.New("services.devices: обязательное значение: адрес Device Identity")
	errNoKafka   = errors.New("bus.driver: сервису нужна шина Kafka: показания приходят из моста MQTT → Kafka")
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

// newPool — свой пул под пользователем alveola_ingestion (R2.5.3): права —
// только на исходящую таблицу ingestion.outbox и журнал своих доставок.
func newPool(ctx context.Context, cfg config.Config, health *httpx.Health) (*pg.Pool, func(), error) {
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return nil, nil, err
	}
	health.AddCheck("postgres", pool.Ping)
	return pool, cleanup, nil
}

// newRedis — общий уровень кэша разрешения и окно подавления
// DEVICE_UNKNOWN (общие с hook брокера монолита).
func newRedis(cfg config.Config, health *httpx.Health) (redis.UniversalClient, func()) {
	c := redisx.New(cfg.Redis)
	health.AddCheck("redis", func(ctx context.Context) error { return c.Ping(ctx).Err() })
	return c, func() { _ = c.Close() } //nolint:errcheck // закрытие при остановке процесса
}

// newClickHouse — запись показаний (приёмник telemetry.validated). В
// готовность не входит: недоступность ClickHouse задерживает запись, а
// повторяет её шина.
func newClickHouse(ctx context.Context, cfg config.Config) (driver.Conn, func(), error) {
	return ch.New(ctx, cfg.CH)
}

// newDevices — Device Identity по gRPC: разрешение устройства по одному и
// пакетом (ResolveDevices). В готовность не входит, как и у Notifications.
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
// ingestion.outbox под ролью своей таблицы (И-17), а не общей И-3.
func newBus(cfg config.Config, pool *pg.Pool, clk clock.Clock, dlq *msgbus.FailedMessages, logger *slog.Logger) (*kafka.Bus, error) {
	if cfg.Bus.Driver != "kafka" {
		return nil, errNoKafka
	}
	opts, err := kafka.FromConfig(cfg.Kafka, "telemetry-ingestion/"+version)
	if err != nil {
		return nil, err
	}
	opts.TablePrincipals = map[outbox.Table]string{ingestionassembly.Outbox: ingestionassembly.KafkaPrincipal}
	opts.ConsumerPrincipal = func(string) (string, bool) { return ingestionassembly.KafkaPrincipal, true }
	opts.Outbox.Role = pg.RoleIngestionPublisher
	opts.DeadLetters = dlq
	opts.Logger = logger
	return kafka.New(pool, clk, opts)
}

func newResolutionCache(rdb redis.UniversalClient) *ingestioncache.Resolutions {
	return ingestioncache.NewResolutions(rdb)
}

// caches — уровни кэша разрешения (ingestionassembly.Cache).
type caches struct {
	cache validate.Cache
	local *ingestioncache.Local
}

func newCaches(cfg config.Config, shared *ingestioncache.Resolutions) caches {
	c, local := ingestionassembly.Cache(cfg, shared)
	return caches{cache: c, local: local}
}

func newValidator(devices *devicegrpc.Client, c caches, tel *otel.Telemetry) (*validate.Validator, error) {
	return ingestionassembly.Validator(devices, c.cache, tel)
}

// newStreams — потоки конвейера, те же, что у монолита.
func newStreams(cfg config.Config, pool *pg.Pool, bus *kafka.Bus, conn driver.Conn, v *validate.Validator,
	shared *ingestioncache.Resolutions, c caches, rdb redis.UniversalClient, clk clock.Clock,
	tel *otel.Telemetry) (*ingestionbus.RawConsumer, error) {
	return ingestionassembly.Streams(ingestionassembly.Deps{Config: cfg, Pool: pool, Bus: bus, CH: conn,
		Validator: v, Shared: shared, Local: c.local, Redis: rdb, Clock: clk, Telemetry: tel,
		ClientID: "telemetry-ingestion/" + version})
}

// newWorkers — шина и входной поток. Подписки зарегистрированы к этому
// моменту (newStreams).
func newWorkers(raw *ingestionbus.RawConsumer, bus *kafka.Bus) []svc.Worker {
	return []svc.Worker{bus, raw}
}

// newGRPCServer — входящего контракта у конвейера нет: слушатель выключен
// независимо от grpc.addr, сервер нужен только порядку остановки svc.App.
func newGRPCServer(cfg config.Config, logger *slog.Logger) *grpcx.Server {
	c := cfg.GRPC
	c.Addr = ""
	return grpcx.NewServer(c, logger)
}
