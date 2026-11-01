//go:build integration

package amqp_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	notificationamqp "alveola/internal/notification/adapter/amqp"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/testkit"
)

// Пороги R2.4.2 выведены из бюджета NFR-PERF-2 (07-slo-catalog.md,
// раздел 18.3): стадия «ожидание в очереди notifications.critical» —
// P95 ≤ 2 с; стадии Notifications после регистрации тревоги — отбор
// адресатов ≤ 2 с, очередь ≤ 2 с, доставка ≤ 16 с.
const (
	// criticalWaitBudget — ожидание критического сообщения в очереди.
	criticalWaitBudget = 2 * time.Second
	// notificationsBudget — от DispatchAlert до приёма провайдером:
	// 2 + 2 + 16 с.
	notificationsBudget = 20 * time.Second
	// unchangedTolerance — «задержка критического не меняется»
	// (TC-NFR-PERF2-02): разница с пустой очередью — в пределах половины
	// бюджета ожидания, с запасом на перегруженную машину CI.
	unchangedTolerance = time.Second
)

// waits — ожидание в очереди пула pool по гистограмме QueueWaitMetric:
// сумма и число наблюдений.
func waits(t *testing.T, r *sdkmetric.ManualReader, pool string) (time.Duration, uint64) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, r.Collect(t.Context(), &rm))
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != delivery.QueueWaitMetric {
				continue
			}
			h, ok := m.Data.(metricdata.Histogram[float64])
			require.True(t, ok, "%s — гистограмма", m.Name)
			for _, dp := range h.DataPoints {
				if v, ok := dp.Attributes.Value(attribute.Key("queue")); ok && v.AsString() == pool {
					return time.Duration(dp.Sum * float64(time.Second)), dp.Count
				}
			}
		}
	}
	return 0, 0
}

// critical доставляет критическую тревогу и возвращает её ожидание в
// очереди notifications.critical (новое наблюдение гистограммы) и время
// от DispatchAlert до приёма провайдером.
func critical(t *testing.T, e *env, r *sdkmetric.ManualReader) (wait, total time.Duration) {
	t.Helper()
	sum0, n0 := waits(t, r, notificationamqp.PoolCritical)
	start := time.Now()
	a := e.dispatch(t, domain.SeverityCritical)
	require.Eventually(t, func() bool { return e.row(t, a.AlertID).status == "SENT" }, notificationsBudget,
		10*time.Millisecond, "критическое — в бюджете Notifications NFR-PERF-2")
	total = time.Since(start)
	sum1, n1 := waits(t, r, notificationamqp.PoolCritical)
	require.Equal(t, n0+1, n1, "одно наблюдение ожидания критической очереди")
	return sum1 - sum0, total
}

// Результат R2.4.2 (US-607): «Given в очереди уведомлений накоплено 1000
// сообщений severity=info, When регистрируется тревога severity=critical,
// Then она доставляется в пределах бюджета NFR-PERF-2, не дожидаясь
// разбора очереди». Путь — как в процессе serve: DispatchAlert →
// исходящая очередь river (опрос 1 с, умолчание serve) → RabbitMQ →
// выделенный пул critical. Канал
// информационных оповещений стоит (каждая отправка ждёт, пока тест её не
// отпустит): пул default занят целиком, его окно выдачи заполнено, и
// разбор скопления не начнётся, пока не доставлено критическое, — обгон
// не может быть случайным. Ожидание критического с пустой очередью и со
// скоплением — в бюджете стадии и одинаково (TC-NFR-PERF2-02).
func TestPriority_US607_CriticalNotDelayedByInfoBacklog(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) }) //nolint:errcheck // поставщик теста
	e := newEnv(t, envOptions{delay: 50 * time.Millisecond, criticalWorkers: 5, workers: 10, meter: mp,
		fetchPoll: time.Second, attemptTimeout: 15 * time.Minute})
	hold := e.send.hold(domain.SeverityInfo)
	e.run()
	var once sync.Once
	release := func() { once.Do(func() { close(hold) }) }
	t.Cleanup(release) // до остановки потребителя (порядок t.Cleanup — обратный)

	baseWait, baseTotal := critical(t, e, reader)
	t.Logf("пустая очередь: ожидание critical %s, DispatchAlert → провайдер %s", baseWait, baseTotal)

	const backlog = 1000
	start := time.Now()
	for range backlog {
		e.dispatch(t, domain.SeverityInfo)
	}
	v := testkit.RabbitVhost{Server: e.server, Name: e.vhost}
	require.Eventually(t, func() bool {
		n, err := v.QueueDepth(t.Context(), notificationamqp.QueueDefault)
		return err == nil && n == backlog
	}, 120*time.Second, 200*time.Millisecond, "в notifications.default накоплено %d сообщений info", backlog)
	t.Logf("скопление %d info поставлено и опубликовано за %s", backlog, time.Since(start).Round(time.Millisecond))

	wait, total := critical(t, e, reader)
	t.Logf("скопление %d info: ожидание critical %s, DispatchAlert → провайдер %s", backlog, wait, total)
	assert.Empty(t, e.send.sentOf(domain.SeverityInfo), "критическое доставлено, не дожидаясь разбора скопления")
	n, err := v.QueueDepth(t.Context(), notificationamqp.QueueDefault)
	require.NoError(t, err)
	assert.Equal(t, backlog, n, "скопление не тронуто")
	assert.LessOrEqual(t, wait, criticalWaitBudget, "ожидание в notifications.critical — в бюджете стадии")
	assert.LessOrEqual(t, baseWait, criticalWaitBudget)
	assert.InDelta(t, baseWait.Seconds(), wait.Seconds(), unchangedTolerance.Seconds(),
		"ожидание критического не зависит от скопления info (TC-NFR-PERF2-02)")
	assert.LessOrEqual(t, total, notificationsBudget)

	// Канал информационных отпущен: скопление разбирается полностью.
	release()
	require.Eventually(t, func() bool { return len(e.send.sentOf(domain.SeverityInfo)) == backlog }, 180*time.Second,
		200*time.Millisecond, "скопление info доставлено")
}

