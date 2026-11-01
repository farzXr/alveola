package delivery

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// QueueWaitMetric — ожидание задания доставки в очереди: от момента,
// когда задание стало доступно (постановка либо срок повтора), до начала
// попытки (07-slo-catalog.md, раздел 14: «Ожидание в очереди
// notifications.critical P95 ≤ 2 с»; 10d/06 — граница бюджетов по
// очереди). Метка queue — critical или default: имя пула, одинаковое у
// очереди river (R0.8.2) и у очереди RabbitMQ (R2.4.1). Экспортёр
// Prometheus добавляет единицу: alveola_notification_queue_wait_seconds.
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

// Metrics — показатели исполнителя доставки: одни и те же инструменты у
// исполнителя очереди river (adapter/jobs, R0.8.2) и у потребителя
// RabbitMQ (adapter/amqp, R2.4.1) — правила и дашборды не зависят от
// того, какая очередь работает в окружении (R2.4.1: перенос
// инструментов сюда из adapter/jobs).
type Metrics struct {
	wait     metric.Float64Histogram
	latency  metric.Float64Histogram
	attempts metric.Int64Counter
}

// NewMetrics создаёт инструменты в поставщике mp. Повторный вызов с тем
// же поставщиком возвращает те же инструменты (OpenTelemetry сводит
// одинаковые описания), поэтому исполнитель river и потребитель RabbitMQ
// одного процесса пишут в одни ряды.
func NewMetrics(mp metric.MeterProvider) (*Metrics, error) {
	m := mp.Meter("alveola/internal/notification")
	wait, err := m.Float64Histogram(QueueWaitMetric,
		metric.WithUnit("s"),
		metric.WithDescription("Ожидание задания доставки оповещения в очереди до начала попытки"),
		metric.WithExplicitBucketBoundaries(waitBuckets...))
	if err != nil {
		return nil, fmt.Errorf("notification: метрика ожидания в очереди: %w", err)
	}
	latency, err := m.Float64Histogram(LatencyMetric,
		metric.WithUnit("s"),
		metric.WithDescription("Сквозная задержка от приёма показания (момента срабатывания тревоги) до приёма оповещения провайдером"),
		metric.WithExplicitBucketBoundaries(latencyBuckets...))
	if err != nil {
		return nil, fmt.Errorf("notification: метрика сквозной задержки: %w", err)
	}
	attempts, err := m.Int64Counter(AttemptsMetric,
		metric.WithDescription("Попытки доставки оповещения по каналу: sent — принято провайдером, failed — провайдер отказал"))
	if err != nil {
		return nil, fmt.Errorf("notification: метрика исходов попыток: %w", err)
	}
	return &Metrics{wait: wait, latency: latency, attempts: attempts}, nil
}

// Waited отмечает ожидание задания очереди queue (critical, default) до
// начала попытки.
func (m *Metrics) Waited(ctx context.Context, queue string, wait time.Duration) {
	m.wait.Record(ctx, wait.Seconds(), metric.WithAttributes(attribute.String("queue", queue)))
}

// Attempted отмечает итог попытки доставки res: исход попытки по каналу и,
// у принятого провайдером первичного оповещения, сквозную задержку
// (R0.8.3).
func (m *Metrics) Attempted(ctx context.Context, res Result) {
	switch channel := strings.ToLower(string(res.Channel)); {
	case res.Sent:
		m.attempts.Add(ctx, 1, metric.WithAttributes(attribute.String("channel", channel), attribute.String("result", "sent")))
	case res.ProviderFailed:
		m.attempts.Add(ctx, 1, metric.WithAttributes(attribute.String("channel", channel), attribute.String("result", "failed")))
	}
	if res.Sent && res.Alert.RepeatIndex == 0 {
		m.latency.Record(ctx, res.SentAt.Sub(res.Alert.TriggeredAt).Seconds(), metric.WithAttributes(
			attribute.String("channel", strings.ToLower(string(res.Channel))),
			attribute.String("severity", strings.ToLower(string(res.Alert.Severity)))))
	}
}
