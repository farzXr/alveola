package kafka

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/twmb/franz-go/pkg/kgo"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/otel"
)

// Статусы доставки (platform.bus_deliveries.status). PENDING шина Kafka не
// пишет: строка появляется, когда доставка завершена.
const (
	statusProcessed = "PROCESSED"
	statusFailed    = "FAILED"
)

// Параметры чтения.
const (
	// pollRecords — записей за один опрос клиента.
	pollRecords = 1000
	// maxQueued — записей в очереди раздела, после которых чтение раздела
	// приостанавливается до разбора половины: медленный обработчик не
	// копит в памяти всё, что успел прочитать клиент.
	maxQueued = 2000
	// warnEvery — не чаще одного предупреждения об ошибке чтения
	// подписки за этот период: клиент повторяет запрос сам, и ошибка
	// недоступного брокера приходит с каждым опросом.
	warnEvery = time.Minute
)

// consumer — подписка: клиент Kafka её принципала и обработчики разделов.
type consumer struct {
	b         *Bus
	sub       msgbus.Subscription
	principal string
	group     bool
	cl        *kgo.Client

	mu       sync.Mutex
	parts    map[int32]*partition
	lastWarn time.Time
}

func newConsumer(b *Bus, s msgbus.Subscription) (*consumer, error) {
	principal, err := b.consumerPrincipal(s.Consumer)
	if err != nil {
		return nil, err
	}
	c := &consumer{b: b, sub: s, principal: principal, group: !s.Broadcast, parts: map[int32]*partition{}}
	opts := []kgo.Opt{kgo.ConsumeTopics(s.Topic)}
	if c.group {
		opts = append(opts,
			kgo.ConsumerGroup(s.Consumer),
			// Решение реализации: новая группа читает топик с начала, потому
			// что при первом запуске публикатор outbox и группа стартуют
			// одновременно и чтение с конца теряло бы события, записанные
			// до присоединения группы (doc.go, «Начальное смещение»).
			kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
			// Смещение фиксируется только у обработанных записей
			// (MarkCommitRecords): раз в 5 с, при отзыве разделов и при
			// остановке.
			kgo.AutoCommitMarks(),
			// Отзыв разделов не вклинивается между опросом и раздачей
			// записей по разделам: записи отозванного раздела не попадут к
			// обработчику после его остановки.
			kgo.BlockRebalanceOnPoll(),
			kgo.OnPartitionsAssigned(c.assigned),
			kgo.OnPartitionsRevoked(c.revoked),
			kgo.OnPartitionsLost(c.lost),
		)
	} else {
		// Широковещательная подписка: без группы, с конца — пропущенное до
		// запуска реплики событие ей не нужно (msgbus.Subscription.Broadcast).
		opts = append(opts, kgo.ConsumeResetOffset(kgo.NewOffset().AtEnd()))
	}
	if c.cl, err = b.client(principal, opts...); err != nil {
		return nil, err
	}
	return c, nil
}

// run опрашивает клиента и раздаёт записи обработчикам разделов до отмены
// ctx, затем останавливает обработчики и фиксирует обработанные смещения.
func (c *consumer) run(ctx context.Context) error {
	defer c.shutdown(ctx)
	for {
		fetches := c.cl.PollRecords(ctx, pollRecords)
		if ctx.Err() != nil || fetches.IsClientClosed() {
			c.cl.AllowRebalance()
			return nil
		}
		fetches.EachError(func(topic string, part int32, err error) { c.fetchError(ctx, topic, part, err) })
		fetches.EachPartition(func(fp kgo.FetchTopicPartition) {
			if len(fp.Records) == 0 {
				return
			}
			if p := c.partition(ctx, fp.Partition); p != nil {
				p.push(fp.Records)
			}
		})
		c.cl.AllowRebalance()
	}
}

