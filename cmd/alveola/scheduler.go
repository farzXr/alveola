package main

import (
	"context"
	"time"

	adminrepo "alveola/internal/admin/adapter/repo"
	"alveola/internal/admin/app/keyshred"
	adminport "alveola/internal/admin/port"
	deviceport "alveola/internal/device/identity/port"
	runtimeport "alveola/internal/device/runtime/port"
	"alveola/internal/gateway/adapter/exportlink"
	"alveola/internal/gateway/adapter/httpin"
	identityport "alveola/internal/identity/port"
	monitoringport "alveola/internal/monitoring/port"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto/baokeys"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/msgbus/inproc"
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
	aggregationport "alveola/internal/telemetry/aggregation/port"
	tenantport "alveola/internal/tenant/port"
)

// Провайдеры модуля Scheduler (R1.5.1) — в своём файле: провайдеры
// заданий планировщика дополняют задачи этапа R1.5, и правки не
// пересекаются с провайдерами других модулей в providers.go.

// SchedulerJobs — очередь заданий модуля Scheduler в схеме scheduler
// (R1.5.1): периодические задания ставит лидер river — одна реплика из
// всех (решение Р-2; Kubernetes Lease — при выделении планировщика в
// отдельный Deployment, R2.5.6).
type SchedulerJobs struct{ *jobs.Client }

// SchedulerSources — порты владельцев данных, которые читает выгрузка
// данных организации (R1.5.2, FR-46) и обходит сага удаления (R1.5.3,
// FR-47).
type SchedulerSources struct {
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

// newSchedulerSources — порты владельцев данных для планировщика.
func newSchedulerSources(tenants tenantport.Tenant, devices deviceport.DeviceRegistry, rules monitoringport.MonitoringRules,
	notifications notificationport.Notifications, telemetry aggregationport.TelemetryAggregation,
	runtime runtimeport.DeviceRuntime, identity identityport.Identity, keys adminport.KeyDestruction,
	activity adminport.ActivityLog) SchedulerSources {
	return SchedulerSources{Tenants: tenants, Devices: devices, Rules: rules, Notifications: notifications, Telemetry: telemetry,
		Runtime: runtime, Identity: identity, Keys: keys, Activity: activity}
}

// newKeyDestruction — уничтожение ключей организации с записью в журнал
// аудита (модуль admin, R1.5.4; ключи в OpenBao — R2.1.4): шаг
// tenant_keys саги и alveola data replay-deletions.
func newKeyDestruction(pool *pg.Pool, clk clock.Clock, vault *baokeys.Store) adminport.KeyDestruction {
	// Пустой указатель — не пустой интерфейс: без хранилища в OpenBao
	// keyshred получает nil.
	var v keyshred.Vault
	if vault != nil {
		v = vault
	}
	return keyshred.New(pool, adminrepo.NewAuditRepo(pool), clk, v)
}

// newRelationsPurger — шаг саги «отношения в движке авторизации»
// (R1.5.3): при authz.engine=permify — удаление отношений организации в
// Permify; при встроенном движке отношений вне таблиц нет (шаг SKIPPED).
func newRelationsPurger(cfg config.Config) (datareq.RelationsPurger, error) {
	if cfg.Authz.Engine != "permify" {
		return nil, nil
	}
	client, err := permify.New(cfg.Permify, nil)
	if err != nil {
		return nil, err
	}
	return authzpurge.New(client), nil
}

// newSchedulerJobs собирает очередь планировщика: ограждение прогонов
// номером из scheduler.scheduler_runs (10k/02), отчёт о прогонах с
// метриками времени последнего успеха (10k/09, AL-SCHED-MISS),
// периодические задания (10k/03) — перечень проверяется здесь, при
// запуске: опечатка в расписании — отказ запуска, а не задание, которое
// молча не выполняется. Заявки на выгрузку (R1.5.2): подписка на
// tenant.data-request.created ставит задание, архивы — в бакете
// datalifecycle.bucket, сроки — наблюдатель с показателем
// AL-SCHED-FR47. Заявки на удаление (R1.5.3) — сага по владельцам
// данных; ключи организации (R1.5.4) — последним шагом, после записи в
// журнал уничтожений в том же бакете (key-destructions/). Журнал
// действий организаций (R2.7.1) — очистка по сроку хранения ролью И-15;
// удаление журнала организации — в шаге outbox саги.
func newSchedulerJobs(cfg config.Config, pool *pg.Pool, bus *inproc.Bus, src SchedulerSources, exports ExportBucket,
	clk clock.Clock, tel *otel.Telemetry) (*SchedulerJobs, error) {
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
	if exports.Bucket != nil {
		archives = schedulerobjstore.New(exports.Bucket)
		journal = schedulerobjstore.NewJournal(exports.Bucket)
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
	relations, err := newRelationsPurger(cfg)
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
	return &SchedulerJobs{c}, nil
}

// ExportBucket — бакет архивов выгрузки данных организации
// (datalifecycle.bucket); nil внутри — выгрузка не настроена.
type ExportBucket struct{ *objectstore.Bucket }

// newExportBucket открывает бакет архивов выгрузки: один клиент на процесс
// для планировщика (запись и удаление архивов) и Gateway (ссылки). Не
// задан — пустой: заявки на выгрузку переходят в FAILED с причиной, а
// читаются без ссылки. В dev бакет создаёт само приложение (RustFS из
// deploy/compose); в staging и prod — администратор (install.sh), а
// недоступность хранилища при запуске — предупреждение: остальной
// платформе оно не нужно.
func newExportBucket(cfg config.Config, tel *otel.Telemetry) (ExportBucket, error) {
	if cfg.DataLifecycle.Bucket == "" {
		tel.Logger.Info("выгрузка данных организации не настроена: datalifecycle.bucket не задан")
		return ExportBucket{}, nil
	}
	bucket, err := objectstore.Open(cfg.ObjectStore, cfg.DataLifecycle.Bucket)
	if err != nil {
		return ExportBucket{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if cfg.App.Env == "dev" {
		err = bucket.Create(ctx)
	} else {
		err = bucket.Check(ctx)
	}
	if err != nil {
		tel.Logger.Warn("выгрузка данных организации: бакет архивов недоступен", "bucket", cfg.DataLifecycle.Bucket, "err", err)
	}
	return ExportBucket{bucket}, nil
}

// newExportLinks — подписанные ссылки на архивы выгрузки для Gateway
// (R1.5.2): срок — datalifecycle.link_ttl. Без бакета — nil: заявки
// читаются без ссылки.
func newExportLinks(cfg config.Config, b ExportBucket) httpin.ExportLinks {
	if b.Bucket == nil {
		return nil
	}
	return exportlink.New(b.Bucket, cfg.DataLifecycle.LinkTTL)
}
