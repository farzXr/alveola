//go:build integration

package kafka

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/testkit"
)

// queueRecords — записи очереди топика с начала (ровно n, не дольше 60 с).
func queueRecords(t *testing.T, b testkit.KafkaBroker, topic string, n int) []*kgo.Record {
	t.Helper()
	cl := superClient(t, b, kgo.ConsumeTopics(msgbus.DLQTopic(topic)), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	var out []*kgo.Record
	for len(out) < n {
		fs := cl.PollFetches(ctx)
		require.NoError(t, ctx.Err(), "в очереди %d из %d записей", len(out), n)
		out = append(out, fs.Records()...)
	}
	return out
}

func wantN(t *testing.T, ch <-chan int, want int) {
	t.Helper()
	select {
	case n := <-ch:
		require.Equal(t, want, n)
	case <-time.After(60 * time.Second):
		t.Fatalf("событие %d не обработано", want)
	}
}

// Переигрывание (13-runbook.md, раздел 4.10): подсчёт без --apply ничего не
// пишет, окно и потребитель сужают выборку, дефект данных не переигрывается;
// возвращённую запись обрабатывает только отказавший потребитель, и только
// один раз, сколько бы переигрываний ни было; новый отказ продолжает
// retry_count.
func TestReplay_ReturnsRecordToFailedConsumer(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	topic := broker.Topic(t, "telemetry.validated")
	broker.CreateTopics(t, 1, topic, msgbus.DLQTopic(topic))
	d := newDB(t)
	r := d.replica(t, broker, Options{MaxAttempts: 2})
	tenant, device := uuid.New(), uuid.New()

	const (
		temporary = iota // отказывает, пока зависимость не восстановлена
		defect           // дефект данных
		marker           // обрабатывается всегда: граница наблюдения
	)
	var healthy atomic.Bool
	flaky := make(chan int, 16)
	var mu sync.Mutex
	otherCalls := map[int]int{}
	otherDone := make(chan int, 16)
	require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
		Topic: topic, Consumer: "test.flaky",
		Handler: func(_ context.Context, ev msgbus.Event) error {
			p := decode(t, ev)
			switch {
			case p.N == temporary && !healthy.Load():
				return apperr.New(apperr.Unavailable, "зависимость недоступна")
			case p.N == defect:
				return msgbus.Defect(msgbus.FailureSchemaInvalid, assert.AnError)
			}
			flaky <- p.N
			return nil
		},
	}))
	require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
		Topic: topic, Consumer: "test.other",
		Handler: func(_ context.Context, ev msgbus.Event) error {
			p := decode(t, ev)
			mu.Lock()
			otherCalls[p.N]++
			mu.Unlock()
			otherDone <- p.N
			return nil
		},
	}))
	r.start(t)

	from := time.Now().Add(-time.Minute)
	failed := devEvent(topic, tenant, device, temporary)
	failed.ID = uuid.Must(uuid.NewV7())
	d.publish(t, r.pub, tenant, failed)
	d.publish(t, r.pub, tenant, devEvent(topic, tenant, device, defect))
	d.publish(t, r.pub, tenant, devEvent(topic, tenant, device, marker))
	wantN(t, flaky, marker)
	for _, n := range []int{temporary, defect, marker} {
		wantN(t, otherDone, n)
	}
	queueRecords(t, broker, topic, 2)

	to := time.Now().Add(time.Minute)
	opts := func(apply bool) ReplayOptions {
		return ReplayOptions{Connection: Options{Brokers: broker.Brokers}, Topic: topic, From: from, To: to, Rate: 1000, Apply: apply}
	}
	end := func() int64 {
		offs, err := broker.Admin(t).ListEndOffsets(t.Context(), topic)
		require.NoError(t, err)
		o, ok := offs.Lookup(topic, 0)
		require.True(t, ok)
		return o.Offset
	}
	before := end()

	res, err := Replay(t.Context(), opts(false))
	require.NoError(t, err)
	assert.Equal(t, ReplayResult{Topic: msgbus.DLQTopic(topic), Seen: 2, Eligible: 1, NotReplayable: 1}, res)
	assert.Equal(t, before, end(), "подсчёт ничего не пишет")

	early := opts(false)
	early.From, early.To = from.Add(-time.Hour), from
	res, err = Replay(t.Context(), early)
	require.NoError(t, err)
	assert.Zero(t, res.Seen, "запись вне окна")

	stranger := opts(false)
	stranger.Consumer = "test.stranger"
	res, err = Replay(t.Context(), stranger)
	require.NoError(t, err)
	assert.Equal(t, 1, res.OtherConsumer)
	assert.Zero(t, res.Eligible)

	// Журнал доставок другого потребителя уже очищен (7 суток против 14 у
	// очереди): его защищает только заголовок dlq_replay_consumer.
	_, err = d.admin.Exec(t.Context(), `DELETE FROM platform.bus_deliveries WHERE consumer = 'test.other'`)
	require.NoError(t, err)

	// Причина не устранена: запись отказывает снова и возвращается в очередь
	// с продолжением счётчика; строка таблицы одна.
	res, err = Replay(t.Context(), opts(true))
	require.NoError(t, err)
	assert.Equal(t, 1, res.Replayed)
	recs := queueRecords(t, broker, topic, 3)
	var last envelope
	require.NoError(t, json.Unmarshal(recs[2].Value, &last))
	assert.True(t, last.Replayable)
	assert.Equal(t, 1+1+1, last.RetryCount, "повтор первой обработки, переигрывание, повтор после него")
	var n int
	require.NoError(t, d.admin.QueryRow(t.Context(), `
		SELECT count(*) FROM platform.failed_messages WHERE consumer_group = 'test.flaky' AND replayable`).Scan(&n))
	assert.Equal(t, 1, n)

	// Причина устранена: две записи очереди об одном событии — обработка одна.
	healthy.Store(true)
	res, err = Replay(t.Context(), opts(true))
	require.NoError(t, err)
	assert.Equal(t, 2, res.Replayed)
	wantN(t, flaky, temporary)
	d.publish(t, r.pub, tenant, devEvent(topic, tenant, device, marker))
	wantN(t, flaky, marker)
	wantN(t, otherDone, marker)

	mu.Lock()
	assert.Equal(t, 1, otherCalls[temporary], "другой потребитель переигранную запись пропускает")
	mu.Unlock()
	assert.Empty(t, flaky, "повторной обработки нет")
	var status string
	require.NoError(t, d.admin.QueryRow(t.Context(), `
		SELECT status FROM platform.bus_deliveries WHERE consumer = 'test.flaky' AND event_id = $1`, failed.ID).Scan(&status))
	assert.Equal(t, statusProcessed, status, "отказ сменился обработкой")
}

