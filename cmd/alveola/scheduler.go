package main

import (
	adminassembly "alveola/internal/admin/adapter/assembly"
	adminport "alveola/internal/admin/port"
	deviceport "alveola/internal/device/identity/port"
	runtimeport "alveola/internal/device/runtime/port"
	"alveola/internal/gateway/adapter/exportlink"
	"alveola/internal/gateway/adapter/httpin"
	identityport "alveola/internal/identity/port"
	monitoringport "alveola/internal/monitoring/port"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto/baokeys"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/objectstore"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
	schedulerassembly "alveola/internal/scheduler/adapter/assembly"
	aggregationport "alveola/internal/telemetry/aggregation/port"
	tenantport "alveola/internal/tenant/port"
)

// Провайдеры модуля Scheduler (R1.5.1) — в своём файле; сборка —
// internal/scheduler/adapter/assembly, общая с сервисом scheduler (R2.5.6).

// SchedulerJobs — очередь заданий модуля Scheduler в схеме scheduler
// (R1.5.1): периодические задания ставит лидер river — одна реплика из
// всех (решение Р-2). В сервисе scheduler активную реплику выбирает
// Kubernetes Lease (R2.5.6).
type SchedulerJobs struct{ *jobs.Client }

// SchedulerSources — порты владельцев данных для планировщика.
type SchedulerSources = schedulerassembly.Sources

// newSchedulerSources — порты владельцев данных для планировщика.
func newSchedulerSources(tenants tenantport.Tenant, devices deviceport.DeviceRegistry, rules monitoringport.MonitoringRules,
	notifications notificationport.Notifications, telemetry aggregationport.TelemetryAggregation,
	runtime runtimeport.DeviceRuntime, identity identityport.Identity, keys adminport.KeyDestruction,
	activity adminport.ActivityLog) SchedulerSources {
	return SchedulerSources{Tenants: tenants, Devices: devices, Rules: rules, Notifications: notifications, Telemetry: telemetry,
		Runtime: runtime, Identity: identity, Keys: keys, Activity: activity}
}

// newKeyDestruction — уничтожение ключей организации с записью в журнал
// аудита (adminassembly.KeyDestruction): шаг tenant_keys саги и alveola
// data replay-deletions.
func newKeyDestruction(pool *pg.Pool, clk clock.Clock, vault *baokeys.Store) adminport.KeyDestruction {
	return adminassembly.KeyDestruction(pool, clk, vault)
}

// newSchedulerJobs — очередь планировщика (schedulerassembly.Jobs).
func newSchedulerJobs(cfg config.Config, pool *pg.Pool, bus EventBus, src SchedulerSources, exports ExportBucket,
	clk clock.Clock, tel *otel.Telemetry) (*SchedulerJobs, error) {
	c, err := schedulerassembly.Jobs(cfg, pool, bus, src, exports.Bucket, clk, tel)
	if err != nil {
		return nil, err
	}
	return &SchedulerJobs{c}, nil
}

// ExportBucket — бакет архивов выгрузки данных организации
// (datalifecycle.bucket); nil внутри — выгрузка не настроена.
type ExportBucket struct{ *objectstore.Bucket }

// newExportBucket — бакет архивов выгрузки (schedulerassembly.ExportBucket):
// один клиент на процесс для планировщика и Gateway.
func newExportBucket(cfg config.Config, tel *otel.Telemetry) (ExportBucket, error) {
	b, err := schedulerassembly.ExportBucket(cfg, tel.Logger)
	return ExportBucket{b}, err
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