// partition возвращает обработчик раздела. У группы обработчики заводит
// assigned; запись раздела без обработчика у группы невозможна
// (BlockRebalanceOnPoll), а если и пришла — не обрабатывается и не
// отмечается: её прочитает владелец раздела. Без группы разделы не
// отзываются, и обработчик заводится при первой записи.
func (c *consumer) partition(ctx context.Context, id int32) *partition {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.parts[id]
	if !ok && !c.group {
		p = newPartition(ctx, c, id)
		c.parts[id] = p
	}
	return p
}

func (c *consumer) assigned(ctx context.Context, _ *kgo.Client, assigned map[string][]int32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range assigned[c.sub.Topic] {
		if _, ok := c.parts[id]; !ok {
			c.parts[id] = newPartition(ctx, c, id)
		}
	}
}

// revoked останавливает обработчики отозванных разделов (выполняемый
// обработчик события завершается, не дольше stopTimeout) и фиксирует
// обработанные смещения: новый владелец продолжит с первой
// необработанной записи.
func (c *consumer) revoked(ctx context.Context, cl *kgo.Client, revoked map[string][]int32) {
	c.stop(revoked[c.sub.Topic])
	if err := cl.CommitMarkedOffsets(ctx); err != nil && ctx.Err() == nil {
		c.b.logger.WarnContext(ctx, "фиксация смещений при отзыве разделов", "consumer", c.sub.Consumer, "err", err)
	}
}

// lost — разделы потеряны (сеанс группы истёк): фиксировать смещения
// поздно, их уже читает другой участник.
func (c *consumer) lost(_ context.Context, _ *kgo.Client, lost map[string][]int32) {
	c.stop(lost[c.sub.Topic])
}

