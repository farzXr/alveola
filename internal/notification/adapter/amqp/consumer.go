package amqp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	amqp091 "github.com/rabbitmq/amqp091-go"

	"alveola/internal/notification/app/delivery"
	"alveola/internal/platform/clock"
)

// Deliverer — попытка доставки (*delivery.Service).
type Deliverer interface {
	Deliver(ctx context.Context, args delivery.Args, attempt, maxAttempts int) (delivery.Result, error)
}

// ConsumerOptions — параметры потребителя.
type ConsumerOptions struct {
	// CriticalWorkers, DefaultWorkers — обработчиков пулов critical и
	// default (rabbitmq.critical_workers, rabbitmq.default_workers).
	CriticalWorkers int
	DefaultWorkers  int
	// Ladder — ступени лестницы повторов; пусто — Ladder. Тесты не
	// меняют сроки (они — в аргументах очередей), но могут сузить
	// лестницу.
	Ladder []Step
	// AttemptTimeout — предел одной попытки доставки; 0 — attemptTimeout.
	AttemptTimeout time.Duration
	Metrics        *delivery.Metrics
	Clock          clock.Clock
	Logger         *slog.Logger
	// Jitter — источник разброса паузы повтора, [0, 1); nil —
	// delivery.Jitter.
	Jitter func() float64
}

// Consumer — выделенные пулы потребителей очередей notifications.critical
// и notifications.default (решение Р-12): у каждого пула свой канал со
// своим prefetch, поэтому тысяча информационных сообщений в очереди
// default не занимает ни обработчиков, ни окна выдачи критической
// очереди (R2.4.2).
//
// Исход попытки (delivery.Service.Deliver):
//   - успех (в том числе окончательный отказ, отмеченный FAILED, и
//     подавление) — basic.ack;
//   - транзиентный отказ при оставшихся попытках — публикация копии с
//     номером попытки +1 в обменник ступеней ExchangeRetry (ступень — по
//     номеру неудавшейся попытки, плюс разброс до 20 % ступени до
//     публикации), после подтверждения публикации — basic.ack;
//   - отказ на последней попытке (запись журнала не отмечена — например,
//     недоступен PostgreSQL), неразбираемое сообщение и неопубликованный
//     повтор — basic.nack без возврата: сообщение уходит в очередь
//     неразобранных.
type Consumer struct {
	conn    *Conn
	pub     *Publisher
	svc     Deliverer
	o       ConsumerOptions
	pending sync.WaitGroup
}

// NewConsumer — потребитель на соединении conn; повторы публикует pub.
func NewConsumer(conn *Conn, pub *Publisher, svc Deliverer, o ConsumerOptions) *Consumer {
	if o.CriticalWorkers <= 0 {
		o.CriticalWorkers = 5
	}
	if o.DefaultWorkers <= 0 {
		o.DefaultWorkers = 10
	}
	if len(o.Ladder) == 0 {
		o.Ladder = Ladder
	}
	if o.AttemptTimeout <= 0 {
		o.AttemptTimeout = attemptTimeout
	}
	if o.Jitter == nil {
		o.Jitter = delivery.Jitter
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &Consumer{conn: conn, pub: pub, svc: svc, o: o}
}

// prefetchPerWorker — окно выдачи на обработчика: prefetch канала пула
// равен prefetchPerWorker × число обработчиков (12-deployment-plan.md,
// раздел 3.3).
const prefetchPerWorker = 10

// attemptTimeout — предел попытки доставки, как у задания river (умолчание
// river, 1 мин): зависший провайдер не занимает обработчик пула бесконечно.
const attemptTimeout = time.Minute

// stopTimeout — сколько ждать выполняемых попыток при остановке; дальше
// канал закрывается, и неподтверждённые сообщения брокер выдаст снова.
const stopTimeout = 10 * time.Second

// Run обслуживает оба пула до отмены ctx. Недоступный брокер и
// закрытый канал — не ошибка процесса: пул переподключается с паузой
// (до maxBackoff), а задания ждут в исходящей очереди и в брокере.
func (c *Consumer) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	for pool, workers := range map[string]int{PoolCritical: c.o.CriticalWorkers, PoolDefault: c.o.DefaultWorkers} {
		wg.Go(func() { c.runPool(ctx, pool, workers) })
	}
	wg.Wait()
	done := make(chan struct{})
	go func() { c.pending.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(stopTimeout):
	}
	return nil
}

