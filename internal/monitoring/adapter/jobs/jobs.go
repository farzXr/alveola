// Package jobs — исполнители заданий модуля monitoring в очереди river
// схемы rules (platform/jobs; 13a-technology-stack.md, раздел 5).
package jobs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"alveola/internal/monitoring/app/alerts"
	"alveola/internal/monitoring/app/repeat"
	"alveola/internal/platform/jobs"
)

// RepeatWorker — исполнитель напоминаний (10c/11, Scheduler.Work).
type RepeatWorker struct {
	jobs.WorkerDefaults[repeat.Args]
	svc *alerts.Service
}

// Work отправляет напоминание: проверка состояния тревоги под
// блокировкой строки, запись AlertTriggered с очередным номером повтора,
// следующее задание и завершение этого — в одной транзакции
// (alerts.Service.Remind). Ошибка — повтор задания river с отсрочкой.
func (w *RepeatWorker) Work(ctx context.Context, job *jobs.Job[repeat.Args]) error {
	return w.svc.Remind(ctx, job.Args.TenantID, job.Args.AlertID, job.Args.ExpectedRepeatIndex,
		func(tx pgx.Tx) error { return jobs.CompleteTx(ctx, tx, job) })
}

// Register регистрирует исполнитель напоминаний в клиенте очереди схемы
// rules (до его запуска).
func Register(c *jobs.Client, svc *alerts.Service) error {
	return jobs.Register(c, &RepeatWorker{svc: svc})
}
