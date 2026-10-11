// Package jobs — фоновые задания модуля tenant в очереди river схемы
// tenants (platform/jobs; 13a-technology-stack.md, раздел 5).
package jobs

import (
	"context"
	"time"

	"alveola/internal/platform/jobs"
	"alveola/internal/tenant/app/trial"
)

// TrialExpiryArgs — задание окончания пробного периода (FR-42).
type TrialExpiryArgs struct{}

// Kind — тип задания river.
func (TrialExpiryArgs) Kind() string { return "tenant_trial_expiry" }

// TrialExpiryInterval — период запуска: окончание пробного периода
// наступает с точностью до часа. Пробный период исчисляется сутками, и
// час задержки перехода в «ожидает оплаты» не меняет для клиента ничего,
// а частый перебор реестра — лишняя нагрузка.
const TrialExpiryInterval = time.Hour

// TrialExpiryWorker — исполнитель задания.
type TrialExpiryWorker struct {
	jobs.WorkerDefaults[TrialExpiryArgs]
	svc *trial.Service
}

// Work переводит организации с истёкшим пробным периодом в
// PENDING_PAYMENT. Ошибка — повтор задания river с отсрочкой.
func (w *TrialExpiryWorker) Work(ctx context.Context, _ *jobs.Job[TrialExpiryArgs]) error {
	_, err := w.svc.ExpireTrials(ctx)
	return err
}

// Register регистрирует исполнитель и периодическое задание в клиенте
// очереди схемы tenants (до его запуска). Задание ставит только лидер
// очереди — одна реплика из всех.
func Register(c *jobs.Client, svc *trial.Service) error {
	if err := jobs.Register(c, &TrialExpiryWorker{svc: svc}); err != nil {
		return err
	}
	return c.Periodic(jobs.Every(TrialExpiryInterval, "tenant_trial_expiry",
		func() jobs.JobArgs { return TrialExpiryArgs{} }))
}
