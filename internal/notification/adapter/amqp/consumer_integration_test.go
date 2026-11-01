//go:build integration

package amqp_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	amqp091 "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	notificationamqp "alveola/internal/notification/adapter/amqp"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// call — вызов Deliver: номер попытки, предел и момент.
type call struct {
	args         delivery.Args
	attempt, max int
	at           time.Time
}

// stub — исполнитель доставки без журнала: fail решает исход попытки.
type stub struct {
	mu    sync.Mutex
	calls []call
	fail  func(c call) error
	delay time.Duration
}

func (s *stub) Deliver(_ context.Context, args delivery.Args, attempt, maxAttempts int) (delivery.Result, error) {
	time.Sleep(s.delay)
	c := call{args: args, attempt: attempt, max: maxAttempts, at: time.Now()}
	s.mu.Lock()
	s.calls = append(s.calls, c)
	fail := s.fail
	s.mu.Unlock()
	if fail != nil {
		return delivery.Result{}, fail(c)
	}
	return delivery.Result{}, nil
}

func (s *stub) snapshot() []call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]call(nil), s.calls...)
}

// broker — хост теста с объявленной топологией: соединение
// администратора (Declare) и публикатор.
type broker struct {
	vhost testkit.RabbitVhost
	conn  *notificationamqp.Conn
	pub   *notificationamqp.Publisher
}

func newBroker(t *testing.T) *broker {
	t.Helper()
	v := testkit.RabbitMQ(t).Vhost(t)
	conn := adminConn(t, v.URL, v.AdminUser, v.AdminPassword)
	return &broker{vhost: v, conn: conn, pub: notificationamqp.NewPublisher(conn, 4)}
}

func adminConn(t *testing.T, url, user, password string) *notificationamqp.Conn {
	t.Helper()
	conn, err := notificationamqp.NewConn(notificationamqp.Config{URL: url, Username: user, Password: password,
		Declare: true, Name: "test", Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() }) //nolint:errcheck // хост удаляется вместе с тестом
	return conn
}

// consume запускает потребителя с исполнителем svc до конца теста.
func (b *broker) consume(t *testing.T, conn *notificationamqp.Conn, svc notificationamqp.Deliverer, workers int) {
	t.Helper()
	b.consumeWith(t, conn, svc, notificationamqp.ConsumerOptions{CriticalWorkers: workers, DefaultWorkers: workers})
}

// consumeWith — consume с параметрами потребителя o.
func (b *broker) consumeWith(t *testing.T, conn *notificationamqp.Conn, svc notificationamqp.Deliverer,
	o notificationamqp.ConsumerOptions) {
	t.Helper()
	metrics, err := delivery.NewMetrics(noop.NewMeterProvider())
	require.NoError(t, err)
	o.Metrics, o.Clock, o.Logger = metrics, clock.System{}, slog.New(slog.DiscardHandler)
	o.Jitter = func() float64 { return 0 }
	c := notificationamqp.NewConsumer(conn, notificationamqp.NewPublisher(conn, 4), svc, o)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); assert.NoError(t, c.Run(ctx)) }()
	t.Cleanup(func() { cancel(); <-done })
}

// publish публикует сообщение доставки args в пул pool (как исходящая
// очередь).
func (b *broker) publish(t *testing.T, pool string, args delivery.Args, riverPriority, maxAttempts int) {
	t.Helper()
	msg, err := notificationamqp.Message(args, riverPriority, notificationamqp.Meta{Attempt: 1, MaxAttempts: maxAttempts,
		AvailableAt: time.Now()})
	require.NoError(t, err)
	require.NoError(t, b.pub.Publish(t.Context(), notificationamqp.ExchangeWork, pool, msg))
}

// depth — точное число сообщений очереди (пассивное объявление).
func (b *broker) depth(t *testing.T, queue string) int {
	t.Helper()
	ch, err := b.conn.Channel(t.Context())
	require.NoError(t, err)
	defer ch.Close() //nolint:errcheck // канал проверки
	q, err := ch.QueueDeclarePassive(queue, true, false, false, false, nil)
	require.NoError(t, err)
	return q.Messages
}