// maxBackoff — наибольшая пауза между попытками подключения пула.
const maxBackoff = 10 * time.Second

func (c *Consumer) runPool(ctx context.Context, pool string, workers int) {
	backoff := 100 * time.Millisecond
	for ctx.Err() == nil {
		started := time.Now()
		err := c.consume(ctx, pool, workers)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > maxBackoff {
			backoff = 100 * time.Millisecond
		}
		c.o.Logger.WarnContext(ctx, "потребитель очереди уведомлений переподключается", "pool", pool,
			"backoff", backoff, "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// consume — один сеанс пула на своём канале: до закрытия канала
// (отказ узла, соединения) либо отмены ctx.
func (c *Consumer) consume(ctx context.Context, pool string, workers int) error {
	ch, err := c.conn.Channel(ctx)
	if err != nil {
		return err
	}
	defer ch.Close() //nolint:errcheck // закрытие канала возвращает неподтверждённые сообщения в очередь
	if err := ch.Qos(prefetchPerWorker*workers, 0, false); err != nil {
		return fmt.Errorf("amqp: prefetch пула %s: %w", pool, err)
	}
	tag := "alveola-" + pool
	deliveries, err := ch.ConsumeWithContext(ctx, QueueOf(pool), tag, false, false, false, false, nil)
	if err != nil {
		return fmt.Errorf("amqp: подписка на %s: %w", QueueOf(pool), err)
	}
	c.o.Logger.InfoContext(ctx, "потребитель очереди уведомлений подписан", "queue", QueueOf(pool), "workers", workers)

	// Попытка, начатая до остановки, доводится до конца с контекстом без
	// отмены: прерванная отправка письма дала бы повтор того, что релей,
	// возможно, уже принял.
	work := context.WithoutCancel(ctx)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				case d, ok := <-deliveries:
					if !ok {
						return
					}
					c.handle(work, stop, pool, d)
				}
			}
		})
	}
	closed := ch.NotifyClose(make(chan *amqp091.Error, 1))
	var reason error
	select {
	case <-ctx.Done():
		_ = ch.Cancel(tag, false) //nolint:errcheck // канал всё равно закрывается
	case e, ok := <-closed:
		if ok && e != nil {
			reason = e
		}
	}
	close(stop)
	waitTimeout(&wg, stopTimeout)
	if reason == nil {
		reason = errors.New("amqp: канал закрыт")
	}
	return reason
}

func waitTimeout(wg *sync.WaitGroup, d time.Duration) {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
	}
}

// handle — попытка доставки сообщения d пула pool.
func (c *Consumer) handle(ctx context.Context, stop <-chan struct{}, pool string, d amqp091.Delivery) {
	args, meta, err := decode(d)
	if err != nil {
		c.o.Logger.ErrorContext(ctx, "сообщение очереди уведомлений не разобрано — в очередь неразобранных",
			"queue", QueueOf(pool), "message_id", d.MessageId, "error", err)
		c.nack(ctx, d)
		return
	}
	c.o.Metrics.Waited(ctx, pool, c.o.Clock.Now().Sub(meta.AvailableAt))
	res, err := c.deliver(ctx, args, meta)
	c.o.Metrics.Attempted(ctx, res)
	attrs := []any{"queue", QueueOf(pool), "delivery_id", args.DeliveryID, "attempt", meta.Attempt,
		"max_attempts", meta.MaxAttempts}
	switch {
	case err == nil:
		if err := d.Ack(false); err != nil {
			c.o.Logger.WarnContext(ctx, "подтверждение сообщения не отправлено: брокер выдаст его снова",
				append(attrs, "error", err)...)
		}
	case meta.Attempt >= meta.MaxAttempts:
		c.o.Logger.ErrorContext(ctx, "попытки доставки исчерпаны без отметки журнала — в очередь неразобранных",
			append(attrs, "error", err)...)
		c.nack(ctx, d)
	default:
		step := StepFor(meta.Attempt, c.o.Ladder)
		delay := time.Duration(float64(step.TTL) * 0.2 * c.o.Jitter())
		c.o.Logger.InfoContext(ctx, "доставка отложена по лестнице повторов",
			append(attrs, "step", step.Name, "error", err)...)
		// Разброс выдерживается вне обработчика: он свободен для
		// следующего сообщения, пока копия ждёт публикации.
		c.pending.Go(func() { c.retry(ctx, stop, pool, d, args, meta, step, delay) })
	}
}

