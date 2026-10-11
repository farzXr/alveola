package inproc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/outbox"
)

// Статусы доставки (platform.bus_deliveries.status).
const (
	statusPending   = "PENDING"
	statusProcessed = "PROCESSED"
	statusFailed    = "FAILED"
)

// Publish принимает пакет записей от публикатора outbox (outbox.Sink) и
// ставит доставку каждому подписчику топика — в одной транзакции:
// журнал доставок и задания river фиксируются вместе или не фиксируются
// вовсе (тогда публикатор outbox повторит пакет).
//
// Задание доставки становится доступным сразу, только если у того же
// подписчика нет незавершённой доставки того же ключа; иначе оно
// ставится в состоянии pending и будет открыто завершением
// предшественницы (finish). Проверка и вставка выполняются под
// консультативной блокировкой ключа подписчика — той же, что берёт
// finish: иначе завершение предшественницы, не увидевшее ещё не
// зафиксированную доставку, оставило бы её задание pending навсегда.
func (b *Bus) Publish(ctx context.Context, msgs []outbox.Message) error {
	return b.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		var params []river.InsertManyParams
		for _, m := range msgs {
			if m.Kind != outbox.KindDomainEvent {
				// Отношения движка авторизации шина не доставляет (R1:
				// отдельный получатель); запись останется в outbox и будет
				// видна метрикой отказов публикатора.
				return fmt.Errorf("msgbus: запись %s вида %s не является доменным событием", m.ID, m.Kind)
			}
			for _, s := range b.subscribers(m.Topic) {
				if err := lockKey(ctx, tx, s.Consumer, m.Key); err != nil {
					return err
				}
				var blocked bool
				err := tx.QueryRow(ctx, `
					WITH inserted AS (
					    INSERT INTO platform.bus_deliveries (consumer, event_id, topic, partition_key)
					    VALUES ($1, $2, $3, $4)
					    ON CONFLICT (consumer, event_id) DO NOTHING
					    RETURNING delivery_seq)
					SELECT EXISTS (
					    SELECT 1 FROM platform.bus_deliveries p, inserted
					    WHERE p.consumer = $1 AND p.partition_key = $4
					      AND p.status = 'PENDING' AND p.delivery_seq < inserted.delivery_seq)
					FROM inserted`,
					s.Consumer, m.ID, m.Topic, m.Key).Scan(&blocked)
				if errors.Is(err, pgx.ErrNoRows) {
					continue // событие уже передано этому подписчику: повтор публикатора
				}
				if err != nil {
					return fmt.Errorf("msgbus: журнал доставок: %w", err)
				}
				params = append(params, river.InsertManyParams{
					Args:       newDeliveryArgs(s.Consumer, m),
					InsertOpts: &river.InsertOpts{Pending: blocked},
				})
			}
		}
		if len(params) == 0 {
			return nil
		}
		res, err := b.river.InsertManyTx(ctx, tx, params)
		if err != nil {
			return fmt.Errorf("msgbus: постановка заданий: %w", err)
		}
		// Номер задания нужен, чтобы открыть его по завершении
		// предшественницы. Доставка определяется по аргументам задания, а
		// не по позиции в ответе: порядок результатов вставки river не
		// обещает.
		for _, r := range res {
			var a deliveryArgs
			if err := json.Unmarshal(r.Job.EncodedArgs, &a); err != nil {
				return fmt.Errorf("msgbus: аргументы задания %d: %w", r.Job.ID, err)
			}
			if _, err := tx.Exec(ctx, `
				UPDATE platform.bus_deliveries SET job_id = $3
				WHERE consumer = $1 AND event_id = $2`,
				a.Consumer, a.EventID, r.Job.ID); err != nil {
				return fmt.Errorf("msgbus: журнал доставок: %w", err)
			}
		}
		return nil
	})
}

