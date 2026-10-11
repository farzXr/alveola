// Package jobs — исполнитель заданий доставки модуля notification в
// очереди river схемы notifications (platform/jobs; C4 L4
// 10d/07-delivery-workers.puml, 10d/11-retry-dlx-handler.puml).
package jobs

import (
	"context"
	"fmt"
	"strings"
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

// LatencyMetric — сквозная задержка «приём показания → приём оповещения
// внешним провайдером» (NFR-PERF-2; 07-slo-catalog.md, раздел 14 и 18.2:
// единая точка отсчёта — received_at показания). Отсчёт — момент
// срабатывания тревоги из события (у пороговой тревоги — received_at
// показания, на котором она сработала; у тревоги о потере связи — момент
// обнаружения), конец — подтверждение приёма провайдером (ответ релея на
// DATA). Только первичное оповещение (repeat_index = 0): момент
// срабатывания напоминания — тот же, и задержка напоминания мерила бы
// период повтора. Метки — channel и severity (ограниченные перечни).
// Экспортёр Prometheus добавляет единицу:
// alveola_pipeline_notification_latency_seconds; правило AL-NOTIF-E2E —
// deploy/monitoring/prometheus/notifications.rules.yaml.
const LatencyMetric = "alveola_pipeline_notification_latency"

// AttemptsMetric — исходы попыток доставки по каналу (R1.7.3): result —
// sent (провайдер принял) либо failed (провайдер отказал, транзиентно или
// окончательно). Доля отказов канала — оповещение AL-NOTIF-CHANNEL
// (07-slo-catalog.md, раздел 14; плейбук 13-runbook.md, 4.4). Подавленные
// и отменённые попытки к провайдеру не обращались и не считаются.
// Экспортёр добавляет суффикс: alveola_notification_attempts_total.
const AttemptsMetric = "alveola_notification_attempts"

// latencyBuckets — корзины сквозной задержки, с: плотнее вокруг
// внутренней цели 25 с и обещания 30 с (P95 критических), дальше — до
// цели 120 с некритических (NFR-PERF-2a).
var latencyBuckets = []float64{1, 2, 3, 5, 7.5, 10, 12.5, 15, 17.5, 20, 22.5, 25, 27.5, 30, 40, 60, 90, 120, 180, 300}

// waitBuckets — корзины ожидания, с: плотнее вокруг бюджета 2 с.
var waitBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 1.5, 2, 3, 5, 10, 30, 60, 120}

// DeliveryWorker — исполнитель заданий доставки (10d/07, WorkerPool):
// пулы — очереди critical и default клиента river (platform/jobs),
// повтор — лестница пауз (10d/11), а не экспонента river.
type DeliveryWorker struct {
	jobs.WorkerDefaults[delivery.Args]
	svc      *delivery.Service
	ladder   []time.Duration
	jitter   func() float64
	clock    clock.Clock
	wait     metric.Float64Histogram
	latency  metric.Float64Histogram
	attempts metric.Int64Counter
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
	latency, err := o.Meter.Meter("alveola/internal/notification").Float64Histogram(LatencyMetric,
		metric.WithUnit("s"),
		metric.WithDescription("Сквозная задержка от приёма показания (момента срабатывания тревоги) до приёма оповещения провайдером"),
		metric.WithExplicitBucketBoundaries(latencyBuckets...))
	if err != nil {
		return fmt.Errorf("notification: метрика сквозной задержки: %w", err)
	}
	attempts, err := o.Meter.Meter("alveola/internal/notification").Int64Counter(AttemptsMetric,
		metric.WithDescription("Попытки доставки оповещения по каналу: sent — принято провайдером, failed — провайдер отказал"))
	if err != nil {
		return fmt.Errorf("notification: метрика исходов попыток: %w", err)
	}
	return jobs.Register(c, &DeliveryWorker{svc: svc, ladder: o.Ladder, jitter: delivery.Jitter, clock: o.Clock,
		wait: wait, latency: latency, attempts: attempts})
}

// Work — попытка доставки (delivery.Service.Deliver). Ошибка —
// транзиентный отказ при оставшихся попытках: river повторит задание
// через NextRetry. Принятое провайдером первичное оповещение — наблюдение
// сквозной задержки (R0.8.3).
func (w *DeliveryWorker) Work(ctx context.Context, job *jobs.Job[delivery.Args]) error {
	w.wait.Record(ctx, w.clock.Now().Sub(job.ScheduledAt).Seconds(),
		metric.WithAttributes(attribute.String("queue", job.Queue)))
	res, err := w.svc.Deliver(ctx, job.Args, job.Attempt, job.MaxAttempts)
	switch channel := strings.ToLower(string(res.Channel)); {
	case res.Sent:
		w.attempts.Add(ctx, 1, metric.WithAttributes(attribute.String("channel", channel), attribute.String("result", "sent")))
	case res.ProviderFailed:
		w.attempts.Add(ctx, 1, metric.WithAttributes(attribute.String("channel", channel), attribute.String("result", "failed")))
	}
	if res.Sent && res.Alert.RepeatIndex == 0 {
		w.latency.Record(ctx, res.SentAt.Sub(res.Alert.TriggeredAt).Seconds(), metric.WithAttributes(
			attribute.String("channel", strings.ToLower(string(res.Channel))),
			attribute.String("severity", strings.ToLower(string(res.Alert.Severity)))))
	}
	return err
}

// NextRetry — момент повтора после неудавшейся попытки job.Attempt:
// ступень лестницы с разбросом до 20 % (delivery.RetryDelay).
func (w *DeliveryWorker) NextRetry(job *jobs.Job[delivery.Args]) time.Time {
	return w.clock.Now().Add(delivery.RetryDelay(job.Attempt, w.ladder, w.jitter()))
}