// deliver — попытка с пределом времени. Паника обработчика становится
// ошибкой попытки и идёт по лестнице, как паника исполнителя river: процесс
// serve обслуживает весь монолит, и сообщение не должно его ронять.
func (c *Consumer) deliver(ctx context.Context, args delivery.Args, meta Meta) (res delivery.Result, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("amqp: паника при доставке: %v", r)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, c.o.AttemptTimeout)
	defer cancel()
	return c.svc.Deliver(ctx, args, meta.Attempt, meta.MaxAttempts)
}

// retry публикует копию сообщения в ступень step через delay и
// подтверждает исходное. Отказ публикации (ступень переполнена или
// недоступна) — basic.nack без возврата, в очередь неразобранных: возврат
// в очередь выдал бы сообщение сразу же снова, а RabbitMQ 4.x не считает
// такие возвраты в x-delivery-limit — получился бы бесконечный цикл без
// паузы. Разрыв канала до подтверждения — брокер выдаст сообщение снова,
// и это x-delivery-limit считает.
func (c *Consumer) retry(ctx context.Context, stop <-chan struct{}, pool string, d amqp091.Delivery,
	args delivery.Args, meta Meta, step Step, delay time.Duration) {
	select {
	case <-stop:
		// Остановка или закрытие канала: исходное сообщение не
		// подтверждено, и брокер выдаст его снова.
		return
	case <-time.After(delay):
	}
	next := Meta{Attempt: meta.Attempt + 1, MaxAttempts: meta.MaxAttempts,
		AvailableAt: c.o.Clock.Now().Add(step.TTL)}
	msg, err := message(args, priorityOf(d.Priority), next)
	if err == nil {
		msg.Headers[HeaderRetryStep] = step.Name
		pctx, cancel := context.WithTimeout(ctx, relayTimeout)
		err = c.pub.Publish(pctx, ExchangeRetry, pool, msg)
		cancel()
	}
	if err != nil {
		c.o.Logger.ErrorContext(ctx, "повтор доставки не опубликован — в очередь неразобранных",
			"queue", QueueOf(pool), "delivery_id", args.DeliveryID, "error", err)
		c.nack(ctx, d)
		return
	}
	if err := d.Ack(false); err != nil {
		// Повтор уже в ступени; исходное сообщение брокер выдаст снова —
		// вторая попытка отсеется окончательным состоянием записи либо
		// станет лишней попыткой того же номера.
		c.o.Logger.WarnContext(ctx, "подтверждение сообщения после повтора не отправлено",
			"delivery_id", args.DeliveryID, "error", err)
	}
}

// priorityOf — приоритет river, соответствующий приоритету сообщения
// (для повторной публикации с тем же классом).
func priorityOf(p uint8) int {
	if p >= msgPriorityHigh {
		return 2
	}
	return 3
}

func (c *Consumer) nack(ctx context.Context, d amqp091.Delivery) {
	if err := d.Nack(false, false); err != nil {
		c.o.Logger.WarnContext(ctx, "отказ от сообщения не отправлен: брокер выдаст его снова", "message_id",
			d.MessageId, "error", err)
	}
}