// Принятая попытка — подтверждение: очередь пуста, исполнитель вызван
// один раз с первой попыткой и пределом из сообщения.
func TestConsumer_AckOnSuccess(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	s := &stub{}
	b.consume(t, b.conn, s, 2)
	args := notificationamqp.SampleArgs()
	b.publish(t, notificationamqp.PoolDefault, args, 2, 4)
	require.Eventually(t, func() bool { return len(s.snapshot()) == 1 }, 10*time.Second, 20*time.Millisecond)
	c := s.snapshot()[0]
	assert.Equal(t, args.DeliveryID, c.args.DeliveryID)
	assert.Equal(t, 1, c.attempt)
	assert.Equal(t, 4, c.max)
	require.Eventually(t, func() bool { return b.depth(t, notificationamqp.QueueDefault) == 0 }, 5*time.Second,
		50*time.Millisecond, "сообщение подтверждено")
	time.Sleep(300 * time.Millisecond)
	assert.Len(t, s.snapshot(), 1, "повторной выдачи нет")
}

// Лестница повторов на сроке жизни сообщений и перенаправлении (10d/11):
// транзиентный отказ — повтор через ступень 1 с, затем 5 с (сроки — в
// аргументах очередей ступеней, разброс в тесте выключен); отказ
// последней попытки — в очередь неразобранных. Критическое — три попытки
// (бюджет NFR-PERF-2).
func TestConsumer_RetryLadderThenDLQ(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	s := &stub{fail: func(call) error { return errors.New("релей отказал") }}
	b.consume(t, b.conn, s, 1)
	args := notificationamqp.SampleArgs()
	args.Alert.Severity = "CRITICAL"
	b.publish(t, notificationamqp.PoolCritical, args, 1, 3)

	require.Eventually(t, func() bool { return b.depth(t, notificationamqp.QueueDLQ) == 1 }, 20*time.Second,
		100*time.Millisecond, "после третьей попытки — в очереди неразобранных")
	calls := s.snapshot()
	require.Len(t, calls, 3)
	for i, c := range calls {
		assert.Equal(t, i+1, c.attempt)
		assert.Equal(t, 3, c.max)
		assert.Equal(t, args.DeliveryID, c.args.DeliveryID)
	}
	gap1, gap2 := calls[1].at.Sub(calls[0].at), calls[2].at.Sub(calls[1].at)
	t.Logf("паузы между попытками: %s, %s", gap1, gap2)
	// Нижняя граница — срок ступени, верхняя — срок следующей: на
	// загруженной машине истечение срока и выдача запаздывают на секунды,
	// но ступень различима.
	assert.GreaterOrEqual(t, gap1, 900*time.Millisecond, "ступень 1 с")
	assert.Less(t, gap1, 5*time.Second, "не ступень 5 с")
	assert.GreaterOrEqual(t, gap2, 4900*time.Millisecond, "ступень 5 с")
	assert.Less(t, gap2, 15*time.Second, "не ступень 15 с")
	assert.Equal(t, 0, b.depth(t, notificationamqp.QueueCritical))
	for _, step := range notificationamqp.Ladder {
		assert.Equal(t, 0, b.depth(t, step.Queue), step.Queue)
	}
}

// Ступень выбирает заголовок alveola-retry-step: сообщение попадает только
// в свою очередь ступени (аргумент привязки с префиксом «x-» обменник по
// заголовкам не сравнивал бы, и копия легла бы во все три) и по истечении
// срока возвращается в рабочую очередь своего пула.
func TestTopology_RetryStepRouting(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	msg, err := notificationamqp.Message(notificationamqp.SampleArgs(), 3, notificationamqp.Meta{Attempt: 2,
		MaxAttempts: 4, AvailableAt: time.Now()})
	require.NoError(t, err)
	msg.Headers[notificationamqp.HeaderRetryStep] = "5s"
	require.NoError(t, b.pub.Publish(t.Context(), notificationamqp.ExchangeRetry, notificationamqp.PoolDefault, msg))
	assert.Equal(t, 0, b.depth(t, "notifications.retry.1s"))
	assert.Equal(t, 1, b.depth(t, "notifications.retry.5s"))
	assert.Equal(t, 0, b.depth(t, "notifications.retry.15s"))
	assert.Equal(t, 0, b.depth(t, notificationamqp.QueueDefault))
	require.Eventually(t, func() bool { return b.depth(t, notificationamqp.QueueDefault) == 1 }, 10*time.Second,
		100*time.Millisecond, "по истечении 5 с — обратно в notifications.default")
	assert.Equal(t, 0, b.depth(t, notificationamqp.QueueCritical), "ключ маршрута пула сохранён")

	// Ступени без заголовка нет: публикация без маршрута — ошибка, а не
	// молчаливая потеря.
	delete(msg.Headers, notificationamqp.HeaderRetryStep)
	err = b.pub.Publish(t.Context(), notificationamqp.ExchangeRetry, notificationamqp.PoolDefault, msg)
	require.ErrorIs(t, err, notificationamqp.ErrUnroutable)
}