// lockKey берёт консультативную блокировку очереди ключа подписчика до
// конца транзакции tx. Ключ блокировки — 64-битный хеш строки, как у
// outbox.Writer; совпадение хешей разных ключей лишь заставляет одну
// транзакцию подождать другую.
func lockKey(ctx context.Context, tx pgx.Tx, consumer, key string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		"msgbus:"+consumer+":"+key); err != nil {
		return fmt.Errorf("msgbus: блокировка ключа: %w", err)
	}
	return nil
}

// deliveryArgs — задание river: доставка одного события одному
// подписчику. Событие хранится в задании целиком: обработчику не нужно
// читать outbox чужой схемы.
type deliveryArgs struct {
	Consumer    string          `json:"consumer"`
	EventID     uuid.UUID       `json:"event_id"`
	Topic       string          `json:"topic"`
	EventType   string          `json:"event_type"`
	TenantID    uuid.UUID       `json:"tenant_id"`
	Key         string          `json:"partition_key"`
	Payload     json.RawMessage `json:"payload"`
	OccurredAt  time.Time       `json:"occurred_at"`
	Traceparent string          `json:"traceparent,omitempty"`
}

// Kind — тип задания river.
func (deliveryArgs) Kind() string { return "msgbus.delivery" }

func newDeliveryArgs(consumer string, m outbox.Message) deliveryArgs {
	return deliveryArgs{
		Consumer:    consumer,
		EventID:     m.ID,
		Topic:       m.Topic,
		EventType:   m.EventType,
		TenantID:    m.TenantID,
		Key:         m.Key,
		Payload:     m.Payload,
		OccurredAt:  m.CreatedAt,
		Traceparent: m.Traceparent,
	}
}

func (a deliveryArgs) event() msgbus.Event {
	return msgbus.Event{
		ID:          a.EventID,
		Topic:       a.Topic,
		Type:        a.EventType,
		TenantID:    a.TenantID,
		Key:         a.Key,
		Payload:     a.Payload,
		OccurredAt:  a.OccurredAt,
		Traceparent: a.Traceparent,
	}
}

// deliveryWorker выполняет доставку.
type deliveryWorker struct {
	river.WorkerDefaults[deliveryArgs]
	bus *Bus
}

