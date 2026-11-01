package kafka

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/avro"
)

// ReplayPrincipal — принципал переигрывания (deploy/staging/kafka-users.yaml):
// читает очереди неразобранных и пишет в исходные топики.
const ReplayPrincipal = "dlq-replay"

// DefaultReplayRate — записей в секунду по умолчанию: переигрывание не
// должно быть потоком, который вновь положит восстановленную зависимость
// (13-runbook.md, раздел 4.10).
const DefaultReplayRate = 50

// ReplayOptions — что переигрывать. Connection — брокеры, TLS, пароли и
// реестр схем (те же параметры, что у шины).
type ReplayOptions struct {
	Connection Options
	// Topic — исходный топик: telemetry.raw.v1, а не очередь.
	Topic string
	// From, To — окно по моменту отказа, обязательное (13-runbook.md, раздел
	// 4.10): To не включается.
	From, To time.Time
	// Consumer — только отказы этого потребителя; пусто — всех.
	Consumer string
	// Rate — записей в секунду; 0 — DefaultReplayRate.
	Rate int
	// Apply — выполнять; иначе только подсчёт.
	Apply bool
}

// ReplayResult — итог переигрывания.
type ReplayResult struct {
	// Topic — очередь.
	Topic string
	// Seen — записей очереди прочитано в окне.
	Seen int
	// Eligible — подлежат переигрыванию.
	Eligible int
	// Replayed — возвращено в исходный топик (при Apply).
	Replayed int
	// NotReplayable — replayable = false: дефект данных, переигрывать
	// бессмысленно (06-data-contracts.md, раздел 3.8).
	NotReplayable int
	// OtherConsumer — отказы других потребителей (ReplayOptions.Consumer).
	OtherConsumer int
}

// Replay возвращает записи очереди неразобранных в исходный топик
// (13-runbook.md, раздел 4.10). Читает очередь по смещениям без группы:
// повторный запуск по тому же окну переиграет те же записи, а обработанные
// отсечёт журнал доставок потребителя по event_id. Читает только то, что
// было в очереди на момент запуска: запись, снова отказавшая при этом
// переигрывании, в него не попадает и бесконечного цикла не образует.
func Replay(ctx context.Context, o ReplayOptions) (ReplayResult, error) {
	res := ReplayResult{Topic: msgbus.DLQTopic(o.Topic)}
	switch {
	case o.Topic == "" || msgbus.NoDLQ(o.Topic):
		return res, fmt.Errorf("msgbus/kafka: у топика %q нет очереди неразобранных", o.Topic)
	case o.From.IsZero() || o.To.IsZero() || !o.From.Before(o.To):
		return res, errors.New("msgbus/kafka: переигрывание требует окна времени: from раньше to")
	}
	if o.Rate <= 0 {
		o.Rate = DefaultReplayRate
	}
	conn := o.Connection.withDefaults()
	var sc *schemas
	if conn.Registry != nil {
		catalog := conn.Catalog
		if catalog == nil {
			var err error
			if catalog, err = avro.Embedded(); err != nil {
				return res, err
			}
		}
		sc = newSchemas(catalog, conn.Registry)
	}
	starts, ends, err := replayRange(ctx, conn, res.Topic, o.From)
	if err != nil {
		return res, err
	}
	if len(starts) == 0 {
		return res, nil
	}
	cl, err := newClient(conn, ReplayPrincipal, append(producerOpts(),
		kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{res.Topic: starts}))...)
	if err != nil {
		return res, err
	}
	defer cl.Close()

	pace := time.NewTicker(time.Second / time.Duration(o.Rate))
	defer pace.Stop()
	left := len(starts)
	for left > 0 {
		fetches := cl.PollFetches(ctx)
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if err := fetches.Err0(); err != nil {
			return res, fmt.Errorf("msgbus/kafka: чтение очереди %s: %w", res.Topic, err)
		}
		var firstErr error
		fetches.EachError(func(_ string, _ int32, err error) {
			if firstErr == nil {
				firstErr = err
			}
		})
		if firstErr != nil {
			return res, fmt.Errorf("msgbus/kafka: чтение очереди %s: %w", res.Topic, firstErr)
		}
		for _, rec := range fetches.Records() {
			end, ok := ends[rec.Partition]
			if !ok || rec.Offset >= end {
				continue
			}
			if err := replayRecord(ctx, cl, sc, rec, o, pace, &res); err != nil {
				return res, err
			}
			if rec.Offset+1 >= end {
				delete(ends, rec.Partition)
				left--
			}
		}
	}
	return res, nil
}