// Очередь недоступна — сообщение не сохранено: раздел стоит (10b/11,
// ErrDLQUnavailable), следующее событие ключа не обгоняет отказавшее, строка
// таблицы и счётчик не удваиваются.
func TestBus_QueueUnavailableHoldsPartition(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	topic := broker.Topic(t, "telemetry.validated")
	broker.CreateTopics(t, 1, topic)
	d := newDB(t)
	r := d.replica(t, broker, Options{DeliveryTimeout: 2 * time.Second})
	tenant, device := uuid.New(), uuid.New()
	processed := make(chan int, 4)
	require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
		Topic: topic, Consumer: "test.held",
		Handler: func(_ context.Context, ev msgbus.Event) error {
			p := decode(t, ev)
			if p.N == 0 {
				return msgbus.Defect(msgbus.FailureSchemaInvalid, assert.AnError)
			}
			processed <- p.N
			return nil
		},
	}))
	r.start(t)
	d.publish(t, r.pub, tenant, devEvent(topic, tenant, device, 0))
	d.publish(t, r.pub, tenant, devEvent(topic, tenant, device, 1))

	select {
	case n := <-processed:
		t.Fatalf("событие %d обогнало сообщение, не сохранённое в очереди", n)
	case <-time.After(8 * time.Second):
	}
	broker.CreateTopics(t, 1, msgbus.DLQTopic(topic))
	wantN(t, processed, 1)
	assert.Len(t, queueRecords(t, broker, topic, 1), 1)
	var n int
	require.NoError(t, d.admin.QueryRow(t.Context(), `
		SELECT count(*) FROM platform.failed_messages WHERE consumer_group = 'test.held'`).Scan(&n))
	assert.Equal(t, 1, n)
}