// shutdown останавливает все обработчики и фиксирует обработанные
// смещения перед выходом из группы.
func (c *consumer) shutdown(ctx context.Context) {
	c.mu.Lock()
	ids := make([]int32, 0, len(c.parts))
	for id := range c.parts {
		ids = append(ids, id)
	}
	c.mu.Unlock()
	c.stop(ids)
	if !c.group {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	if err := c.cl.CommitMarkedOffsets(cctx); err != nil {
		c.b.logger.WarnContext(ctx, "фиксация смещений при остановке", "consumer", c.sub.Consumer, "err", err)
	}
}

// stop останавливает обработчики разделов ids и ждёт их завершения:
// мягко, а по истечении stopTimeout — с отменой контекста обработчика.
func (c *consumer) stop(ids []int32) {
	c.mu.Lock()
	var stopping []*partition
	for _, id := range ids {
		if p, ok := c.parts[id]; ok {
			delete(c.parts, id)
			close(p.stopping)
			stopping = append(stopping, p)
		}
	}
	c.mu.Unlock()
	if len(stopping) == 0 {
		return
	}
	t := time.AfterFunc(stopTimeout, func() {
		for _, p := range stopping {
			p.cancel()
		}
	})
	defer t.Stop()
	for _, p := range stopping {
		<-p.done
		p.cancel()
	}
}

// fetchError — ошибка чтения. Отказ в правах — дефект развёртывания: Run
// вернёт ошибку. Остальные ошибки клиент повторяет сам; они пишутся в
// журнал не чаще warnEvery.
func (c *consumer) fetchError(ctx context.Context, topic string, part int32, err error) {
	if authError(err) {
		c.b.fail(fmt.Errorf("msgbus/kafka: подписка %s (принципал %s) на %s: %w", c.sub.Consumer, c.principal, topic, err))
		return
	}
	c.mu.Lock()
	now := time.Now()
	warn := now.Sub(c.lastWarn) >= warnEvery
	if warn {
		c.lastWarn = now
	}
	c.mu.Unlock()
	if warn {
		c.b.logger.WarnContext(ctx, "ошибка чтения подписки", "consumer", c.sub.Consumer, "topic", topic, "partition", part, "err", err)
	}
}

// partition — обработчик одного раздела: записи раздела строго по
// порядку, одна за другой.
type partition struct {
	c  *consumer
	id int32

	// stopping закрывается при отзыве раздела и остановке: обработчик
	// дорабатывает текущее событие и выходит.
	stopping chan struct{}
	// ctx — контекст обработчика события; cancel — жёсткая остановка.
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	wake   chan struct{}

	mu    sync.Mutex
	queue []*kgo.Record
	// Причины приостановки чтения раздела: отсрочка повтора и
	// переполненная очередь. Раздел стоит, пока есть хоть одна.
	backoff, full, paused bool
}

// newPartition запускает обработчик раздела. Контекст обработчика
// событий не наследует отмену ctx (контекст опроса или клиента): раздел
// останавливается мягко через stopping, а жёстко — cancel.
func newPartition(ctx context.Context, c *consumer, id int32) *partition {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	p := &partition{
		c: c, id: id,
		stopping: make(chan struct{}),
		ctx:      ctx, cancel: cancel,
		done: make(chan struct{}),
		wake: make(chan struct{}, 1),
	}
	go p.run() //nolint:contextcheck // контекст обработчика — p.ctx: значения ctx без его отмены
	return p
}

// push добавляет записи в очередь раздела.
func (p *partition) push(recs []*kgo.Record) {
	p.mu.Lock()
	p.queue = append(p.queue, recs...)
	if len(p.queue) >= maxQueued {
		p.full = true
		p.syncPauseLocked()
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// next — следующая запись раздела; false — раздел остановлен.
func (p *partition) next() (*kgo.Record, bool) {
	for {
		select {
		case <-p.stopping:
			return nil, false
		default:
		}
		p.mu.Lock()
		if len(p.queue) > 0 {
			r := p.queue[0]
			p.queue[0] = nil
			p.queue = p.queue[1:]
			if p.full && len(p.queue) <= maxQueued/2 {
				p.full = false
				p.syncPauseLocked()
			}
			p.mu.Unlock()
			return r, true
		}
		p.mu.Unlock()
		select {
		case <-p.stopping:
			return nil, false
		case <-p.wake:
		}
	}
}

func (p *partition) setBackoff(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.backoff = on
	p.syncPauseLocked()
}

// syncPauseLocked приостанавливает или возобновляет чтение раздела по
// причинам backoff и full. Записи, которые клиент уже прочитал, но не
// отдал, при паузе им отбрасываются без сдвига позиции чтения и будут
// прочитаны снова после возобновления.
func (p *partition) syncPauseLocked() {
	want := p.backoff || p.full
	if want == p.paused {
		return
	}
	p.paused = want
	tp := map[string][]int32{p.c.sub.Topic: {p.id}}
	if want {
		p.c.cl.PauseFetchPartitions(tp)
	} else {
		p.c.cl.ResumeFetchPartitions(tp)
	}
}

func (p *partition) run() {
	defer close(p.done)
	defer func() {
		// Пауза переживает отзыв раздела: снять её, иначе раздел,
		// вернувшийся этой реплике, не читался бы.
		p.mu.Lock()
		p.backoff, p.full = false, false
		p.syncPauseLocked()
		p.mu.Unlock()
	}()
	for {
		rec, ok := p.next()
		if !ok {
			return
		}
		if !p.process(rec) {
			return
		}
		if p.c.group {
			p.c.cl.MarkCommitRecords(rec)
		}
	}
}

// process доставляет запись обработчику подписки. true — доставка
// завершена (обработана, повтор, неразобранное), и смещение можно
// фиксировать; false — раздел остановлен раньше, запись прочитает
// следующий владелец раздела.
//
// Временный отказ обработчика — повтор той же записи с экспоненциальной
// отсрочкой, чтение раздела на это время приостановлено, следующие
// записи ждут (06-data-contracts.md, раздел 3.8). Дефект данных и
// исчерпанные попытки — запись в очередь неразобранных и отметка FAILED.
// Отказ PostgreSQL (журнал доставок, очередь неразобранных) — тоже повтор
// с отсрочкой: запись не теряется и не обрабатывается повторно без нужды.
func (p *partition) process(rec *kgo.Record) bool {
	c, b := p.c, p.c.b
	defer p.setBackoff(false)
	ev, perr := eventOf(rec)

	// Переигранная запись (R2.2.4) предназначена одному потребителю:
	// остальные её уже обработали либо записали свой отказ.
	replayFor := header(rec, headerReplayConsumer)
	if replayFor != "" && replayFor != c.sub.Consumer {
		b.m.handled.Add(p.ctx, 1, b.m.attrs(c.sub.Consumer, "duplicate"))
		return true
	}

	if perr == nil && c.group {
		var dup bool
		if !p.retry("журнал доставок", func(ctx context.Context) (err error) {
			dup, err = b.delivered(ctx, c.sub.Consumer, ev.ID, replayFor != "")
			return err
		}) {
			return false
		}
		if dup {
			b.m.handled.Add(p.ctx, 1, b.m.attrs(c.sub.Consumer, "duplicate"))
			return true
		}
	}

	for attempt := 1; ; attempt++ {
		herr := perr
		if herr == nil {
			herr = p.handle(rec, ev)
		}
		if herr == nil {
			b.m.handled.Add(p.ctx, 1, b.m.attrs(c.sub.Consumer, "processed"))
			return !c.group || p.retry("журнал доставок", func(ctx context.Context) error {
				return b.finish(ctx, c.sub.Consumer, rec, ev, statusProcessed)
			})
		}
		cls := msgbus.Classify(herr)
		if !cls.Defect && attempt < b.opts.MaxAttempts {
			b.m.handled.Add(p.ctx, 1, b.m.attrs(c.sub.Consumer, "retry"))
			b.logger.WarnContext(p.ctx, "обработчик события вернул ошибку, будет повтор",
				"consumer", c.sub.Consumer, "event_id", ev.ID, "topic", rec.Topic, "partition", rec.Partition,
				"offset", rec.Offset, "attempt", attempt, "err", herr)
			if !p.sleep(b.backoff(attempt)) {
				return false
			}
			continue
		}

		// Сначала очередь неразобранных, затем отметка доставки: отказ
		// записи в очередь — повтор с остановкой раздела (10b/11,
		// ErrDLQUnavailable), запись не теряется. Повторная запись того же
		// отказа попадает в ту же строку (msgbus.DeadLetterID).
		replayable := cls.Class.Replayable() || !cls.Defect
		dl := deadLetter(c.sub.Consumer, rec, ev, cls.Class, replayable, attempt-1+priorRetries(rec), herr)
		if !p.retry("очередь неразобранных", func(ctx context.Context) error { return b.Put(ctx, dl) }) {
			return false
		}
		if c.group && !p.retry("журнал доставок", func(ctx context.Context) error {
			return b.finish(ctx, c.sub.Consumer, rec, ev, statusFailed)
		}) {
			return false
		}
		b.m.handled.Add(p.ctx, 1, b.m.attrs(c.sub.Consumer, "failed"))
		b.logger.ErrorContext(p.ctx, "событие не обработано и записано в очередь неразобранных",
			"consumer", c.sub.Consumer, "event_id", ev.ID, "topic", rec.Topic, "partition", rec.Partition,
			"offset", rec.Offset, "failure_class", string(cls.Class), "attempts", attempt, "err", herr)
		return true
	}
}

// handle вызывает обработчик подписки в спане, продолжающем трассу
// производителя.
func (p *partition) handle(rec *kgo.Record, ev msgbus.Event) error {
	ctx, span := p.startSpan(rec, ev)
	defer span.End()
	if ev.TenantID != uuid.Nil {
		ctx = otel.WithTenantID(ctx, ev.TenantID)
	}
	// Тело Avro — в JSON полей схемы (R2.2.3): обработчик получает тот же
	// вид тела, что от внутрипроцессной шины. Ошибка уже классифицирована:
	// реестр недоступен — повтор, тело вне схемы — дефект SCHEMA_INVALID.
	// Символ перечисления новее схемы читателя заменён UNKNOWN: событие
	// идёт обработчику (он решает, нужен ли DLQ), замена — в счётчик.
	payload, unknown, err := p.c.b.schemas.decode(ctx, rec.Topic, rec.Value)
	for _, enum := range unknown {
		p.c.b.m.unknownEnum.Add(ctx, 1, metric.WithAttributes(
			attribute.String("consumer", p.c.sub.Consumer), attribute.String("topic", rec.Topic), attribute.String("enum", enum)))
	}
	if err == nil {
		ev.Payload = payload
		err = p.c.sub.Handler(ctx, ev)
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "обработчик вернул ошибку")
	}
	return err
}

func (p *partition) startSpan(rec *kgo.Record, ev msgbus.Event) (context.Context, trace.Span) {
	ctx := p.ctx
	if ev.Traceparent != "" {
		ctx = propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": ev.Traceparent})
	}
	attrs := []attribute.KeyValue{
		attribute.String("messaging.system", "kafka"),
		attribute.String("messaging.destination.name", rec.Topic),
		attribute.Int("messaging.destination.partition.id", int(rec.Partition)),
		attribute.Int64("messaging.kafka.offset", rec.Offset),
		attribute.String("messaging.message.id", ev.ID.String()),
	}
	if p.c.group {
		attrs = append(attrs, attribute.String("messaging.consumer.group.name", p.c.sub.Consumer))
	}
	return otelapi.Tracer("alveola/internal/platform/msgbus").Start(ctx, "msgbus deliver "+rec.Topic,
		trace.WithSpanKind(trace.SpanKindConsumer), trace.WithAttributes(attrs...))
}

// retry выполняет fn до успеха с экспоненциальной отсрочкой между
// попытками; false — раздел остановлен раньше.
func (p *partition) retry(what string, fn func(context.Context) error) bool {
	for attempt := 1; ; attempt++ {
		err := fn(p.ctx)
		if err == nil {
			return true
		}
		if p.ctx.Err() != nil {
			return false
		}
		p.c.b.logger.WarnContext(p.ctx, "шина: отказ записи, будет повтор", "what", what,
			"consumer", p.c.sub.Consumer, "partition", p.id, "attempt", attempt, "err", err)
		if !p.sleep(p.c.b.backoff(attempt)) {
			return false
		}
	}
}

// sleep ждёт d с приостановленным чтением раздела; false — раздел
// остановлен раньше.
func (p *partition) sleep(d time.Duration) bool {
	p.setBackoff(true)
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-p.stopping:
		return false
	case <-p.ctx.Done():
		return false
	}
}

// backoff — отсрочка перед попыткой attempt+1: MinBackoff·2^(attempt-1),
// не больше MaxBackoff.
func (b *Bus) backoff(attempt int) time.Duration {
	d := b.opts.MinBackoff
	for i := 1; i < attempt && d < b.opts.MaxBackoff; i++ {
		d *= 2
	}
	return min(d, b.opts.MaxBackoff)
}

// delivered — доставка события потребителю уже завершена (обработана или
// записана в очередь неразобранных): повтор публикатора outbox или
// повторное чтение после перебалансировки. Для переигранной записи
// завершённой считается только обработанная доставка: отказ — та самая
// причина, по которой запись вернули (R2.2.4).
func (b *Bus) delivered(ctx context.Context, consumer string, eventID uuid.UUID, replay bool) (bool, error) {
	var found bool
	err := b.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM platform.bus_deliveries
			               WHERE consumer = $1 AND event_id = $2 AND status <> 'PENDING'
			                 AND (NOT $3 OR status = 'PROCESSED'))`,
			consumer, eventID, replay).Scan(&found)
	})
	if err != nil {
		return false, fmt.Errorf("msgbus/kafka: журнал доставок: %w", err)
	}
	return found, nil
}

// finish отмечает завершение доставки. Строка уже есть — доставку
// завершила другая реплика (перебалансировка во время обработки): отметка
// не меняется, кроме перехода FAILED → PROCESSED после переигрывания.
func (b *Bus) finish(ctx context.Context, consumer string, rec *kgo.Record, ev msgbus.Event, status string) error {
	err := b.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO platform.bus_deliveries (consumer, event_id, topic, partition_key, status, finished_at)
			VALUES ($1, $2, $3, $4, $5, now())
			ON CONFLICT (consumer, event_id) DO UPDATE
			SET status = excluded.status, finished_at = excluded.finished_at
			WHERE platform.bus_deliveries.status = 'FAILED' AND excluded.status = 'PROCESSED'`,
			consumer, ev.ID, rec.Topic, string(rec.Key), status)
		return err
	})
	if err != nil {
		return fmt.Errorf("msgbus/kafka: завершение доставки %s/%s: %w", consumer, ev.ID, err)
	}
	return nil
}