// TC-NFR-PERF2-02 (10-test-strategy.md, раздел 4): «при 10 000 заданий
// уровня info в очереди задержка задания critical не изменяется» —
// на уровне брокера: 10 000 сообщений публикуются прямо в
// notifications.default (журнал и исходящая очередь не нужны для
// свойства топологии), пул default стоит, ожидание критического
// сообщения сравнивается с пустой очередью.
func TestPriority_TCNFRPERF202_TenThousandInfo(t *testing.T) {
	b := newBroker(t)
	gate := make(chan struct{})
	var mu sync.Mutex
	waited := map[string]time.Duration{}
	s := deliverFunc(func(_ context.Context, args delivery.Args, _, _ int) (delivery.Result, error) {
		if args.Alert.Severity == "INFO" {
			<-gate
			return delivery.Result{}, nil
		}
		mu.Lock()
		waited[args.DeliveryID.String()] = time.Since(args.Alert.TriggeredAt)
		mu.Unlock()
		return delivery.Result{}, nil
	})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	b.consumeWith(t, b.conn, s, notificationamqp.ConsumerOptions{CriticalWorkers: 5, DefaultWorkers: 10,
		AttemptTimeout: 15 * time.Minute})
	t.Cleanup(release)

	measure := func() time.Duration {
		args := notificationamqp.SampleArgs()
		args.Alert.Severity = "CRITICAL"
		args.Alert.TriggeredAt = time.Now()
		b.publish(t, notificationamqp.PoolCritical, args, 1, 3)
		var d time.Duration
		require.Eventually(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			var ok bool
			d, ok = waited[args.DeliveryID.String()]
			return ok
		}, 10*time.Second, 5*time.Millisecond)
		return d
	}
	base := measure()

	// Окно выдачи пула default (10 исполнителей × 10) уходит потребителю и
	// стоит у исполнителей; depth считает только готовые сообщения, поэтому
	// их ровно backlog − окно.
	const backlog, window = 10000, 100
	start := time.Now()
	b.publishInfo(t, backlog, "")
	require.Eventually(t, func() bool { return b.depth(t, notificationamqp.QueueDefault) == backlog-window }, 30*time.Second,
		100*time.Millisecond)
	t.Logf("опубликовано %d info за %s", backlog, time.Since(start).Round(time.Millisecond))

	var got []time.Duration
	for range 5 {
		got = append(got, measure())
	}
	t.Logf("публикация → попытка critical: пустая очередь %s, при %d info %v", base, backlog, got)
	for _, d := range got {
		assert.LessOrEqual(t, d, criticalWaitBudget)
		assert.InDelta(t, base.Seconds(), d.Seconds(), unchangedTolerance.Seconds())
	}
	assert.Equal(t, backlog-window, b.depth(t, notificationamqp.QueueDefault), "скопление не тронуто")
}

