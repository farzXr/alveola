// Package jobs — исполнитель заданий доставки модуля notification в
// очереди river схемы notifications (platform/jobs; C4 L4
// 10d/07-delivery-workers.puml, 10d/11-retry-dlx-handler.puml).
package jobs

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/metric"

	"alveola/internal/notification/app/delivery"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/jobs"
)

// Имена показателей исполнителя. С R2.4.1 инструменты создаёт
// delivery.NewMetrics: те же ряды пишет и потребитель RabbitMQ
// (adapter/amqp).
const (
	// QueueWaitMetric — ожидание задания в очереди (delivery.QueueWaitMetric).
	QueueWaitMetric = delivery.QueueWaitMetric
	// LatencyMetric — сквозная задержка NFR-PERF-2 (delivery.LatencyMetric).
	LatencyMetric = delivery.LatencyMetric
	// AttemptsMetric — исходы попыток по каналу (delivery.AttemptsMetric).
	AttemptsMetric = delivery.AttemptsMetric
)

// DeliveryWorker — исполнитель заданий доставки (10d/07, WorkerPool):
// пулы — очереди critical и default клиента river (platform/jobs),
// повтор — лестница пауз (10d/11), а не экспонента river.
type DeliveryWorker struct {
	jobs.WorkerDefaults[delivery.Args]
	svc     *delivery.Service
	ladder  []time.Duration
	jitter  func() float64
	clock   clock.Clock
	metrics *delivery.Metrics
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
	metrics, err := delivery.NewMetrics(o.Meter)
	if err != nil {
		return err
	}
	return jobs.Register(c, &DeliveryWorker{svc: svc, ladder: o.Ladder, jitter: delivery.Jitter, clock: o.Clock,
		metrics: metrics})
}

// Work — попытка доставки (delivery.Service.Deliver). Ошибка —
// транзиентный отказ при оставшихся попытках: river повторит задание
// через NextRetry. Принятое провайдером первичное оповещение — наблюдение
// сквозной задержки (R0.8.3).
func (w *DeliveryWorker) Work(ctx context.Context, job *jobs.Job[delivery.Args]) error {
	w.metrics.Waited(ctx, job.Queue, w.clock.Now().Sub(job.ScheduledAt))
	res, err := w.svc.Deliver(ctx, job.Args, job.Attempt, job.MaxAttempts)
	w.metrics.Attempted(ctx, res)
	return err
}

// NextRetry — момент повтора после неудавшейся попытки job.Attempt:
// ступень лестницы с разбросом до 20 % (delivery.RetryDelay).
func (w *DeliveryWorker) NextRetry(job *jobs.Job[delivery.Args]) time.Time {
	return w.clock.Now().Add(delivery.RetryDelay(job.Attempt, w.ladder, w.jitter()))
}
