// Package jobs — задания модуля scheduler в очереди river схемы scheduler
// (platform/jobs; 13a-technology-stack.md, раздел 5; решение Р-2):
// исполнители и периодические задания. Каждый прогон идёт через
// ограждение номером прогона (app/lease) — отчёт о прогонах и оповещение
// об их отсутствии опираются на эту запись.
package jobs

import (
	"context"
	"log/slog"
	"time"

	"alveola/internal/platform/jobs"
	"alveola/internal/scheduler/app/cleanup"
	"alveola/internal/scheduler/app/datareq"
	"alveola/internal/scheduler/app/lease"
	"alveola/internal/scheduler/app/schedule"
	"alveola/internal/scheduler/domain"
)

// Имена периодических заданий (10k/03, schedules): устойчивые
// идентификаторы расписаний river, метка job метрик и область
// ограждения.
const (
	// JobOutboxCleanup — очистка опубликованных записей outbox.
	JobOutboxCleanup = "outbox-cleanup"
	// JobDataRequestScan — подхват заявок без задания (R1.5.2).
	JobDataRequestScan = "data-request-scan"
	// JobDeadlineCheck — проверка сроков заявок по 152-ФЗ (R1.5.2).
	JobDeadlineCheck = "deadline-check"
	// JobExportExpiry — истечение архивов выгрузки (R1.5.2).
	JobExportExpiry = "export-expiry"
	// JobDataExport — исполнение заявки на выгрузку (имя прогона; область
	// ограждения — заявка).
	JobDataExport = "data-export"
	// JobDataDeletion — исполнение заявки на удаление (R1.5.3).
	JobDataDeletion = "data-deletion"
	// JobActivityRetention — очистка журнала действий организаций по
	// сроку хранения (R2.7.1).
	JobActivityRetention = "activity-retention"
)

// Расписания заявок (10k/03): подхват — каждые 15 минут, проверка сроков —
// ежедневно в 09:00 по Москве (рабочее время ответственного за
// соответствие), истечение архивов — ежечасно (срок архива — с точностью
// до часа).
var (
	DataRequestScanSchedule = domain.Every(15 * time.Minute)
	DeadlineCheckSchedule   = domain.Daily{Hour: 9, Minute: 0}
	ExportExpirySchedule    = domain.Every(time.Hour)
)

// ExportTimeout — предел одного прогона выгрузки: годовая история
// организации пишется в архив минутами (у river по умолчанию — минута).
const ExportTimeout = time.Hour

// OutboxCleanupSchedule — каждый день в 05:00 по Москве, в окне
// обслуживания 03:00–06:00 (10k/03, windowRule). Диаграмма 10k/03
// планирует очистку раз в неделю; ежедневно — потому что ingestion.outbox
// получает запись на каждое показание, и за неделю между запусками в ней
// копились бы миллионы строк сверх срока хранения.
var OutboxCleanupSchedule = domain.Daily{Hour: 5, Minute: 0}

// ActivityRetentionSchedule — каждый день в 05:30 по Москве, в том же
// окне обслуживания после очистки outbox: срок хранения журнала — сутки
// (срок истории тарифа), точнее суток удалять незачем.
var ActivityRetentionSchedule = domain.Daily{Hour: 5, Minute: 30}

// OutboxCleanupArgs — задание очистки опубликованных записей outbox.
type OutboxCleanupArgs struct{}

// Kind — тип задания river.
func (OutboxCleanupArgs) Kind() string { return "scheduler.outbox_cleanup" }

// OutboxCleanupWorker — исполнитель задания очистки.
type OutboxCleanupWorker struct {
	jobs.WorkerDefaults[OutboxCleanupArgs]
	guard   *lease.Guard
	cleanup *cleanup.Service
	logger  *slog.Logger
}

// Work — прогон очистки под ограждением. Ошибка — повтор river с
// отсрочкой; вытеснение более новым прогоном — успех (повторять нечего).
func (w *OutboxCleanupWorker) Work(ctx context.Context, _ *jobs.Job[OutboxCleanupArgs]) error {
	err := w.guard.WithFence(ctx, lease.Job{Name: JobOutboxCleanup}, func(ctx context.Context, _ lease.Fence) (domain.Stats, error) {
		stats, err := w.cleanup.Run(ctx)
		if err == nil && stats.Items > 0 {
			w.logger.InfoContext(ctx, "опубликованные записи outbox удалены", "count", stats.Items)
		}
		return stats, err
	})
	if lease.Fenced(err) {
		return nil
	}
	return err
}