// publishInfo публикует n сообщений info в пул default: step пуст — в
// рабочий обменник, иначе — в ступень повтора step.
func (b *broker) publishInfo(t *testing.T, n int, step string) {
	t.Helper()
	jobs := make(chan struct{})
	var failed atomic.Int64
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range jobs {
				args := notificationamqp.SampleArgs()
				args.Alert.Severity = "INFO"
				msg, err := notificationamqp.Message(args, 3, notificationamqp.Meta{Attempt: 1, MaxAttempts: 4,
					AvailableAt: time.Now()})
				if err == nil {
					exchange := notificationamqp.ExchangeWork
					if step != "" {
						exchange = notificationamqp.ExchangeRetry
						msg.Headers[notificationamqp.HeaderRetryStep] = step
					}
					err = b.pub.Publish(t.Context(), exchange, notificationamqp.PoolDefault, msg)
				}
				if err != nil {
					failed.Add(1)
				}
			}
		})
	}
	for range n {
		jobs <- struct{}{}
	}
	close(jobs)
	wg.Wait()
	assert.Zero(t, failed.Load(), "публикация скопления")
}

// Лестница повторов — общая для пулов, поэтому обгон проверяется и на ней:
// критический повтор в ступени 1 с вместе с тысячей информационных
// сообщений той же ступени выходит по своему сроку. Пул default стоит.
func TestPriority_CriticalRetryNotDelayedByInfoInLadder(t *testing.T) {
	b := newBroker(t)
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	var mu sync.Mutex
	var at []time.Time
	s := deliverFunc(func(_ context.Context, args delivery.Args, _, _ int) (delivery.Result, error) {
		if args.Alert.Severity == "INFO" {
			<-gate
			return delivery.Result{}, nil
		}
		mu.Lock()
		defer mu.Unlock()
		at = append(at, time.Now())
		if len(at) == 1 {
			return delivery.Result{}, errors.New("транзиентный отказ")
		}
		return delivery.Result{}, nil
	})
	b.consumeWith(t, b.conn, s, notificationamqp.ConsumerOptions{CriticalWorkers: 5, DefaultWorkers: 10,
		AttemptTimeout: 15 * time.Minute})
	t.Cleanup(release)

	// Сообщения ступени истекают в ту же секунду, что и критический
	// повтор: публикация скопления идёт параллельно с его первой попыткой.
	var wg sync.WaitGroup
	wg.Go(func() { b.publishInfo(t, 1000, "1s") })
	time.Sleep(200 * time.Millisecond)
	args := notificationamqp.SampleArgs()
	args.Alert.Severity = "CRITICAL"
	b.publish(t, notificationamqp.PoolCritical, args, 1, 3)
	require.Eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(at) == 2 }, 20*time.Second,
		10*time.Millisecond, "вторая попытка критического")
	wg.Wait()
	gap := at[1].Sub(at[0])
	t.Logf("пауза критического при 1000 info в ступени 1 с: %s", gap)
	assert.GreaterOrEqual(t, gap, 900*time.Millisecond, "ступень 1 с")
	assert.Less(t, gap, time.Second+criticalWaitBudget, "ступень и бюджет ожидания")
}

// Внутри notifications.default предупреждение обгоняет информационное,
// как приоритеты river 2 и 3 (R0.8.2): у кворумной очереди два класса
// приоритета, высокий выдаётся в соотношении 2 к 1. Предупреждения
// опубликованы последними, а в первой трети выдачи их заметно больше
// доли в очереди.
func TestPriority_WarningAheadOfInfoInDefault(t *testing.T) {
	b := newBroker(t)
	b.publishInfo(t, 300, "")
	for range 30 {
		args := notificationamqp.SampleArgs()
		b.publish(t, notificationamqp.PoolDefault, args, 2, 4)
	}
	var mu sync.Mutex
	var order []string
	s := deliverFunc(func(_ context.Context, args delivery.Args, _, _ int) (delivery.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, args.Alert.Severity)
		return delivery.Result{}, nil
	})
	b.consumeWith(t, b.conn, s, notificationamqp.ConsumerOptions{CriticalWorkers: 1, DefaultWorkers: 1})
	require.Eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(order) == 330 }, 60*time.Second,
		10*time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	last := 0
	for i, sev := range order {
		if sev == "WARNING" {
			last = i
		}
	}
	t.Logf("последнее предупреждение выдано %d-м из %d", last+1, len(order))
	assert.Less(t, last, 110, "все предупреждения — в первой трети выдачи")
}
