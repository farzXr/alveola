package main

import (
	"context"
	"errors"
	"log/slog"

	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/errgroup"

	notificationamqp "alveola/internal/notification/adapter/amqp"
	notificationdelivery "alveola/internal/notification/app/delivery"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/pg"
)

// NotificationJobs — очередь доставки модуля Notifications (схема
// notifications, R0.8.2): задания доставки оповещений о тревогах. С
// R2.4.1 при заданном rabbitmq.url доставку выполняют выделенные пулы
// потребителей очередей RabbitMQ (решение Р-12), а очередь river схемы
// notifications остаётся исходящей: задание публикации ставится в
// транзакции записи журнала и публикуется в брокер после фиксации.
type NotificationJobs struct {
	*jobs.Client
	broker *notificationBroker
}

// notificationBroker — соединения с брокером, публикатор и потребитель
// очереди уведомлений. Соединений два: брокер при перегрузке блокирует
// публикующее соединение целиком (connection.blocked), и потребители на нём
// не смогли бы подтверждать доставку — именно тогда, когда критические
// оповещения нужнее всего (R2.4.2).
type notificationBroker struct {
	cfg      config.RabbitMQ
	consume  *notificationamqp.Conn
	pub      *notificationamqp.Publisher
	consumer *notificationamqp.Consumer
	logger   *slog.Logger
}

// relayChannels — каналов публикации: по одному на исполнителя очереди
// river схемы notifications (critical — 10, default — 5, platform/jobs) и
// запас на повторы потребителя.
const relayChannels = 20

// newNotificationJobs — очередь доставки модуля Notifications в схеме
// notifications (R0.8.2): таблица-очередь оповещений с очередями critical
// и default. Таблицы — Go-миграция 0080201_notifications_river.go. С
// R2.4.1 при заданном rabbitmq.url — ещё соединения с RabbitMQ:
// устанавливаются при первой публикации или подписке, поэтому
// недоступный брокер не останавливает запуск (задания ждут в исходящей
// очереди).
func newNotificationJobs(cfg config.Config, pool *pg.Pool, logger *slog.Logger) (*NotificationJobs, func(), error) {
	c, err := jobs.New(pool, jobs.Config{Schema: "notifications", Logger: logger})
	if err != nil {
		return nil, nil, err
	}
	q := &NotificationJobs{Client: c}
	r := cfg.RabbitMQ
	if r.URL == "" {
		return q, func() {}, nil
	}
	dial := func(role string) (*notificationamqp.Conn, error) {
		return notificationamqp.NewConn(notificationamqp.Config{URL: r.URL, Username: r.Username,
			Password: r.Password.Reveal(), CAFile: r.CAFile, Declare: r.DeclareTopology,
			Name: "alveola-" + cfg.App.InstanceID + "-" + role, Logger: logger})
	}
	publish, err := dial("publish")
	if err != nil {
		return nil, nil, err
	}
	consume, err := dial("consume")
	if err != nil {
		return nil, nil, errors.Join(err, publish.Close())
	}
	q.broker = &notificationBroker{cfg: r, consume: consume, pub: notificationamqp.NewPublisher(publish, relayChannels),
		logger: logger}
	return q, func() {
		for _, c := range []*notificationamqp.Conn{consume, publish} {
			if err := c.Close(); err != nil {
				logger.Warn("соединение с RabbitMQ закрыто с ошибкой", "error", err)
			}
		}
	}, nil
}

// Queue — порт delivery.Queue: очередь river (R0.8.2) либо исходящая
// очередь к RabbitMQ (R2.4.1).
func (q *NotificationJobs) Queue() notificationdelivery.Queue {
	if q.broker == nil {
		return q.Client
	}
	return notificationamqp.NewOutbox(q.Client)
}

// RegisterBroker регистрирует исполнитель исходящей очереди и собирает
// потребителей очередей RabbitMQ (до запуска очереди); без брокера ничего
// не делает. Исполнитель river заданий доставки остаётся
// зарегистрированным и при брокере: он дорабатывает задания, поставленные
// до включения брокера.
func (q *NotificationJobs) RegisterBroker(svc *notificationdelivery.Service, clk clock.Clock, mp metric.MeterProvider) error {
	if q.broker == nil {
		return nil
	}
	if err := notificationamqp.RegisterRelay(q.Client, q.broker.pub); err != nil {
		return err
	}
	metrics, err := notificationdelivery.NewMetrics(mp)
	if err != nil {
		return err
	}
	q.broker.consumer = notificationamqp.NewConsumer(q.broker.consume, q.broker.pub, svc, notificationamqp.ConsumerOptions{
		CriticalWorkers: q.broker.cfg.CriticalWorkers, DefaultWorkers: q.broker.cfg.DefaultWorkers,
		Metrics: metrics, Clock: clk, Logger: q.broker.logger})
	return nil
}

// Run выполняет очередь river и, при брокере, потребителей RabbitMQ до
// отмены ctx. Недоступный брокер — не отказ: потребители переподключаются
// сами.
func (q *NotificationJobs) Run(ctx context.Context) error {
	if q.broker == nil || q.broker.consumer == nil {
		return q.Client.Run(ctx)
	}
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error { return q.Client.Run(gctx) })
	g.Go(func() error { return q.broker.consumer.Run(gctx) })
	return g.Wait()
}
