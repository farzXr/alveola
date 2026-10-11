// Package jobs — исполнитель заданий доставки модуля notification в
// очереди river схемы notifications (platform/jobs; C4 L4
// 10d/07-delivery-workers.puml, 10d/11-retry-dlx-handler.puml).
package jobs

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/notification/app/delivery"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/jobs"
)

// QueueWaitMetric — ожидание задания доставки в очереди: от момента,
// когда задание стало доступно (постановка либо срок повтора), до начала
// попытки (07-slo-catalog.md, раздел 14: «Ожидание в очереди
// notifications.critical P95 ≤ 2 с»; 10d/06 — граница бюджетов по
// очереди). Метка queue — critical или default. Экспортёр Prometheus
// добавляет единицу: alveola_notification_queue_wait_seconds.
const QueueWaitMetric = "alveola_notification_queue_wait"

// waitBuckets — корзины ожидания, с: плотнее вокруг бюджета 2 с.
var waitBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 1.5, 2, 3, 5, 10, 30, 60, 120}

// DeliveryWorker — исполнитель заданий доставки (10d/07, WorkerPool):
// пулы — очереди critical и default клиента river (platform/jobs),
// повтор — лестница пауз (10d/11), а не экспонента river.
type DeliveryWorker struct {
	jobs.WorkerDefaults[delivery.Args]
	svc    *delivery.Service
	ladder []time.Duration
	jitter func() float64
	clock  clock.Clock
	wait   metric.Float64Histogram
}

// Options — параметры исполнителя.
type Options struct {
	// Ladder — паузы перед повторами; пусто — delivery.RetryLadder (1, 5,
	// 15 с). Тесты задают короткие.
	Ladder []time.Duration
	Clock  clock.Clock
	Meter  metric.MeterProvider
}

// Register регистрирует исполнитель доставки в клиенте очереди схемы
// notifications (до его запуска).
func Register(c *jobs.Client, svc *delivery.Service, o Options) error {
	if len(o.Ladder) == 0 {
		o.Ladder = delivery.RetryLadder
	}
	wait, err := o.Meter.Meter("alveola/internal/notification").Float64Histogram(QueueWaitMetric,
		metric.WithUnit("s"),
		metric.WithDescription("Ожидание задания доставки оповещения в очереди до начала попытки"),
		metric.WithExplicitBucketBoundaries(waitBuckets...))
	if err != nil {
		return fmt.Errorf("notification: метрика ожидания в очереди: %w", err)
	}
	return jobs.Register(c, &DeliveryWorker{svc: svc, ladder: o.Ladder, jitter: delivery.Jitter, clock: o.Clock,
		wait: wait})
}

// Work — попытка доставки (delivery.Service.Deliver). Ошибка —
// транзиентный отказ при оставшихся попытках: river повторит задание
// через NextRetry.
func (w *DeliveryWorker) Work(ctx context.Context, job *jobs.Job[delivery.Args]) error {
	w.wait.Record(ctx, w.clock.Now().Sub(job.ScheduledAt).Seconds(),
		metric.WithAttributes(attribute.String("queue", job.Queue)))
	return w.svc.Deliver(ctx, job.Args, job.Attempt, job.MaxAttempts)
}

// NextRetry — момент повтора после неудавшейся попытки job.Attempt:
// ступень лестницы с разбросом до 20 % (delivery.RetryDelay).
func (w *DeliveryWorker) NextRetry(job *jobs.Job[delivery.Args]) time.Time {
	return w.clock.Now().Add(delivery.RetryDelay(job.Attempt, w.ladder, w.jitter()))
}