// replayRange — разделы очереди с записями не раньше from: начальное и
// конечное (на момент запуска) смещения. Топика нет — ошибка: очередь
// создаётся манифестом, и её отсутствие — дефект развёртывания, а не «нечего
// переигрывать».
func replayRange(ctx context.Context, conn Options, topic string, from time.Time) (map[int32]kgo.Offset, map[int32]int64, error) {
	cl, err := newClient(conn, ReplayPrincipal)
	if err != nil {
		return nil, nil, err
	}
	defer cl.Close()
	adm := kadm.NewClient(cl)
	endOffsets, err := adm.ListEndOffsets(ctx, topic)
	if err == nil {
		err = endOffsets.Error()
	}
	if err != nil {
		return nil, nil, fmt.Errorf("msgbus/kafka: концы очереди %s: %w", topic, err)
	}
	startOffsets, err := adm.ListOffsetsAfterMilli(ctx, from.UnixMilli(), topic)
	if err == nil {
		err = startOffsets.Error()
	}
	if err != nil {
		return nil, nil, fmt.Errorf("msgbus/kafka: начало окна очереди %s: %w", topic, err)
	}
	starts, ends := map[int32]kgo.Offset{}, map[int32]int64{}
	endOffsets.Each(func(e kadm.ListedOffset) {
		s, ok := startOffsets.Lookup(topic, e.Partition)
		if !ok || s.Offset < 0 || s.Offset >= e.Offset {
			return
		}
		starts[e.Partition] = kgo.NewOffset().At(s.Offset)
		ends[e.Partition] = e.Offset
	})
	return starts, ends, nil
}

func replayRecord(ctx context.Context, cl *kgo.Client, sc *schemas, rec *kgo.Record, o ReplayOptions,
	pace *time.Ticker, res *ReplayResult) error {
	if !rec.Timestamp.Before(o.To) {
		return nil
	}
	res.Seen++
	env, err := decodeEnvelope(ctx, sc, rec)
	if err != nil {
		return err
	}
	switch {
	case !env.Replayable:
		res.NotReplayable++
		return nil
	case o.Consumer != "" && env.ConsumerGroup != o.Consumer:
		res.OtherConsumer++
		return nil
	}
	res.Eligible++
	if !o.Apply {
		return nil
	}
	select {
	case <-pace.C:
	case <-ctx.Done():
		return ctx.Err()
	}
	out := replayedRecord(env)
	if err := cl.ProduceSync(ctx, out).FirstErr(); err != nil {
		return fmt.Errorf("msgbus/kafka: запись в %s: %w", out.Topic, err)
	}
	res.Replayed++
	return nil
}

// decodeEnvelope — конверт записи очереди. Запись, которую не разобрать, —
// отказ всего переигрывания: пропустить её молча значило бы потерять
// сообщение из очереди, разбор которой и есть гарантия NFR-REL-2.
func decodeEnvelope(ctx context.Context, sc *schemas, rec *kgo.Record) (envelope, error) {
	var env envelope
	body, _, err := sc.decode(ctx, rec.Topic, rec.Value)
	if err == nil {
		err = json.Unmarshal(body, &env)
	}
	if err != nil {
		return env, fmt.Errorf("msgbus/kafka: запись %s/%d/%d: %w", rec.Topic, rec.Partition, rec.Offset, err)
	}
	return env, nil
}

// replayedRecord — исходная запись: те же ключ, тело и заголовки плюс
// потребитель и счётчик. Отметка времени — исходная запись её не хранит
// отдельно: момент переигрывания.
func replayedRecord(env envelope) *kgo.Record {
	h := make([]kgo.RecordHeader, 0, len(env.OriginalHeaders)+2)
	for k, v := range env.OriginalHeaders {
		if k != headerReplayConsumer && k != headerRetryCount {
			h = append(h, kgo.RecordHeader{Key: k, Value: v})
		}
	}
	h = append(h,
		kgo.RecordHeader{Key: headerReplayConsumer, Value: []byte(env.ConsumerGroup)},
		kgo.RecordHeader{Key: headerRetryCount, Value: strconv.AppendInt(nil, int64(env.RetryCount)+1, 10)})
	return &kgo.Record{Topic: env.OriginalTopic, Key: env.OriginalKey, Value: env.OriginalPayload, Headers: h}
}
