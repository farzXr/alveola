package main

import (
	"context"
	"errors"
	"log/slog"

	devicegrpc "alveola/internal/device/identity/adapter/grpcclient"
	monitoringassembly "alveola/internal/monitoring/adapter/assembly"
	monitoringbus "alveola/internal/monitoring/adapter/bus"
	monitoringgrpc "alveola/internal/monitoring/adapter/grpcin"
	"alveola/internal/monitoring/app/alerts"
	"alveola/internal/monitoring/port"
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
	tenantgrpc "alveola/internal/tenant/adapter/grpcclient"
)

// Значения, без которых сервис работал бы молча неверно или не ответил бы
// ни на один вызов: на внутрипроцессной шине он не получил бы ни одного
// показания, без Tenant не проверил бы предел правил, без Device Identity
// — принадлежность устройства.
var (
	errNoKafka   = errors.New("bus.driver: сервису нужна шина Kafka: показания и события приходят из неё")
	errNoTenant  = errors.New("services.tenant: обязательное значение: адрес модуля Tenant")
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

// newPool — свой пул под пользователем alveola_monitoring (R2.5.4): права —
// только на схему rules и журнал своих доставок.
func newPool(ctx context.Context, cfg config.Config, health *httpx.Health) (*pg.Pool, func(), error) {
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return nil, nil, err
	}
	health.AddCheck("postgres", pool.Ping)
	return pool, cleanup, nil
}

// newTenants — Tenant по gRPC: предел правил на устройство. В готовность
// не входит: отказ соседа не снимает реплику с балансировки.
func newTenants(cfg config.Config) (*tenantgrpc.Client, func(), error) {
	if cfg.Services.Tenant == "" {
		return nil, nil, errNoTenant
	}
	return tenantgrpc.Dial(cfg.Services.Tenant, cfg.GRPC)
}

// newDevices — Device Identity по gRPC: карточка устройства при создании
// правила. В готовность не входит.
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
// rules.outbox под ролью своей таблицы (И-18), а не общей И-3.
func newBus(cfg config.Config, pool *pg.Pool, clk clock.Clock, dlq *msgbus.FailedMessages, logger *slog.Logger) (*kafka.Bus, error) {
	if cfg.Bus.Driver != "kafka" {
		return nil, errNoKafka
	}
	opts, err := kafka.FromConfig(cfg.Kafka, "monitoring/"+version)
	if err != nil {
		return nil, err
	}
	opts.TablePrincipals = map[outbox.Table]string{monitoringassembly.Outbox: monitoringassembly.KafkaPrincipal}
	opts.ConsumerPrincipal = func(string) (string, bool) { return monitoringassembly.KafkaPrincipal, true }
	opts.Outbox.Role = pg.RoleRulesPublisher
	opts.DeadLetters = dlq
	opts.Logger = logger
	return kafka.New(pool, clk, opts)
}

// newJobs — очередь напоминаний в схеме rules (monitoringassembly.NewJobs).
func newJobs(pool *pg.Pool, logger *slog.Logger) (*jobs.Client, error) {
	return monitoringassembly.NewJobs(pool, logger)
}

// newAlerts — жизненный цикл тревог (monitoringassembly.Alerts).
func newAlerts(pool *pg.Pool, bus *kafka.Bus, q *jobs.Client, clk clock.Clock) (*alerts.Service, error) {
	return monitoringassembly.Alerts(pool, bus, q, clk)
}

// newRules — порт модуля (monitoringassembly.Rules) с Tenant и Device
// Identity по gRPC.
func newRules(pool *pg.Pool, bus *kafka.Bus, tenants *tenantgrpc.Client, devices *devicegrpc.Client,
	lifecycle *alerts.Service, clk clock.Clock) (port.MonitoringRules, error) {
	return monitoringassembly.Rules(pool, bus, tenants, devices, lifecycle, clk)
}

// newConsumers — подписки модуля, те же, что у монолита.
func newConsumers(lifecycle *alerts.Service, bus *kafka.Bus, clk clock.Clock,
	tel *otel.Telemetry) (*monitoringbus.Consumers, error) {
	return monitoringassembly.Consumers(lifecycle, bus, clk, tel)
}

// newWorkers — шина и очередь напоминаний. Подписки и исполнитель
// зарегистрированы к этому моменту (newConsumers, newAlerts).
func newWorkers(_ *monitoringbus.Consumers, bus *kafka.Bus, q *jobs.Client) []svc.Worker {
	return []svc.Worker{bus, q}
}

// newGRPCServer — контракт модуля для Gateway, планировщика и Tenant
// монолита и для сервиса агрегации (ListAlerts).
func newGRPCServer(cfg config.Config, rules port.MonitoringRules, logger *slog.Logger) (*grpcx.Server, error) {
	if cfg.GRPC.Addr == "" {
		return nil, errNoGRPC
	}
	s := grpcx.NewServer(cfg.GRPC, logger)
	monitoringgrpc.New(rules).Register(s.Registrar())
	return s, nil
}