// errNoEventID — у записи нет заголовка event_id или он не UUID: конверт
// нарушен (06-data-contracts.md, раздел 3.0), идемпотентность по event_id
// невозможна.
var errNoEventID = errors.New("заголовок event_id отсутствует или не является UUID")

// eventOf — событие шины по записи Kafka. Ошибка — дефект конверта
// SCHEMA_INVALID; событие тогда несёт идентификатор, выведенный из
// координат записи (топик, раздел, смещение), чтобы запись в очереди
// неразобранных и журнале доставок была одна на запись.
func eventOf(rec *kgo.Record) (msgbus.Event, error) {
	ev := msgbus.Event{
		Topic:      rec.Topic,
		Key:        string(rec.Key),
		Payload:    rec.Value,
		OccurredAt: rec.Timestamp,
	}
	var idErr error
	for _, h := range rec.Headers {
		v := string(h.Value)
		switch h.Key {
		case headerEventID:
			ev.ID, idErr = uuid.Parse(v)
		case headerEventType:
			ev.Type = v
		case headerTenantID:
			if id, err := uuid.Parse(v); err == nil {
				ev.TenantID = id
			} else {
				idErr = errors.Join(idErr, fmt.Errorf("заголовок tenant_id не является UUID: %w", err))
			}
		case headerTraceparent:
			ev.Traceparent = v
		}
	}
	if ev.ID == uuid.Nil || idErr != nil {
		ev.ID = uuid.NewSHA1(uuid.NameSpaceURL, fmt.Appendf(nil, "kafka:%s/%d/%d", rec.Topic, rec.Partition, rec.Offset))
		return ev, msgbus.Defect(msgbus.FailureSchemaInvalid, errors.Join(errNoEventID, idErr))
	}
	return ev, nil
}

// deadLetter — неразобранное сообщение по записи Kafka: координаты, ключ,
// тело и все заголовки записи как есть.
func deadLetter(consumer string, rec *kgo.Record, ev msgbus.Event, class msgbus.FailureClass, replayable bool,
	retries int, cause error) msgbus.DeadLetter {
	headers := make(map[string]string, len(rec.Headers))
	for _, h := range rec.Headers {
		headers[h.Key] = string(h.Value)
	}
	return msgbus.DeadLetter{
		ID:                msgbus.DeadLetterID(consumer, ev.ID),
		TenantID:          ev.TenantID,
		OriginalTopic:     rec.Topic,
		OriginalPartition: rec.Partition,
		OriginalOffset:    rec.Offset,
		OriginalKey:       rec.Key,
		OriginalPayload:   rec.Value,
		OriginalHeaders:   headers,
		FailureClass:      class,
		FailureMessage:    cause.Error(),
		Replayable:        replayable,
		ConsumerGroup:     consumer,
		RetryCount:        max(retries, 0),
	}
}
