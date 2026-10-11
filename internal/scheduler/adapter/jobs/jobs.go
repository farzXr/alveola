// Package jobs — задания модуля scheduler в очереди river схемы scheduler
// (platform/jobs; 13a-technology-stack.md, раздел 5; решение Р-2):
// исполнители и периодические задания. Каждый прогон идёт через
// ограждение номером прогона (app/lease) — отчёт о прогонах и оповещение
// об их отсутствии опираются на эту запись.
package jobs

import (
	"context"
	"log/slog"

	"alveola/internal/platform/jobs"
	"alveola/internal/scheduler/app/cleanup"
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
)

// OutboxCleanupSchedule — каждый день в 05:00 по Москве, в окне
// обслуживания 03:00–06:00 (10k/03, windowRule). Диаграмма 10k/03
// планирует очистку раз в неделю; ежедневно — потому что ingestion.outbox
// получает запись на каждое показание, и за неделю между запусками в ней
// копились бы миллионы строк сверх срока хранения.
var OutboxCleanupSchedule = domain.Daily{Hour: 5, Minute: 0}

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

// Deps — зависимости заданий модуля.
type Deps struct {
	Guard   *lease.Guard
	Cleanup *cleanup.Service
	Logger  *slog.Logger
}

// Definitions — перечень периодических заданий модуля (10k/03). Задачи
// R1.5.2–R1.5.5 дополняют его.
func Definitions() *schedule.Registry {
	r := &schedule.Registry{}
	r.Register(schedule.Definition{Name: JobOutboxCleanup, Schedule: OutboxCleanupSchedule,
		Args: func() jobs.JobArgs { return OutboxCleanupArgs{} }})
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
	return defs.Install(c)
}