// DataExportWorker — исполнитель заявки на выгрузку (R1.5.2).
type DataExportWorker struct {
	jobs.WorkerDefaults[datareq.ExportArgs]
	guard    *lease.Guard
	executor *datareq.Executor
}

// Timeout — предел прогона выгрузки.
func (w *DataExportWorker) Timeout(*jobs.Job[datareq.ExportArgs]) time.Duration { return ExportTimeout }

// Work — прогон выгрузки под ограждением; область ограждения — заявка.
// Последняя попытка задания переводит заявку при отказе в FAILED.
func (w *DataExportWorker) Work(ctx context.Context, j *jobs.Job[datareq.ExportArgs]) error {
	err := w.guard.WithFence(ctx, lease.Job{Name: JobDataExport, Key: JobDataExport + "/" + j.Args.RequestID.String()},
		func(ctx context.Context, f lease.Fence) (domain.Stats, error) {
			return w.executor.Export(ctx, j.Args, f, j.Attempt >= j.MaxAttempts)
		})
	if lease.Fenced(err) {
		return nil
	}
	return err
}

// DataDeletionWorker — исполнитель саги удаления данных организации
// (R1.5.3).
type DataDeletionWorker struct {
	jobs.WorkerDefaults[datareq.DeleteArgs]
	guard   *lease.Guard
	deleter *datareq.Deleter
}

// Timeout — предел прогона: удаление годовой истории в ClickHouse и
// обход владельцев данных — минуты.
func (w *DataDeletionWorker) Timeout(*jobs.Job[datareq.DeleteArgs]) time.Duration {
	return ExportTimeout
}

// Work — прогон саги под ограждением; область — заявка. Ожидание условия
// шага — отсрочка задания без траты попытки (jobs.Snooze).
func (w *DataDeletionWorker) Work(ctx context.Context, j *jobs.Job[datareq.DeleteArgs]) error {
	// Ожидание условия шага (тишина приёма, очередь организации) — не
	// отказ прогона: прогон успешен, задание откладывается.
	var notReady error
	err := w.guard.WithFence(ctx, lease.Job{Name: JobDataDeletion, Key: JobDataDeletion + "/" + j.Args.RequestID.String()},
		func(ctx context.Context, f lease.Fence) (domain.Stats, error) {
			stats, err := w.deleter.Delete(ctx, j.Args, f, j.Attempt >= j.MaxAttempts)
			if _, wait := datareq.NotReady(err); wait {
				notReady = err
				return stats, nil
			}
			return stats, err
		})
	if after, wait := datareq.NotReady(notReady); wait && err == nil {
		return jobs.Snooze(after)
	}
	if lease.Fenced(err) {
		return nil
	}
	return err
}

// DataRequestScanArgs — подхват заявок без задания.
type DataRequestScanArgs struct{}

// Kind — тип задания river.
func (DataRequestScanArgs) Kind() string { return "scheduler.data_request_scan" }

// DeadlineCheckArgs — проверка сроков заявок.
type DeadlineCheckArgs struct{}

// Kind — тип задания river.
func (DeadlineCheckArgs) Kind() string { return "scheduler.deadline_check" }

// ActivityRetentionArgs — очистка журнала действий организаций.
type ActivityRetentionArgs struct{}

// Kind — тип задания river.
func (ActivityRetentionArgs) Kind() string { return "scheduler.activity_retention" }

// ExportExpiryArgs — истечение архивов выгрузки.
type ExportExpiryArgs struct{}

// Kind — тип задания river.
func (ExportExpiryArgs) Kind() string { return "scheduler.export_expiry" }

// periodicWorker — периодическое задание без аргументов: прогон run под
// ограждением с именем задания.
type periodicWorker[T jobs.JobArgs] struct {
	jobs.WorkerDefaults[T]
	guard *lease.Guard
	name  string
	run   func(ctx context.Context, f lease.Fence) (domain.Stats, error)
}

