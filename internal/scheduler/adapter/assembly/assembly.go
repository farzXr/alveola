// Package assembly — сборка модуля Scheduler, общая у монолита и сервиса
// scheduler (R2.5.6): очередь заданий схемы scheduler с ограждением прогонов,
// отчётом о прогонах, периодическими заданиями, заявками на выгрузку и
// сагой удаления данных организации, и подписка tenant.status.changed (срок
// хранения показаний по тарифу). Порты владельцев данных — Sources: в
// монолите модули в процессе, в сервисе — gRPC-клиенты. cmd/ решает, какой
// процесс её запускает; состав один.
package assembly

import (
	"context"
	"log/slog"
	"time"

	adminport "alveola/internal/admin/port"
	deviceport "alveola/internal/device/identity/port"
	runtimeport "alveola/internal/device/runtime/port"
	identityport "alveola/internal/identity/port"
	monitoringport "alveola/internal/monitoring/port"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/objectstore"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
	"alveola/internal/scheduler/adapter/authzpurge"
	schedulerbus "alveola/internal/scheduler/adapter/bus"
	schedulerjobs "alveola/internal/scheduler/adapter/jobs"
	schedulerobjstore "alveola/internal/scheduler/adapter/objstore"
	schedulerrepo "alveola/internal/scheduler/adapter/repo"
	"alveola/internal/scheduler/app/cleanup"
	"alveola/internal/scheduler/app/datareq"
	"alveola/internal/scheduler/app/lease"
	"alveola/internal/scheduler/app/report"
	"alveola/internal/scheduler/app/retention"
	aggregationport "alveola/internal/telemetry/aggregation/port"
	tenantport "alveola/internal/tenant/port"
)

// KafkaPrincipal — принципал контекста в Kafka (deploy/staging/kafka-users.yaml):
// чтение tenant.data-request.created и tenant.status.changed, группы с
// префиксом scheduler.
const KafkaPrincipal = "scheduler"

// Sources — порты владельцев данных, которые читает выгрузка данных
// организации (R1.5.2, FR-46) и обходит сага удаления (R1.5.3, FR-47).
type Sources struct {
	Tenants       tenantport.Tenant
	Devices       deviceport.DeviceRegistry
	Rules         monitoringport.MonitoringRules
	Notifications notificationport.Notifications
	Telemetry     aggregationport.TelemetryAggregation
	// Runtime — команды устройствам (R1.5.3).
	Runtime runtimeport.DeviceRuntime
	// Identity — учётные записи и профили (R1.5.3).
	Identity identityport.Identity
	// Keys — уничтожение ключей организации (модуль admin, R1.5.4).
	Keys adminport.KeyDestruction
	// Activity — журнал действий организации (модуль admin, R2.7.1):
	// выгрузка организации и субъекта.
	Activity adminport.ActivityLog
}

// Retention — подписка на tenant.status.changed (R0.6.5): срок хранения
// существующих показаний приводится к сроку тарифа организации (решение
// Р-7) через порт Telemetry Aggregation. Регистрируется до запуска шины.
func Retention(tenants tenantport.Tenant, telemetry aggregationport.TelemetryAggregation, bus msgbus.Subscriber,
	logger *slog.Logger) (*schedulerbus.TenantStatus, error) {
	c := schedulerbus.NewTenantStatus(retention.New(tenants, telemetry, logger))
	if err := bus.Subscribe(c.Subscription()); err != nil {
		return nil, err
	}
	return c, nil
}

// relationsPurger — шаг саги «отношения в движке авторизации» (R1.5.3):
// при authz.engine=permify — удаление отношений организации в Permify
// (правило записи /data/delete — только учётной записи планировщика,
// R2.5.6); при встроенном движке отношений вне таблиц нет (шаг SKIPPED).
func relationsPurger(cfg config.Config) (datareq.RelationsPurger, error) {
	if cfg.Authz.Engine != "permify" {
		return nil, nil //nolint:nilnil // nil — шага нет
	}
	client, err := permify.New(cfg.Permify, nil)
	if err != nil {
		return nil, err
	}
	return authzpurge.New(client), nil
}