// Конвейер приёма читает не из шины и сдаёт отказ через bus.DeadLetters()
// (cmd/alveola, newIngestion): запись telemetry.raw.dlq.v1 — как у
// подписчика. device.heartbeat.v1 очереди не имеет (06, раздел 3.8):
// отказ — только строка таблицы.
func TestBus_DeadLettersPortForIngestion(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	topic := broker.Topic(t, "telemetry.raw")
	broker.CreateTopics(t, 1, topic, msgbus.DLQTopic(topic))
	d := newDB(t)
	r := d.replica(t, broker, Options{})
	sink := r.bus.DeadLetters()
	require.NoError(t, sink.Put(t.Context(), msgbus.DeadLetter{
		ID:            msgbus.DeadLetterID("telemetry.ingestion", uuid.New()),
		OriginalTopic: topic, OriginalPartition: 3, OriginalOffset: 7,
		OriginalKey: []byte("device"), OriginalPayload: []byte{0xff, 0x00},
		FailureClass: msgbus.FailureSchemaInvalid, FailureMessage: "повреждённое тело",
		ConsumerGroup: "telemetry.ingestion", OriginalHeaders: map[string]string{"mqtt_topic": "devices/x/telemetry"},
	}))
	recs := queueRecords(t, broker, topic, 1)
	var env envelope
	require.NoError(t, json.Unmarshal(recs[0].Value, &env))
	assert.Equal(t, []byte{0xff, 0x00}, env.OriginalPayload, "тело не теряется, даже нечитаемое")
	assert.Equal(t, int32(3), env.OriginalPartition)
	assert.Equal(t, "devices/x/telemetry", string(env.OriginalHeaders["mqtt_topic"]))

	require.NoError(t, sink.Put(t.Context(), msgbus.DeadLetter{
		ID:            msgbus.DeadLetterID("runtime.heartbeat", uuid.New()),
		OriginalTopic: "device.heartbeat.v1", OriginalPayload: []byte(`{}`),
		FailureClass: msgbus.FailureSchemaInvalid, ConsumerGroup: "runtime.heartbeat",
	}))
	var n int
	require.NoError(t, d.admin.QueryRow(t.Context(), `
		SELECT count(*) FROM platform.failed_messages WHERE original_topic = 'device.heartbeat.v1'`).Scan(&n))
	assert.Equal(t, 1, n)
}

// С реестром схем запись очереди — Avro того же кодека, что события:
// произвольные байты тела и ключа переживают кодирование, а Replay читает
// такую очередь.
func TestBus_QueueAvroWithRegistry(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	topic := broker.Topic(t, "telemetry.validated")
	queue := msgbus.DLQTopic(topic)
	broker.CreateTopics(t, 1, topic, queue)
	opts, _ := withRegistry(t, Options{}, map[string]string{
		topic: "telemetry.validated.v1", queue: "telemetry.validated.dlq.v1",
	})
	d := newDB(t)
	r := d.replica(t, broker, opts)
	require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
		Topic: topic, Consumer: "test.queue.avro",
		Handler: func(context.Context, msgbus.Event) error { return nil },
	}))
	r.start(t)
	waitAssigned(t, broker, topic, "test.queue.avro", 1)
	body := []byte{0xff, 0xfe, 0x00, 0x7b}
	from := time.Now().Add(-time.Minute)
	require.NoError(t, superClient(t, broker).ProduceSync(t.Context(),
		&kgo.Record{Topic: topic, Key: []byte{0xfa, 0x01}, Value: body}).FirstErr())

	recs := queueRecords(t, broker, topic, 1)
	assert.NotEmpty(t, header(recs[0], headerSchemaID), "запись очереди с идентификатором схемы")
	env, err := decodeEnvelope(t.Context(), newSchemas(opts.Catalog, opts.Registry), recs[0])
	require.NoError(t, err)
	assert.Equal(t, body, env.OriginalPayload)
	assert.Equal(t, []byte{0xfa, 0x01}, env.OriginalKey)
	assert.Equal(t, topic, env.OriginalTopic)

	res, err := Replay(t.Context(), ReplayOptions{
		Connection: Options{Brokers: broker.Brokers, Registry: opts.Registry, Catalog: opts.Catalog},
		Topic:      topic, From: from, To: time.Now().Add(time.Minute),
	})
	require.NoError(t, err)
	assert.Equal(t, 1, res.Seen)
}
