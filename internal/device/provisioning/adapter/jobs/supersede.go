// Package jobs — фоновые задания модуля device/provisioning в очереди
// river схемы devices (platform/jobs; R1.1.6).
package jobs

import (
	"context"
	"time"

	"alveola/internal/platform/jobs"
)

// Superseder — шаг 5 ротации (pki.Rotator.SupersedeDue).
type Superseder interface {
	SupersedeDue(ctx context.Context) (revoked int, expired int64, err error)
}

// SupersedeArgs — задание окна перекрытия ротации (10f/03,
// step5OwnerRule): отзыв прежних сертификатов с причиной SUPERSEDED и
// отметка истёкших.
type SupersedeArgs struct{}

// Kind — тип задания river.
func (SupersedeArgs) Kind() string { return "provisioning_supersede" }

// SupersedeInterval — период задания: раз в час (10f/03: «задание
// планировщика, выполняемое раз в час»). Подтверждение нового
// сертификата переносит конец окна на момент подтверждения, и прежний
// отзывается не позже чем через час после переключения устройства.
const SupersedeInterval = time.Hour

// SupersedeWorker — исполнитель задания.
type SupersedeWorker struct {
	jobs.WorkerDefaults[SupersedeArgs]
	svc Superseder
}

// Work выполняет шаг 5. Ошибка (центр или брокер недоступны) — повтор
// задания river с отсрочкой; уже отозванные при повторе не меняются.
func (w *SupersedeWorker) Work(ctx context.Context, _ *jobs.Job[SupersedeArgs]) error {
	_, _, err := w.svc.SupersedeDue(ctx)
	return err
}

// Register регистрирует исполнитель и периодическое задание в клиенте
// очереди схемы devices (до его запуска). Задание ставит только лидер
// очереди — одна реплика из всех.
func Register(c *jobs.Client, svc Superseder) error {
	if err := jobs.Register(c, &SupersedeWorker{svc: svc}); err != nil {
		return err
	}
	return c.Periodic(jobs.Every(SupersedeInterval, "provisioning_supersede",
		func() jobs.JobArgs { return SupersedeArgs{} }))
}
