package main

import (
	"context"
	"errors"
	"log/slog"

	devicegrpc "alveola/internal/device/identity/adapter/grpcclient"
	monitoringgrpc "alveola/internal/monitoring/adapter/grpcclient"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/grpcx"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/kafka"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/svc"
	tenantassembly "alveola/internal/tenant/adapter/assembly"
	tenantbus "alveola/internal/tenant/adapter/bus"
	tenantgrpc "alveola/internal/tenant/adapter/grpcin"
	tenantapp "alveola/internal/tenant/app"
)

// Значения, без которых сервис работал бы молча неверно или не ответил бы
// ни на один вызов: на внутрипроцессной шине его события (участники,
// приглашения, статус организации, заявки на данные) не получил бы никто,
// без Device Identity и Monitoring & Rules удаление площадки не проверило
// бы, пуста ли она.
var (
	errNoKafka      = errors.New("bus.driver: сервису нужна шина Kafka: события модуля и проекции идут через неё")
	errNoDevices    = errors.New("services.devices: обязательное значение: адрес Device Identity")
	errNoMonitoring = errors.New("services.monitoring: обязательное значение: адрес Monitoring & Rules")
	errNoGRPC       = errors.New("grpc.addr: обязательное значение")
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

// newPool — свой пул под пользователем alveola_tenant (R2.5.6): права —
// схема tenants, журнал своих доставок и служебные роли модуля (И-5, И-6,
// И-7, И-24).
func newPool(ctx context.Context, cfg config.Config, health *httpx.Health) (*pg.Pool, func(), error) {
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return nil, nil, err
	}
	health.AddCheck("postgres", pool.Ping)
	return pool, cleanup, nil
}

// newCipher — ключ платформы: запечатанные токены приглашений и тела
// очереди неразобранных.
func newCipher(cfg config.Config) (*crypto.Cipher, error) { return crypto.FromConfig(cfg.Crypto) }

// newDeadLetters — строка очереди неразобранных рядом с топиком *.dlq.v1
// (R2.2.4); служебная роль И-7.
func newDeadLetters(pool *pg.Pool, cipher *crypto.Cipher, clk clock.Clock) (*msgbus.FailedMessages, error) {
	return msgbus.NewFailedMessages(pool, cipher, clk, nil)
}

// newBus — шина Kafka принципалом контекста: подписки модуля и публикатор
// tenants.outbox под ролью своей таблицы (И-24), а не общей И-3.
func newBus(cfg config.Config, pool *pg.Pool, clk clock.Clock, dlq *msgbus.FailedMessages, logger *slog.Logger) (*kafka.Bus, error) {
	if cfg.Bus.Driver != "kafka" {
		return nil, errNoKafka
	}
	opts, err := kafka.FromConfig(cfg.Kafka, "tenant/"+version)
	if err != nil {
		return nil, err
	}
	opts.TablePrincipals = map[outbox.Table]string{tenantassembly.Outbox: tenantassembly.KafkaPrincipal}
	opts.ConsumerPrincipal = func(string) (string, bool) { return tenantassembly.KafkaPrincipal, true }
	opts.Outbox.Role = pg.RoleTenantsPublisher
	opts.DeadLetters = dlq
	opts.Logger = logger
	return kafka.New(pool, clk, opts)
}

// newDevices — Device Identity по gRPC: устройства площадки перед её
// удалением (FR-59). В готовность не входит: отказ соседа не снимает
// реплику с балансировки.
func newDevices(cfg config.Config) (*devicegrpc.Client, func(), error) {
	if cfg.Services.Devices == "" {
		return nil, nil, errNoDevices
	}
	return devicegrpc.Dial(cfg.Services.Devices, cfg.GRPC)
}

// newRules — Monitoring & Rules по gRPC: правила площадки перед её
// удалением (FR-59). В готовность не входит.
func newRules(cfg config.Config) (*monitoringgrpc.Client, func(), error) {
	if cfg.Services.Monitoring == "" {
		return nil, nil, errNoMonitoring
	}
	return monitoringgrpc.Dial(cfg.Services.Monitoring, cfg.GRPC)
}

// newModule — модуль tenant (tenantassembly.Module) с соседями по gRPC.
func newModule(cfg config.Config, pool *pg.Pool, bus *kafka.Bus, cipher *crypto.Cipher, keys *crypto.TenantKeys,
	devices *devicegrpc.Client, rules *monitoringgrpc.Client, clk clock.Clock, logger *slog.Logger) (*tenantapp.Service, error) {
	return tenantassembly.Module(cfg, pool, bus, cipher, keys, devices, rules, clk, logger)
}

// newJobs — очередь заданий схемы tenants (tenantassembly.NewJobs).
func newJobs(pool *pg.Pool, s *tenantapp.Service, logger *slog.Logger) (*jobs.Client, error) {
	return tenantassembly.NewJobs(pool, s, logger)
}

// Projections — подписки проекций модуля; поле нужно, чтобы граф Wire
// зарегистрировал их до запуска шины.
type Projections struct {
	Rules   *tenantbus.Rules
	Devices *tenantbus.Devices
}

// newProjections — проекции занятого правилами и устройствами, те же, что у
// монолита.
func newProjections(pool *pg.Pool, bus *kafka.Bus) (Projections, error) {
	r, err := tenantassembly.RuleUsage(pool, bus)
	if err != nil {
		return Projections{}, err
	}
	d, err := tenantassembly.DeviceUsage(pool, bus)
	if err != nil {
		return Projections{}, err
	}
	return Projections{Rules: r, Devices: d}, nil
}

// newWorkers — шина и очередь заданий. Подписки и исполнители
// зарегистрированы к этому моменту (newProjections, newJobs).
func newWorkers(_ Projections, bus *kafka.Bus, q *jobs.Client) []svc.Worker {
	return []svc.Worker{bus, q}
}

// newGRPCServer — контракт модуля для Gateway, планировщика и сервисов.
// Регистрация, вход по приглашению, перечень организаций и блокировка
// оператором — без x-tenant-id (tenantgrpc.SystemMethods).
func newGRPCServer(cfg config.Config, s *tenantapp.Service, logger *slog.Logger) (*grpcx.Server, error) {
	if cfg.GRPC.Addr == "" {
		return nil, errNoGRPC
	}
	srv := grpcx.NewServer(cfg.GRPC, logger, grpcx.WithoutTenant(tenantgrpc.SystemMethods...))
	tenantgrpc.New(s).Register(srv.Registrar())
	return srv, nil
}