// Неразбираемое сообщение — в очередь неразобранных, исполнитель не
// вызывается.
func TestConsumer_UndecodableToDLQ(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	s := &stub{}
	b.consume(t, b.conn, s, 1)
	require.NoError(t, b.pub.Publish(t.Context(), notificationamqp.ExchangeWork, notificationamqp.PoolDefault,
		amqp091.Publishing{Body: []byte("не JSON"), MessageId: "broken"}))
	require.Eventually(t, func() bool { return b.depth(t, notificationamqp.QueueDLQ) == 1 }, 10*time.Second,
		50*time.Millisecond)
	assert.Empty(t, s.snapshot())
}

// deliverFunc — исполнитель доставки функцией.
type deliverFunc func(ctx context.Context, args delivery.Args, attempt, maxAttempts int) (delivery.Result, error)

func (f deliverFunc) Deliver(ctx context.Context, args delivery.Args, attempt, maxAttempts int) (delivery.Result, error) {
	return f(ctx, args, attempt, maxAttempts)
}

// Зависшая попытка обрывается пределом, паника обработчика не роняет
// процесс: обе идут по лестнице как транзиентный отказ, как задание river,
// и третья попытка проходит.
func TestConsumer_HangAndPanicAreRetried(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	var last atomic.Int32
	s := deliverFunc(func(ctx context.Context, _ delivery.Args, attempt, _ int) (delivery.Result, error) {
		last.Store(int32(attempt)) //nolint:gosec // номер попытки мал
		switch attempt {
		case 1:
			<-ctx.Done()
			return delivery.Result{}, ctx.Err()
		case 2:
			panic("сбой обработчика")
		default:
			return delivery.Result{}, nil
		}
	})
	b.consumeWith(t, b.conn, s, notificationamqp.ConsumerOptions{CriticalWorkers: 1, DefaultWorkers: 1,
		AttemptTimeout: 200 * time.Millisecond})
	b.publish(t, notificationamqp.PoolDefault, notificationamqp.SampleArgs(), 2, 4)
	require.Eventually(t, func() bool {
		return last.Load() == 3 && b.depth(t, notificationamqp.QueueDefault) == 0
	}, 30*time.Second, 50*time.Millisecond, "третья попытка принята и подтверждена")
	assert.Equal(t, 0, b.depth(t, notificationamqp.QueueDLQ))
}

// x-delivery-limit: сообщение, которое роняет потребителя (канал
// закрывается без подтверждения), после пятой повторной выдачи уходит в
// очередь неразобранных, а не крутится бесконечно.
func TestTopology_DeliveryLimit(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	b.publish(t, notificationamqp.PoolDefault, notificationamqp.SampleArgs(), 3, 4)
	n := 0
	deadline := time.Now().Add(time.Minute)
	for b.depth(t, notificationamqp.QueueDLQ) == 0 {
		require.True(t, time.Now().Before(deadline), "за минуту сообщение не перенаправлено, выдач: %d", n)
		ch, err := b.conn.Channel(t.Context())
		require.NoError(t, err)
		deliveries, err := ch.Consume(notificationamqp.QueueDefault, "", false, false, false, false, nil)
		require.NoError(t, err)
		select {
		case <-deliveries:
			n++
		case <-time.After(2 * time.Second):
		}
		require.NoError(t, ch.Close(), "разрыв без подтверждения")
	}
	t.Logf("выдач до перенаправления: %d", n)
	assert.Equal(t, notificationamqp.DeliveryLimit+1, n, "первая выдача и пять повторных")
	assert.Equal(t, 0, b.depth(t, notificationamqp.QueueDefault))
}

