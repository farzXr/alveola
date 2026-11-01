package kafka

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"

	"alveola/internal/platform/msgbus"
)

// Заголовки переигранной записи (06-data-contracts.md, раздел 3.8).
const (
	// headerReplayConsumer — потребитель, для которого запись переиграна:
	// остальные потребители топика её пропускают. Без него запись дошла
	// бы до всех, и у того, чей журнал доставок уже очищен (7 суток против
	// 14 у очереди), обработалась бы второй раз.
	headerReplayConsumer = "dlq_replay_consumer"
	// headerRetryCount — сколько раз запись уже переигрывалась: продолжение
	// retry_count, если она снова откажет.
	headerRetryCount = "dlq_retry_count"
)

// eventTypeDeadLetter — event_type записи очереди.
const eventTypeDeadLetter = "alveola.dlq.v1.DeadLetterEnvelope"

// envelope — тело записи очереди: JSON полей DeadLetterEnvelope
// (06-data-contracts.md, раздел 3.8). С реестром схем кодируется в Avro тем
// же кодеком, что события; поля bytes в JSON — base64.
type envelope struct {
	OriginalTopic     string            `json:"original_topic"`
	OriginalPartition int32             `json:"original_partition"`
	OriginalOffset    int64             `json:"original_offset"`
	OriginalKey       []byte            `json:"original_key"`
	OriginalPayload   []byte            `json:"original_payload"`
	OriginalHeaders   map[string][]byte `json:"original_headers"`
	FailureClass      string            `json:"failure_class"`
	FailureMessage    string            `json:"failure_message"`
	Replayable        bool              `json:"replayable"`
	ConsumerGroup     string            `json:"consumer_group"`
	FailedAt          int64             `json:"failed_at"`
	RetryCount        int               `json:"retry_count"`
}

func newEnvelope(d msgbus.DeadLetter, failedAt time.Time) envelope {
	headers := make(map[string][]byte, len(d.OriginalHeaders))
	for k, v := range d.OriginalHeaders {
		headers[k] = []byte(v)
	}
	class := d.FailureClass
	if class == "" {
		class = msgbus.FailureUnknown
	}
	payload := d.OriginalPayload
	if payload == nil {
		payload = []byte{}
	}
	return envelope{
		OriginalTopic: d.OriginalTopic, OriginalPartition: d.OriginalPartition, OriginalOffset: d.OriginalOffset,
		OriginalKey: d.OriginalKey, OriginalPayload: payload, OriginalHeaders: headers,
		FailureClass: string(class), FailureMessage: msgbus.TrimFailureMessage(d.FailureMessage), Replayable: d.Replayable,
		ConsumerGroup: d.ConsumerGroup, FailedAt: failedAt.UnixMilli(), RetryCount: d.RetryCount,
	}
}

// DeadLetters — очередь неразобранных шины: Bus реализует
// msgbus.DeadLetterSink.
func (b *Bus) DeadLetters() msgbus.DeadLetterSink { return b }

// Put записывает неразобранное сообщение: строку таблицы и запись топика
// <топик>.dlq.vN (06-data-contracts.md, раздел 3.8). Запись — в топик
// потребителя, который не смог обработать сообщение, принципалом этого
// потребителя.
//
// Решение реализации: таблица остаётся рядом с топиком, потому что консоль
// поддержки ищет отказы по ключу устройства (FR-34a, И-11), а удаление
// организации удаляет её строки (И-13): у топика нет ни поиска по ключу, ни
// удаления отдельной записи. Топик — очередь для разбора и переигрывания,
// таблица — запись об отказе.
//
// Сначала таблица: она идемпотентна по идентификатору отказа, поэтому
// повтор после неудачной записи в топик не создаёт второй строки и не
// удваивает счётчик. Ошибка — сообщение не сохранено: вызывающий не
// считает его обработанным, раздел стоит (10b/11, ErrDLQUnavailable).
func (b *Bus) Put(ctx context.Context, d msgbus.DeadLetter) error {
	if d.ID == uuid.Nil {
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("msgbus/kafka: идентификатор отказа: %w", err)
		}
		d.ID = id
	}
	if d.FailedAt.IsZero() {
		d.FailedAt = b.clock.Now()
	}
	if err := b.opts.DeadLetters.Put(ctx, d); err != nil {
		return err
	}
	if msgbus.NoDLQ(d.OriginalTopic) {
		return nil
	}
	principal, err := b.consumerPrincipal(d.ConsumerGroup)
	if err != nil {
		return err
	}
	cl, err := b.producer(principal)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, b.opts.DeliveryTimeout)
	defer cancel()
	rec, err := b.deadLetterRecord(ctx, d)
	if err != nil {
		return err
	}
	if err := cl.ProduceSync(ctx, rec).FirstErr(); err != nil {
		if authError(err) {
			// Права на очередь — дефект развёртывания: шина не работает
			// вслепую, как и при отказе в правах на топик подписки.
			b.fail(fmt.Errorf("msgbus/kafka: очередь %s (принципал %s): %w", rec.Topic, principal, err))
		}
		return fmt.Errorf("msgbus/kafka: запись в очередь %s: %w", rec.Topic, err)
	}
	return nil
}

// deadLetterRecord — запись очереди: ключ исходной записи (разделы очереди
// сохраняют порядок ключа), конверт раздела 3.0, момент отказа.
func (b *Bus) deadLetterRecord(ctx context.Context, d msgbus.DeadLetter) (*kgo.Record, error) {
	topic := msgbus.DLQTopic(d.OriginalTopic)
	value, err := json.Marshal(newEnvelope(d, d.FailedAt))
	if err != nil {
		return nil, fmt.Errorf("msgbus/kafka: конверт очереди: %w", err)
	}
	h := []kgo.RecordHeader{
		{Key: headerEventID, Value: []byte(d.ID.String())},
		{Key: headerEventType, Value: []byte(eventTypeDeadLetter)},
	}
	if d.TenantID != uuid.Nil {
		h = append(h, kgo.RecordHeader{Key: headerTenantID, Value: []byte(d.TenantID.String())})
	}
	if tp := d.OriginalHeaders[headerTraceparent]; tp != "" {
		h = append(h, kgo.RecordHeader{Key: headerTraceparent, Value: []byte(tp)})
	}
	if b.schemas != nil {
		v, id, err := b.schemas.encode(ctx, topic, value)
		if err != nil {
			return nil, err
		}
		value = v
		h = append(h, kgo.RecordHeader{Key: headerSchemaID, Value: schemaIDHeader(id)})
	}
	h = append(h, kgo.RecordHeader{Key: headerProducer, Value: []byte(b.opts.Producer)})
	return &kgo.Record{Topic: topic, Key: d.OriginalKey, Value: value, Headers: h, Timestamp: d.FailedAt}, nil
}

// header — значение заголовка записи; пусто — заголовка нет.
func header(rec *kgo.Record, key string) string {
	for _, h := range rec.Headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}

// priorRetries — сколько раз запись уже переигрывалась.
func priorRetries(rec *kgo.Record) int {
	n, err := strconv.Atoi(header(rec, headerRetryCount))
	if err != nil || n < 0 {
		return 0
	}
	return n
}
