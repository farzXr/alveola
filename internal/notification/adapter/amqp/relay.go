package amqp

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	amqp091 "github.com/rabbitmq/amqp091-go"

	"alveola/internal/notification/app/delivery"
	"alveola/internal/platform/jobs"
)

// PublishKind — тип задания river исходящей очереди: опубликовать
// задание доставки в RabbitMQ.
const PublishKind = "notification_publish"

// PublishArgs — задание исходящей очереди: аргументы доставки (поля
// delivery.Args на верхнем уровне JSON — по alert_id их находит
// CancelByArg) и размещение по критичности (delivery.Placement).
type PublishArgs struct {
	delivery.Args
	// Pool — пул (critical, default): ключ маршрута обменника
	// ExchangeWork.
	Pool string `json:"pool"`
	// Priority — приоритет river (1 — CRITICAL, 2 — WARNING, 3 — INFO).
	Priority int `json:"priority"`
	// MaxAttempts — предел попыток доставки (не публикации).
	MaxAttempts int `json:"max_attempts"`
}

// Kind — тип задания river (перекрывает delivery.Args.Kind).
func (PublishArgs) Kind() string { return PublishKind }

// relayMaxAttempts — предел попыток публикации: при паузах до
// relayMaxBackoff — около восьми часов недоступности брокера. Дальше
// задание отбрасывается, а запись журнала, оставшаяся QUEUED, видна
// сверке AL-NOTIF-ORPHAN (13-runbook.md, 4.19).
const relayMaxAttempts = 1000

// relayMaxBackoff — наибольшая пауза между попытками публикации:
// восстановление брокера задерживает доставку не более чем на неё.
const relayMaxBackoff = 30 * time.Second

// relayTimeout — предел одной попытки публикации (ожидание канала и
// подтверждения).
const relayTimeout = 15 * time.Second

// Outbox — порт delivery.Queue в режиме RabbitMQ: задание доставки
// ставится не в очередь river исполнителя, а в исходящую очередь river
// (задание PublishKind) — в той же транзакции, что и запись журнала, как
// при очереди river (R0.8.2). Публикацию в брокер выполняет RelayWorker
// после фиксации транзакции: брокер в транзакцию PostgreSQL не входит, а
// публикация до фиксации выпустила бы оповещение об откатившейся тревоге.
// Остальные задания (не delivery.Args) проходят в очередь river без
// изменений.
type Outbox struct {
	q delivery.Queue
}

// NewOutbox — исходящая очередь поверх очереди river схемы notifications.
func NewOutbox(q delivery.Queue) *Outbox { return &Outbox{q: q} }

// Enqueue ставит задание публикации вместо задания доставки: очередь и
// приоритет river — из opts (критическое задание публикуется пулом
// critical river и не ждёт тысячи информационных), предел попыток
// доставки переносится в сообщение.
func (o *Outbox) Enqueue(ctx context.Context, tx pgx.Tx, args jobs.JobArgs, opts *jobs.InsertOpts) error {
	da, ok := args.(delivery.Args)
	if !ok {
		return o.q.Enqueue(ctx, tx, args, opts)
	}
	if opts == nil {
		opts = &jobs.InsertOpts{}
	}
	pa := PublishArgs{Args: da, Pool: poolOf(opts.Queue), Priority: opts.Priority, MaxAttempts: max(opts.MaxAttempts, 1)}
	return o.q.Enqueue(ctx, tx, pa, &jobs.InsertOpts{Queue: pa.Pool, Priority: opts.Priority,
		MaxAttempts: relayMaxAttempts, ScheduledAt: opts.ScheduledAt})
}

// CancelByArg отменяет задания доставки: ещё не опубликованные (задания
// PublishKind) и оставшиеся в очереди river с режима без брокера.
// Опубликованное сообщение из брокера не отзывается: запись журнала уже
// SUPPRESSED (та же транзакция), и потребитель, получив сообщение,
// ничего не отправит (delivery.Service.Deliver: окончательное состояние).
func (o *Outbox) CancelByArg(ctx context.Context, tx pgx.Tx, kind, key, value string) (int, error) {
	n, err := o.q.CancelByArg(ctx, tx, kind, key, value)
	if err != nil || kind != delivery.Kind {
		return n, err
	}
	m, err := o.q.CancelByArg(ctx, tx, PublishKind, key, value)
	return n + m, err
}

// poolOf — пул по очереди river: всё, кроме critical, — default.
func poolOf(queue string) string {
	if queue == jobs.QueueCritical {
		return PoolCritical
	}
	return PoolDefault
}

// RelayWorker — исполнитель исходящей очереди: публикует задание
// доставки в обменник ExchangeWork с подтверждением брокера и завершается
// только после него. Отказ (брокер недоступен, очередь переполнена) —
// повтор с паузой до relayMaxBackoff; задания копятся в PostgreSQL, а не
// теряются (решение реализации R2.4.1).
type RelayWorker struct {
	jobs.WorkerDefaults[PublishArgs]
	pub *Publisher
}