// Отказ узла для клиента — закрытие соединения сервером: потребитель и
// публикатор переподключаются сами, сообщения после разрыва доставляются.
func TestConsumer_ReconnectAfterServerClose(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	s := &stub{}
	b.consume(t, b.conn, s, 1)
	b.publish(t, notificationamqp.PoolCritical, notificationamqp.SampleArgs(), 1, 3)
	require.Eventually(t, func() bool { return len(s.snapshot()) == 1 }, 10*time.Second, 20*time.Millisecond)

	// Список соединений API управления обновляется с задержкой (сбор
	// статистики): закрытие повторяется, пока соединение теста не появится
	// в нём.
	require.Eventually(t, func() bool {
		n, err := b.vhost.CloseConnections(t.Context())
		return err == nil && n > 0
	}, 20*time.Second, 250*time.Millisecond, "соединения теста закрыты сервером")
	// Публикация сразу после разрыва может застать закрытое соединение —
	// исходящая очередь повторяет её; здесь — повтор до успеха.
	require.Eventually(t, func() bool {
		msg, err := notificationamqp.Message(notificationamqp.SampleArgs(), 1, notificationamqp.Meta{Attempt: 1,
			MaxAttempts: 3, AvailableAt: time.Now()})
		require.NoError(t, err)
		return b.pub.Publish(t.Context(), notificationamqp.ExchangeWork, notificationamqp.PoolCritical, msg) == nil
	}, 15*time.Second, 200*time.Millisecond, "публикатор переподключился")
	require.Eventually(t, func() bool { return len(s.snapshot()) == 2 }, 20*time.Second, 50*time.Millisecond,
		"потребитель переподключился")
}

// Права пользователя приложения из манифеста (наименьшие): без прав
// configure — подключение, публикация в рабочий обменник и в
// ступени, чтение рабочих очередей и повтор работают; публикация в
// очередь неразобранных запрещена.
func TestPermissions_ManifestAppUser(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	// Топология объявлена администратором (как оператором в кластере).
	_, err := b.conn.Channel(t.Context())
	require.NoError(t, err)
	configure, write, read := notificationamqp.ManifestPermissions(t)
	user, password := b.vhost.User(t, configure, write, read)
	app, err := notificationamqp.NewConn(notificationamqp.Config{URL: b.vhost.URL, Username: user, Password: password,
		Name: "app", Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = app.Close() }) //nolint:errcheck // хост удаляется вместе с тестом
	_, err = app.Channel(t.Context())
	require.NoError(t, err, "подключение без прав configure")

	attempts := 0
	var mu sync.Mutex
	s := &stub{fail: func(c call) error {
		mu.Lock()
		defer mu.Unlock()
		attempts++
		if c.attempt == 1 {
			return errors.New("релей отказал")
		}
		return nil
	}}
	b.consume(t, app, s, 1)
	pub := notificationamqp.NewPublisher(app, 2)
	msg, err := notificationamqp.Message(notificationamqp.SampleArgs(), 2, notificationamqp.Meta{Attempt: 1,
		MaxAttempts: 4, AvailableAt: time.Now()})
	require.NoError(t, err)
	require.NoError(t, pub.Publish(t.Context(), notificationamqp.ExchangeWork, notificationamqp.PoolDefault, msg))
	require.Eventually(t, func() bool { return len(s.snapshot()) == 2 }, 10*time.Second, 50*time.Millisecond,
		"первая попытка и повтор через ступень 1 с")

	// Отказ в праве закрывает канал (ACCESS_REFUSED), и публикация не
	// подтверждается.
	err = pub.Publish(t.Context(), notificationamqp.ExchangeDLQ, "", msg)
	require.Error(t, err, "в очередь неразобранных приложение не публикует")
	require.NoError(t, pub.Publish(t.Context(), notificationamqp.ExchangeWork, notificationamqp.PoolDefault, msg),
		"закрытый канал отброшен, следующая публикация — на новом")
}

// Без объявленной топологии (в кластере — не применён манифест оператора)
// публикация отказывает с указанием обменника (404 NOT_FOUND), а не
// теряется.
func TestConn_TopologyMissing(t *testing.T) {
	t.Parallel()
	v := testkit.RabbitMQ(t).Vhost(t)
	conn, err := notificationamqp.NewConn(notificationamqp.Config{URL: v.URL, Username: v.AdminUser,
		Password: v.AdminPassword, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() }) //nolint:errcheck // хост удаляется вместе с тестом
	msg, err := notificationamqp.Message(notificationamqp.SampleArgs(), 1, notificationamqp.Meta{Attempt: 1,
		MaxAttempts: 3, AvailableAt: time.Now()})
	require.NoError(t, err)
	err = notificationamqp.NewPublisher(conn, 1).Publish(t.Context(), notificationamqp.ExchangeWork,
		notificationamqp.PoolCritical, msg)
	require.Error(t, err)
}
