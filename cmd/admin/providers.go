package main

import (
	"context"
	"errors"
	"log/slog"

	"alveola/internal/admin/adapter/alertmanager"
	adminassembly "alveola/internal/admin/adapter/assembly"
	adminbus "alveola/internal/admin/adapter/bus"
	admingrpc "alveola/internal/admin/adapter/grpcin"
	"alveola/internal/admin/app/activity"
	"alveola/internal/admin/app/health"
	"alveola/internal/admin/port"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/baokeys"
	"alveola/internal/platform/grpcx"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/kafka"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/svc"
	tenantgrpc "alveola/internal/tenant/adapter/grpcclient"
)

// Значения, без которых сервис работал бы молча неверно или не ответил бы
// ни на один вызов: на внутрипроцессной шине журнал действий организаций не
// получил бы ни одной записи, без Tenant журнал операторов не записал бы
// название организации, а журнал действий — срок хранения по тарифу.
var (
	errNoKafka  = errors.New("bus.driver: сервису нужна шина Kafka: записи журнала действий приходят из неё")
	errNoTenant = errors.New("services.tenant: обязательное значение: адрес модуля Tenant")
	errNoGRPC   = errors.New("grpc.addr: обязательное значение")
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

// newPool — свой пул под пользователем alveola_admin (R2.5.6): права —
// схема audit через роли журнала (И-9 и запись журнала операторов), ключи
// организаций (И-14), журнал своих доставок, очередь неразобранных (И-7).
func newPool(ctx context.Context, cfg config.Config, h *httpx.Health) (*pg.Pool, func(), error) {
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return nil, nil, err
	}
	h.AddCheck("postgres", pool.Ping)
	return pool, cleanup, nil
}

// newCipher — шифрование тел очереди неразобранных ключом платформы.
func newCipher(cfg config.Config) (*crypto.Cipher, error) { return crypto.FromConfig(cfg.Crypto) }

// newDeadLetters — строка очереди неразобранных рядом с топиком *.dlq.v1
// (R2.2.4); служебная роль И-7.
func newDeadLetters(pool *pg.Pool, cipher *crypto.Cipher, clk clock.Clock) (*msgbus.FailedMessages, error) {
	return msgbus.NewFailedMessages(pool, cipher, clk, nil)
}

// newBus — шина Kafka принципалом контекста: только подписки, своей
// исходящей таблицы у модуля нет.
func newBus(cfg config.Config, pool *pg.Pool, clk clock.Clock, dlq *msgbus.FailedMessages, logger *slog.Logger) (*kafka.Bus, error) {
	if cfg.Bus.Driver != "kafka" {
		return nil, errNoKafka
	}
	opts, err := kafka.FromConfig(cfg.Kafka, "admin/"+version)
	if err != nil {
		return nil, err
	}
	opts.ConsumerPrincipal = func(string) (string, bool) { return adminassembly.KafkaPrincipal, true }
	opts.DeadLetters = dlq
	opts.Logger = logger
	return kafka.New(pool, clk, opts)
}

// newTenants — Tenant по gRPC: название организации и тариф. В готовность
// не входит: отказ соседа не снимает реплику с балансировки.
func newTenants(cfg config.Config) (*tenantgrpc.Client, func(), error) {
	if cfg.Services.Tenant == "" {
		return nil, nil, errNoTenant
	}
	return tenantgrpc.Dial(cfg.Services.Tenant, cfg.GRPC)
}

// newAdmin — журнал операторов (adminassembly.Admin).
func newAdmin(pool *pg.Pool, keys *crypto.TenantKeys, tenants *tenantgrpc.Client, clk clock.Clock,
	tel *otel.Telemetry) (port.PlatformAdmin, error) {
	return adminassembly.Admin(pool, keys, tenants, clk, tel)
}

// newActivityLog — журнал действий организации (adminassembly.ActivityLog).
func newActivityLog(pool *pg.Pool, tenants *tenantgrpc.Client, clk clock.Clock, logger *slog.Logger) *activity.Service {
	return adminassembly.ActivityLog(pool, tenants, clk, logger)
}

// newActivity — подписки журнала действий (adminassembly.Activity).
func newActivity(s *activity.Service, bus *kafka.Bus) (*adminbus.Activity, error) {
	return adminassembly.Activity(s, bus)
}

// newHealth — сводка состояния платформы (adminassembly.Health).
func newHealth(cfg config.Config, pool *pg.Pool, clk clock.Clock) *health.Service {
	return adminassembly.Health(cfg, pool, clk)
}

// newKeys — уничтожение ключей организации (adminassembly.KeyDestruction).
func newKeys(pool *pg.Pool, clk clock.Clock, vault *baokeys.Store) port.KeyDestruction {
	return adminassembly.KeyDestruction(pool, clk, vault)
}

// newWorkers — шина. Подписки зарегистрированы к этому моменту (newActivity).
func newWorkers(_ *adminbus.Activity, bus *kafka.Bus) []svc.Worker { return []svc.Worker{bus} }

// newGRPCServer — контракт модуля для Gateway и планировщика. Журнал
// операторов и сводка состояния — без x-tenant-id (admingrpc.SystemMethods):
// у действий оператора на уровне платформы организации нет.
func newGRPCServer(cfg config.Config, admin port.PlatformAdmin, act *activity.Service, h *health.Service,
	keys port.KeyDestruction, logger *slog.Logger) (*grpcx.Server, error) {
	if cfg.GRPC.Addr == "" {
		return nil, errNoGRPC
	}
	s := grpcx.NewServer(cfg.GRPC, logger, grpcx.WithoutTenant(admingrpc.SystemMethods...))
	admingrpc.New(admingrpc.Deps{Admin: admin, Activity: act, Health: h, Keys: keys}).Register(s.Registrar())
	return s, nil
}

// newOps — служебный слушатель: зонды, метрики и вебхук Alertmanager
// (R1.7.2): оповещения с меткой status_page — инциденты сводки состояния.
// Источник — Alertmanager пространства имён observability. Без
// status.webhook_token вебхука нет.
func newOps(cfg config.Config, tel *otel.Telemetry, hc *httpx.Health, h *health.Service) *httpx.Server {
	var routes []svc.Route
	if token := cfg.Status.WebhookToken.Reveal(); token != "" {
		routes = append(routes, svc.Route{Pattern: "POST " + alertmanager.Path,
			Handler: alertmanager.Handler(h, token, tel.Logger)})
	}
	return svc.NewOpsWith(cfg, tel, hc, routes)
}