// Work вызывает обработчик подписчика.
//
// Повторное выполнение задания, доставка которого уже завершена,
// обработчик не вызывает (идемпотентность по event_id). Временный отказ
// обработчика возвращается river: задание будет повторено с отсрочкой, а
// следующие события ключа остаются в pending до успеха. Дефект данных и
// исчерпанные попытки записывают событие в очередь неразобранных и
// завершают доставку со статусом FAILED — ключ не стоит вечно.
func (w *deliveryWorker) Work(ctx context.Context, job *river.Job[deliveryArgs]) error {
	a := job.Args
	b := w.bus

	sub, ok := b.subscription(a.Consumer)
	if !ok {
		// Подписка удалена из кода, а задания остались: доставка
		// завершается отказом, чтобы не держать очередь ключа.
		if err := b.finish(ctx, a, statusFailed); err != nil {
			return err
		}
		return river.JobCancel(fmt.Errorf("msgbus: потребитель %q не зарегистрирован", a.Consumer))
	}

	seq, pending, err := b.delivery(ctx, a)
	if err != nil {
		return err
	}
	if !pending {
		b.m.handled.Add(ctx, 1, b.m.attrs(a.Consumer, "duplicate"))
		return nil
	}

	ctx, span := b.startSpan(ctx, a)
	defer span.End()
	if a.TenantID != uuid.Nil {
		ctx = otel.WithTenantID(ctx, a.TenantID)
	}

	herr := sub.Handler(ctx, a.event())
	if herr == nil {
		b.m.handled.Add(ctx, 1, b.m.attrs(a.Consumer, "processed"))
		return b.finish(ctx, a, statusProcessed)
	}
	span.RecordError(herr)
	span.SetStatus(codes.Error, "обработчик вернул ошибку")

	// Дефект данных — в очередь неразобранных сразу; временный отказ —
	// повтор с отсрочкой, а в очередь — когда попытки исчерпаны
	// (06-data-contracts.md, раздел 3.8; 00-conventions.md, раздел 11.2).
	cls := msgbus.Classify(herr)
	exhausted := job.Attempt >= job.MaxAttempts
	if !cls.Defect && !exhausted {
		b.m.handled.Add(ctx, 1, b.m.attrs(a.Consumer, "retry"))
		b.logger.WarnContext(ctx, "обработчик события вернул ошибку, будет повтор",
			"consumer", a.Consumer, "event_id", a.EventID, "topic", a.Topic,
			"attempt", job.Attempt, "err", herr)
		return herr
	}

	// Сначала очередь неразобранных, затем отметка доставки. Отказ записи
	// в очередь возвращается river: задание будет повторено, ключ стоит —
	// сообщение не теряется (10b/11-dlq-producer.puml, ErrDLQUnavailable).
	// Повторная запись того же отказа попадает в ту же строку
	// (msgbus.DeadLetterID).
	replayable := cls.Class.Replayable()
	if !cls.Defect {
		replayable = true // временный отказ: переигрывание после устранения причины
	}
	if err := b.opts.DeadLetters.Put(ctx, deadLetter(a, seq, cls.Class, replayable, job.Attempt-1, herr)); err != nil {
		return errors.Join(herr, err)
	}
	if err := b.finish(ctx, a, statusFailed); err != nil {
		return errors.Join(herr, err)
	}
	b.m.handled.Add(ctx, 1, b.m.attrs(a.Consumer, "failed"))
	b.logger.ErrorContext(ctx, "событие не обработано и записано в очередь неразобранных",
		"consumer", a.Consumer, "event_id", a.EventID, "topic", a.Topic,
		"failure_class", string(cls.Class), "attempts", job.Attempt, "err", herr)
	if cls.Defect {
		// Повтор не поможет: задание отменяется, а не ждёт исчерпания попыток.
		return river.JobCancel(herr)
	}
	return herr // попытки исчерпаны: river переводит задание в discarded
}

// deadLetter — неразобранное сообщение по заданию доставки. Внутри
// процесса партиций нет: партиция 0, смещение — номер доставки
// потребителю (delivery_seq).
func deadLetter(a deliveryArgs, seq int64, class msgbus.FailureClass, replayable bool, retries int, cause error) msgbus.DeadLetter {
	headers := map[string]string{
		"event_id":   a.EventID.String(),
		"event_type": a.EventType,
	}
	if a.TenantID != uuid.Nil {
		headers["tenant_id"] = a.TenantID.String()
	}
	if a.Traceparent != "" {
		headers["traceparent"] = a.Traceparent
	}
	return msgbus.DeadLetter{
		ID:                msgbus.DeadLetterID(a.Consumer, a.EventID),
		TenantID:          a.TenantID,
		OriginalTopic:     a.Topic,
		OriginalPartition: 0,
		OriginalOffset:    seq,
		OriginalKey:       []byte(a.Key),
		OriginalPayload:   a.Payload,
		OriginalHeaders:   headers,
		FailureClass:      class,
		FailureMessage:    cause.Error(),
		Replayable:        replayable,
		ConsumerGroup:     a.Consumer,
		RetryCount:        max(retries, 0),
	}
}