// Jobs собирает очередь планировщика: ограждение прогонов номером из
// scheduler.scheduler_runs (10k/02), отчёт о прогонах с метриками времени
// последнего успеха (10k/09, AL-SCHED-MISS), периодические задания (10k/03)
// — перечень проверяется при запуске: опечатка в расписании — отказ
// запуска, а не задание, которое молча не выполняется. Заявки на выгрузку
// (R1.5.2): подписка на tenant.data-request.created ставит задание, архивы
// — в бакете datalifecycle.bucket (nil — выгрузка не настроена), сроки —
// наблюдатель с показателем AL-SCHED-FR47. Заявки на удаление (R1.5.3) —
// сага по владельцам данных; ключи организации (R1.5.4) — последним шагом,
// после записи в журнал уничтожений в том же бакете (key-destructions/).
// Журнал действий организаций (R2.7.1) — очистка по сроку хранения ролью
// И-15; удаление журнала организации — в шаге outbox саги.
func Jobs(cfg config.Config, pool *pg.Pool, bus msgbus.Subscriber, src Sources, bucket *objectstore.Bucket,
	clk clock.Clock, tel *otel.Telemetry) (*jobs.Client, error) {
	defs := schedulerjobs.Definitions()
	if err := defs.Validate(); err != nil {
		return nil, err
	}
	runs := schedulerrepo.NewRuns(pool)
	reporter, err := report.New(runs, defs.Jobs(), clk, tel.MeterProvider, tel.Logger)
	if err != nil {
		return nil, err
	}
	c, err := jobs.New(pool, jobs.Config{Schema: "scheduler", Logger: tel.Logger})
	if err != nil {
		return nil, err
	}
	planner := datareq.NewPlanner(pool.InPlatformTx, c)
	if err := bus.Subscribe(schedulerbus.NewDataRequests(planner).Subscription()); err != nil {
		return nil, err
	}
	var (
		archives datareq.Archives
		journal  datareq.KeyJournal
	)
	if bucket != nil {
		archives = schedulerobjstore.New(bucket)
		journal = schedulerobjstore.NewJournal(bucket)
	}
	executor := datareq.NewExecutor(datareq.ExecutorDeps{
		Tenants: src.Tenants,
		Exporter: datareq.NewExporter(datareq.Sources{Tenants: src.Tenants, Devices: src.Devices, Rules: src.Rules,
			Notifications: src.Notifications, Telemetry: src.Telemetry, Activity: src.Activity}),
		Archives: archives, ExportTTL: cfg.DataLifecycle.ExportTTL, Planner: planner, Clock: clk, Logger: tel.Logger,
	})
	monitor, err := datareq.NewMonitor(src.Tenants, clk, tel.MeterProvider, tel.Logger)
	if err != nil {
		return nil, err
	}
	relations, err := relationsPurger(cfg)
	if err != nil {
		return nil, err
	}
	deleter := datareq.NewDeleter(datareq.Owners{
		Tenants: src.Tenants, Devices: src.Devices, Runtime: src.Runtime, Telemetry: src.Telemetry, Rules: src.Rules,
		Notifications: src.Notifications, Identity: src.Identity, Relations: relations, Archives: archives,
		Outbox: schedulerrepo.NewOutboxEraser(pool), Keys: src.Keys, Journal: journal,
	}, cfg.DataLifecycle.QuietPeriod, clk, tel.Logger)
	guard := lease.New(runs, cfg.App.InstanceID, clk, reporter)
	if err := schedulerjobs.Register(c, defs, schedulerjobs.Deps{
		Guard:     guard,
		Cleanup:   cleanup.New(schedulerrepo.NewOutboxPurger(pool), nil, clk),
		Requests:  executor,
		Deadlines: monitor,
		Deletions: deleter,
		Activity:  cleanup.NewActivity(schedulerrepo.NewActivityPurger(pool)),
		Logger:    tel.Logger,
	}); err != nil {
		return nil, err
	}
	return c, nil
}

// ExportBucket открывает бакет архивов выгрузки (datalifecycle.bucket):
// планировщик пишет и удаляет архивы, Gateway подписывает ссылки. Не задан
// — nil: заявки на выгрузку переходят в FAILED с причиной, а читаются без
// ссылки. В dev бакет создаёт само приложение (RustFS из deploy/compose); в
// staging и prod — администратор (install.sh), а недоступность хранилища
// при запуске — предупреждение: остальной платформе оно не нужно.
func ExportBucket(cfg config.Config, logger *slog.Logger) (*objectstore.Bucket, error) {
	if cfg.DataLifecycle.Bucket == "" {
		logger.Info("выгрузка данных организации не настроена: datalifecycle.bucket не задан")
		return nil, nil //nolint:nilnil // nil — выгрузка не настроена
	}
	bucket, err := objectstore.Open(cfg.ObjectStore, cfg.DataLifecycle.Bucket)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if cfg.App.Env == "dev" {
		err = bucket.Create(ctx)
	} else {
		err = bucket.Check(ctx)
	}
	if err != nil {
		logger.Warn("выгрузка данных организации: бакет архивов недоступен", "bucket", cfg.DataLifecycle.Bucket, "err", err)
	}
	return bucket, nil
}