// RegisterRelay регистрирует исполнитель исходящей очереди в клиенте
// очереди схемы notifications (до его запуска).
func RegisterRelay(c *jobs.Client, pub *Publisher) error {
	return jobs.Register(c, &RelayWorker{pub: pub})
}

// Work публикует задание. Момент доступности задания — постановка в
// исходящую очередь: ожидание в очереди (QueueWaitMetric) включает и
// время до публикации, в том числе недоступность брокера.
func (w *RelayWorker) Work(ctx context.Context, job *jobs.Job[PublishArgs]) error {
	available := job.CreatedAt
	if job.ScheduledAt.After(available) && job.Attempt == 1 {
		available = job.ScheduledAt
	}
	msg, err := message(job.Args.Args, job.Args.Priority, Meta{Attempt: 1, MaxAttempts: job.Args.MaxAttempts,
		AvailableAt: available})
	if err != nil {
		return err
	}
	return w.pub.Publish(ctx, ExchangeWork, job.Args.Pool, msg)
}

// Timeout — предел попытки публикации.
func (w *RelayWorker) Timeout(*jobs.Job[PublishArgs]) time.Duration { return relayTimeout }

// NextRetry — пауза 1, 2, 4… с, не более relayMaxBackoff.
func (w *RelayWorker) NextRetry(job *jobs.Job[PublishArgs]) time.Time {
	return time.Now().Add(relayBackoff(job.Attempt))
}

func relayBackoff(attempt int) time.Duration {
	if attempt >= 6 {
		return relayMaxBackoff
	}
	return min(time.Second<<max(attempt-1, 0), relayMaxBackoff)
}

// Заголовки сообщения доставки.
const (
	// HeaderAttempt — номер попытки доставки (с 1).
	HeaderAttempt = "alveola-attempt"
	// HeaderMaxAttempts — предел попыток (delivery.Placement).
	HeaderMaxAttempts = "alveola-max-attempts"
	// HeaderAvailableAt — момент доступности попытки, мс Unix: постановка
	// для первой попытки, публикация в ступень плюс её срок — для повтора.
	HeaderAvailableAt = "alveola-available-at"
)

// Meta — сведения о попытке из заголовков сообщения.
type Meta struct {
	Attempt     int
	MaxAttempts int
	AvailableAt time.Time
}

// Приоритеты сообщений кворумной очереди: у неё два класса — высокий
// (больше 4) и обычный; WARNING выбирается раньше INFO той же очереди
// default (как приоритеты river 2 и 3). CRITICAL — в своей очереди, и
// приоритет ему не нужен.
const (
	msgPriorityHigh   = 5
	msgPriorityNormal = 0
)

// message — сообщение доставки args: тело — JSON delivery.Args,
// MessageId — идентификатор записи журнала (по нему потребитель и
// оператор отождествляют дубликаты), заголовки — Meta.
func message(args delivery.Args, riverPriority int, m Meta) (amqp091.Publishing, error) {
	body, err := json.Marshal(args)
	if err != nil {
		return amqp091.Publishing{}, fmt.Errorf("amqp: сообщение доставки: %w", err)
	}
	prio := uint8(msgPriorityNormal)
	if riverPriority > 0 && riverPriority <= 2 {
		prio = msgPriorityHigh
	}
	return amqp091.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp091.Persistent,
		Priority:     prio,
		MessageId:    args.DeliveryID.String(),
		Type:         delivery.Kind,
		Timestamp:    time.Now(),
		Headers: amqp091.Table{
			HeaderAttempt:     int32(m.Attempt),     //nolint:gosec // номер попытки мал
			HeaderMaxAttempts: int32(m.MaxAttempts), //nolint:gosec // предел попыток мал
			HeaderAvailableAt: m.AvailableAt.UnixMilli(),
		},
		Body: body,
	}, nil
}

// decode — аргументы и сведения о попытке из сообщения d. Ошибка —
// сообщение не разбирается (повреждено, чужое): потребитель отправляет
// его в очередь неразобранных.
func decode(d amqp091.Delivery) (delivery.Args, Meta, error) {
	var args delivery.Args
	if err := json.Unmarshal(d.Body, &args); err != nil {
		return args, Meta{}, fmt.Errorf("amqp: тело сообщения: %w", err)
	}
	m := Meta{Attempt: intHeader(d.Headers, HeaderAttempt), MaxAttempts: intHeader(d.Headers, HeaderMaxAttempts)}
	if m.Attempt < 1 || m.MaxAttempts < 1 {
		return args, Meta{}, fmt.Errorf("amqp: нет заголовков %s, %s", HeaderAttempt, HeaderMaxAttempts)
	}
	if ms := int64(intHeader(d.Headers, HeaderAvailableAt)); ms > 0 {
		m.AvailableAt = time.UnixMilli(ms)
	} else {
		m.AvailableAt = d.Timestamp
	}
	return args, m, nil
}

func intHeader(h amqp091.Table, key string) int {
	switch v := h[key].(type) {
	case int32:
		return int(v)
	case int64:
		return int(v)
	case int:
		return v
	case int16:
		return int(v)
	case int8:
		return int(v)
	default:
		return 0
	}
}
