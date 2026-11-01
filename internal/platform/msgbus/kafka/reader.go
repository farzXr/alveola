package kafka

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

// readerPollRecords — записей за одну выборку Reader.
const readerPollRecords = 500

// Record — запись топика, прочитанная Reader, без конверта события.
type Record struct {
	Key   []byte
	Value []byte
	// Headers — заголовки записи; повторяющийся заголовок — последнее значение.
	Headers map[string]string
	// Time — метка записи: момент, когда мост принял сообщение от брокера
	// MQTT. Опорное время показания, а не момент чтения: при отставании
	// потребителя они расходятся на всё отставание.
	Time time.Time

	rec *kgo.Record
}

// Reader читает топик группой потребителей мимо шины: для топиков, которые
// пишет мост MQTT → Kafka (R2.2.5). В них нет конверта события, заголовков
// event_id и схемы Avro, поэтому подписка шины (msgbus.Subscription) с ними не
// работает, а журнал доставок им не нужен.
//
// Смещение группы двигает только Ack: запись, не подтверждённая до остановки,
// будет прочитана снова (доставка «не менее одного раза»). Записи раздела идут
// по порядку, порядок показаний устройства сохраняется.
type Reader struct {
	cl *kgo.Client
}

// NewReader подключает принципала principal к топику в группе group. Новая
// группа начинает с начала топика: показания, принятые до первого запуска
// приложения, не теряются; startAtEnd — с конца, для потока, старые записи
// которого ничего не значат (признаки живости).
func NewReader(o Options, principal, topic, group string, startAtEnd bool) (*Reader, error) {
	start := kgo.NewOffset().AtStart()
	if startAtEnd {
		start = kgo.NewOffset().AtEnd()
	}
	cl, err := newClient(o, principal,
		kgo.ConsumeTopics(topic),
		kgo.ConsumerGroup(group),
		kgo.ConsumeResetOffset(start),
		// Смещение уходит брокеру только за подтверждёнными записями.
		kgo.AutoCommitMarks(),
	)
	if err != nil {
		return nil, err
	}
	return &Reader{cl: cl}, nil
}

// Poll ждёт очередную выборку или отмены ctx. Отказ брокера в правах —
// ошибка вызова: это дефект развёртывания, ждать нечего; остальные ошибки
// чтения клиент переживает сам.
func (r *Reader) Poll(ctx context.Context) ([]Record, error) {
	for {
		fetches := r.cl.PollRecords(ctx, readerPollRecords)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if fetches.IsClientClosed() {
			return nil, errors.New("msgbus/kafka: клиент закрыт")
		}
		var denied error
		fetches.EachError(func(topic string, _ int32, err error) {
			if authError(err) {
				denied = fmt.Errorf("msgbus/kafka: чтение %s: %w", topic, err)
			}
		})
		if denied != nil {
			return nil, denied
		}
		out := make([]Record, 0, fetches.NumRecords())
		fetches.EachRecord(func(rec *kgo.Record) {
			h := make(map[string]string, len(rec.Headers))
			for _, kv := range rec.Headers {
				h[kv.Key] = string(kv.Value)
			}
			out = append(out, Record{Key: rec.Key, Value: rec.Value, Headers: h, Time: rec.Timestamp, rec: rec})
		})
		if len(out) > 0 {
			return out, nil
		}
	}
}

// Ack отмечает запись обработанной; смещение уходит брокеру по таймеру клиента
// и при Close.
func (r *Reader) Ack(rec Record) error {
	if rec.rec == nil {
		return errors.New("msgbus/kafka: запись получена не из Reader")
	}
	r.cl.MarkCommitRecords(rec.rec)
	return nil
}

// Close фиксирует подтверждённые смещения и выходит из группы.
func (r *Reader) Close(ctx context.Context) error {
	defer r.cl.Close()
	if err := r.cl.CommitMarkedOffsets(ctx); err != nil {
		return fmt.Errorf("msgbus/kafka: фиксация смещений: %w", err)
	}
	return nil
}