// Work — прогон под ограждением; вытеснение — успех.
func (w *periodicWorker[T]) Work(ctx context.Context, _ *jobs.Job[T]) error {
	err := w.guard.WithFence(ctx, lease.Job{Name: w.name}, w.run)
	if lease.Fenced(err) {
		return nil
	}
	return err
}

// Deps — зависимости заданий модуля.
type Deps struct {
	Guard   *lease.Guard
	Cleanup *cleanup.Service
	// Requests — исполнитель заявок на выгрузку и удаление (R1.5.2).
	Requests *datareq.Executor
	// Deadlines — наблюдатель сроков заявок (R1.5.2).
	Deadlines *datareq.Monitor
	// Deletions — сага удаления данных организации (R1.5.3).
	Deletions *datareq.Deleter
	// Activity — очистка журнала действий организаций (R2.7.1).
	Activity *cleanup.Activity
	Logger   *slog.Logger
}

// Definitions — перечень периодических заданий модуля (10k/03).
func Definitions() *schedule.Registry {
	r := &schedule.Registry{}
	r.Register(schedule.Definition{Name: JobOutboxCleanup, Schedule: OutboxCleanupSchedule,
		Args: func() jobs.JobArgs { return OutboxCleanupArgs{} }})
	r.Register(schedule.Definition{Name: JobDataRequestScan, Schedule: DataRequestScanSchedule,
		Args: func() jobs.JobArgs { return DataRequestScanArgs{} }})
	r.Register(schedule.Definition{Name: JobDeadlineCheck, Schedule: DeadlineCheckSchedule,
		Args: func() jobs.JobArgs { return DeadlineCheckArgs{} }})
	r.Register(schedule.Definition{Name: JobExportExpiry, Schedule: ExportExpirySchedule,
		Args: func() jobs.JobArgs { return ExportExpiryArgs{} }})
	r.Register(schedule.Definition{Name: JobActivityRetention, Schedule: ActivityRetentionSchedule,
		Args: func() jobs.JobArgs { return ActivityRetentionArgs{} }})
	return r
}

// Register регистрирует исполнители и периодические задания в клиенте
// очереди схемы scheduler (до его запуска).
func Register(c *jobs.Client, defs *schedule.Registry, d Deps) error {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if err := jobs.Register(c, &OutboxCleanupWorker{guard: d.Guard, cleanup: d.Cleanup, logger: d.Logger}); err != nil {
		return err
	}
	if err := jobs.Register(c, &DataExportWorker{guard: d.Guard, executor: d.Requests}); err != nil {
		return err
	}
	if err := jobs.Register(c, &DataDeletionWorker{guard: d.Guard, deleter: d.Deletions}); err != nil {
		return err
	}
	if err := jobs.Register(c, &periodicWorker[DataRequestScanArgs]{guard: d.Guard, name: JobDataRequestScan,
		run: func(ctx context.Context, _ lease.Fence) (domain.Stats, error) { return d.Requests.Scan(ctx) }}); err != nil {
		return err
	}
	if err := jobs.Register(c, &periodicWorker[DeadlineCheckArgs]{guard: d.Guard, name: JobDeadlineCheck,
		run: func(ctx context.Context, _ lease.Fence) (domain.Stats, error) { return d.Deadlines.Run(ctx) }}); err != nil {
		return err
	}
	if err := jobs.Register(c, &periodicWorker[ExportExpiryArgs]{guard: d.Guard, name: JobExportExpiry,
		run: func(ctx context.Context, f lease.Fence) (domain.Stats, error) { return d.Requests.Expire(ctx, f) }}); err != nil {
		return err
	}
	if err := jobs.Register(c, &periodicWorker[ActivityRetentionArgs]{guard: d.Guard, name: JobActivityRetention,
		run: func(ctx context.Context, _ lease.Fence) (domain.Stats, error) {
			stats, err := d.Activity.Run(ctx)
			if err == nil && stats.Items > 0 {
				d.Logger.InfoContext(ctx, "записи журнала действий организаций с истёкшим сроком удалены", "count", stats.Items)
			}
			return stats, err
		}}); err != nil {
		return err
	}
	return defs.Install(c)
}
