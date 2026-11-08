package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	admingrpc "alveola/internal/admin/adapter/grpcclient"
	devicegrpc "alveola/internal/device/identity/adapter/grpcclient"
	runtimegrpc "alveola/internal/device/runtime/adapter/grpcclient"
	identitygrpc "alveola/internal/identity/adapter/grpcclient"
	monitoringgrpc "alveola/internal/monitoring/adapter/grpcclient"
	notificationgrpc "alveola/internal/notification/adapter/grpcclient"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/grpcx"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/leader"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/kafka"
	"alveola/internal/platform/objectstore"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/svc"
	schedulerassembly "alveola/internal/scheduler/adapter/assembly"
	schedulerbus "alveola/internal/scheduler/adapter/bus"
	aggregationgrpc "alveola/internal/telemetry/aggregation/adapter/grpcclient"
	tenantgrpc "alveola/internal/tenant/adapter/grpcclient"
)

// errNoKafka — на внутрипроцессной шине планировщик не получил бы ни одной
// заявки на данные и ни одной смены тарифа.
var errNoKafka = errors.New("bus.driver: сервису нужна шина Kafka: заявки на данные и смены тарифа приходят из неё")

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

// newPool — свой пул под пользователем alveola_scheduler (R2.5.6): права —
// схема scheduler, журнал своих доставок, очередь неразобранных (И-7) и
// служебные роли очистки (И-12, И-13, И-15).
func newPool(ctx context.Context, cfg config.Config, health *httpx.Health) (*pg.Pool, func(), error) {
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return nil, nil, err
	}
	health.AddCheck("postgres", pool.Ping)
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
	opts, err := kafka.FromConfig(cfg.Kafka, "scheduler/"+version)
	if err != nil {
		return nil, err
	}
	opts.ConsumerPrincipal = func(string) (string, bool) { return schedulerassembly.KafkaPrincipal, true }
	opts.DeadLetters = dlq
	opts.Logger = logger
	return kafka.New(pool, clk, opts)
}

// Clients — владельцы данных по gRPC. В готовность не входят: отказ соседа
// не снимает реплику с балансировки, а задание с его шагом повторит river.
type Clients struct {
	Tenants       *tenantgrpc.Client
	Devices       *devicegrpc.Client
	Rules         *monitoringgrpc.Client
	Notifications *notificationgrpc.Client
	Telemetry     *aggregationgrpc.Client
	Runtime       *runtimegrpc.Client
	Identity      *identitygrpc.Client
	Admin         *admingrpc.Client
}

// newClients — соединения со всеми владельцами данных: без любого из них
// сага удаления не прошла бы свой шаг, поэтому все адреса обязательны.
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
	dial := func(key, addr string, f func(string, config.GRPC) (func(), error)) error {
		if addr == "" {
			return fmt.Errorf("services.%s: обязательное значение: адрес владельца данных", key)
		}
		closeConn, err := f(addr, cfg.GRPC)
		if err != nil {
			return err
		}
		closers = append(closers, closeConn)
		return nil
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
		{"devices", s.Devices, func(a string, g config.GRPC) (cl func(), err error) {
			c.Devices, cl, err = devicegrpc.Dial(a, g)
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
		{"device_runtime", s.DeviceRuntime, func(a string, g config.GRPC) (cl func(), err error) {
			c.Runtime, cl, err = runtimegrpc.Dial(a, g)
			return
		}},
		{"identity", s.Identity, func(a string, g config.GRPC) (cl func(), err error) {
			c.Identity, cl, err = identitygrpc.Dial(a, g)
			return
		}},
		{"admin", s.Admin, func(a string, g config.GRPC) (cl func(), err error) { c.Admin, cl, err = admingrpc.Dial(a, g); return }},
	}
	for _, st := range steps {
		if err := dial(st.key, st.addr, st.f); err != nil {
			closeAll()
			return Clients{}, nil, err
		}
	}
	return c, closeAll, nil
}

// newSources — порты владельцев данных для заданий планировщика.
func newSources(c Clients) schedulerassembly.Sources {
	return schedulerassembly.Sources{Tenants: c.Tenants, Devices: c.Devices, Rules: c.Rules,
		Notifications: c.Notifications, Telemetry: c.Telemetry, Runtime: c.Runtime, Identity: c.Identity,
		Keys: c.Admin, Activity: c.Admin}
}

// Bucket — бакет архивов выгрузки; nil внутри — выгрузка не настроена.
type Bucket struct{ *objectstore.Bucket }

// newBucket — бакет архивов выгрузки (schedulerassembly.ExportBucket).
func newBucket(cfg config.Config, logger *slog.Logger) (Bucket, error) {
	b, err := schedulerassembly.ExportBucket(cfg, logger)
	return Bucket{b}, err
}

// newJobs — очередь планировщика (schedulerassembly.Jobs).
func newJobs(cfg config.Config, pool *pg.Pool, bus *kafka.Bus, src schedulerassembly.Sources, b Bucket,
	clk clock.Clock, tel *otel.Telemetry) (*jobs.Client, error) {
	return schedulerassembly.Jobs(cfg, pool, bus, src, b.Bucket, clk, tel)
}

// newRetention — подписка tenant.status.changed (schedulerassembly.Retention).
func newRetention(c Clients, bus *kafka.Bus, logger *slog.Logger) (*schedulerbus.TenantStatus, error) {
	return schedulerassembly.Retention(c.Tenants, c.Telemetry, bus, logger)
}

// Active — очередь заданий, работающая только у активной реплики.
type Active struct{ svc.Worker }

// newActive — очередь под арендой Kubernetes Lease (leader.lease, R2.5.6,
// G1-77): периодические задания, заявки на данные и сагу выполняет одна
// реплика из всех, остальные ждут аренды. Подписки шины работают на
// каждой реплике: задание заявки ставится в очередь в базе, и его берёт
// активная. Без leader.lease — очередь сама (лидера выбирает river), как в
// процессе serve.
func newActive(cfg config.Config, q *jobs.Client, tel *otel.Telemetry) (Active, error) {
	if cfg.Leader.Lease == "" {
		return Active{q}, nil
	}
	client, err := leader.InCluster()
	if err != nil {
		return Active{}, err
	}
	e, err := leader.New(client, leader.Options{Namespace: cfg.Leader.Namespace, Name: cfg.Leader.Lease,
		Identity: cfg.App.InstanceID, Logger: tel.Logger, Meter: tel.MeterProvider}, q)
	if err != nil {
		return Active{}, err
	}
	return Active{e}, nil
}

// newWorkers — шина и очередь под арендой. Подписки зарегистрированы к
// этому моменту (newJobs, newRetention).
func newWorkers(_ *schedulerbus.TenantStatus, bus *kafka.Bus, active Active) []svc.Worker {
	return []svc.Worker{bus, active}
}

// newGRPCServer — у планировщика входящего контракта нет: слушатель с
// пустым grpc.addr выключен и только ждёт остановки.
func newGRPCServer(cfg config.Config, logger *slog.Logger) *grpcx.Server {
	g := cfg.GRPC
	g.Addr = ""
	return grpcx.NewServer(g, logger)
}