// delivery возвращает номер доставки и признак «ещё не завершена».
func (b *Bus) delivery(ctx context.Context, a deliveryArgs) (int64, bool, error) {
	var (
		status string
		seq    int64
	)
	err := b.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT status, delivery_seq FROM platform.bus_deliveries WHERE consumer = $1 AND event_id = $2`,
			a.Consumer, a.EventID).Scan(&status, &seq)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// Запись удалена очисткой: доставка давно завершена.
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("msgbus: журнал доставок: %w", err)
	}
	return seq, status == statusPending, nil
}

// finish отмечает исход доставки и открывает задание следующего события
// того же ключа у того же подписчика. Блокировка ключа — та же, что в
// Publish.
func (b *Bus) finish(ctx context.Context, a deliveryArgs, status string) error {
	err := b.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		if err := lockKey(ctx, tx, a.Consumer, a.Key); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE platform.bus_deliveries SET status = $3, finished_at = now()
			WHERE consumer = $1 AND event_id = $2 AND status = 'PENDING'`,
			a.Consumer, a.EventID, status)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return nil // завершена другим выполнением того же задания
		}
		var next *int64
		err = tx.QueryRow(ctx, `
			SELECT job_id FROM platform.bus_deliveries
			WHERE consumer = $1 AND partition_key = $2 AND status = 'PENDING'
			ORDER BY delivery_seq LIMIT 1`, a.Consumer, a.Key).Scan(&next)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && next == nil) {
			return nil
		}
		if err != nil {
			return err
		}
		// JobRetryTx делает задание в состоянии pending доступным; для
		// уже доступного задания это не меняет ничего.
		_, err = b.river.JobRetryTx(ctx, tx, *next)
		return err
	})
	if err != nil {
		return fmt.Errorf("msgbus: завершение доставки %s/%s: %w", a.Consumer, a.EventID, err)
	}
	return nil
}

// startSpan продолжает трассу производителя: traceparent события
// становится родителем спана обработки (13a-technology-stack.md, раздел 7).
func (b *Bus) startSpan(ctx context.Context, a deliveryArgs) (context.Context, trace.Span) {
	if a.Traceparent != "" {
		ctx = propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": a.Traceparent})
	}
	return otelapi.Tracer("alveola/internal/platform/msgbus").Start(ctx, "msgbus deliver "+a.Topic,
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			attribute.String("messaging.system", "alveola.inproc"),
			attribute.String("messaging.destination.name", a.Topic),
			attribute.String("messaging.consumer.group.name", a.Consumer),
			attribute.String("messaging.message.id", a.EventID.String()),
		))
}

// cleanupArgs — периодическое задание очистки журнала доставок.
type cleanupArgs struct{}

// Kind — тип задания river.
func (cleanupArgs) Kind() string { return "msgbus.cleanup" }

type cleanupWorker struct {
	river.WorkerDefaults[cleanupArgs]
	bus *Bus
}

// Work удаляет завершённые доставки старше срока хранения (незавершённые
// не удаляются никогда: по ним открываются следующие события ключа) и
// неразобранные сообщения старше 14 суток (И-7).
func (w *cleanupWorker) Work(ctx context.Context, _ *river.Job[cleanupArgs]) error {
	if err := w.bus.cleanup(ctx); err != nil {
		return err
	}
	_, err := w.bus.opts.DeadLetters.Purge(ctx)
	return err
}

func (b *Bus) cleanup(ctx context.Context) error {
	return b.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			DELETE FROM platform.bus_deliveries
			WHERE status <> 'PENDING' AND finished_at < now() - make_interval(secs => $1)`,
			b.opts.Retention.Seconds())
		return err
	})
}

// busMetrics — показатели шины. Метки — имя потребителя (перечень задан
// кодом) и исход; ни организации, ни устройства (00-conventions.md,
// раздел 13).
type busMetrics struct {
	handled metric.Int64Counter
}

func newBusMetrics(mp metric.MeterProvider) (busMetrics, error) {
	handled, err := mp.Meter("alveola/internal/platform/msgbus").Int64Counter("alveola_msgbus_deliveries",
		metric.WithDescription("Выполнения доставок событий подписчикам по исходу: processed, retry, failed, duplicate"))
	if err != nil {
		return busMetrics{}, err
	}
	return busMetrics{handled: handled}, nil
}

func (busMetrics) attrs(consumer, outcome string) metric.AddOption {
	return metric.WithAttributes(attribute.String("consumer", consumer), attribute.String("outcome", outcome))
}
