//go:build integration

package kafka

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/avro"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

// Шина проверяется на исходящей таблице-образце testkit.outbox (R0.2.8),
// как внутрипроцессная: сценарии и проверки тестов inproc повторены здесь
// на Kafka.
const table = outbox.Table("testkit")

// db — база и пул, общие для реплик одной шины в тесте.
type db struct {
	pool   *pg.Pool
	admin  *pgx.Conn
	cipher *crypto.Cipher
	dlq    *msgbus.FailedMessages
}

func newDB(t *testing.T) *db {
	t.Helper()
	d := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(d.AppDSN), MaxConns: 20})
	require.NoError(t, err)
	t.Cleanup(closePool)
	cipher, err := crypto.New(bytes.Repeat([]byte{5}, crypto.KeySize))
	require.NoError(t, err)
	dlq, err := msgbus.NewFailedMessages(pool, cipher, clock.System{}, sdkmetric.NewMeterProvider())
	require.NoError(t, err)
	admin, err := pgx.Connect(t.Context(), d.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	return &db{pool: pool, admin: admin, cipher: cipher, dlq: dlq}
}

// replica — экземпляр шины (реплика процесса).
type replica struct {
	bus    *Bus
	pub    msgbus.Publisher
	cancel context.CancelFunc
	done   chan error
}

func (d *db) replica(t *testing.T, broker testkit.KafkaBroker, opts Options) *replica {
	t.Helper()
	if opts.Brokers == nil {
		opts.Brokers = broker.Brokers
	}
	if opts.Outbox.Interval == 0 {
		opts.Outbox.Interval = 50 * time.Millisecond
	}
	if opts.MinBackoff == 0 {
		opts.MinBackoff = 10 * time.Millisecond
		opts.MaxBackoff = 100 * time.Millisecond
	}
	if opts.MeterProvider == nil {
		opts.MeterProvider = sdkmetric.NewMeterProvider()
	}
	opts.DeadLetters = d.dlq
	b, err := New(d.pool, clock.System{}, opts)
	require.NoError(t, err)
	pub, err := b.Publisher(table)
	require.NoError(t, err)
	return &replica{bus: b, pub: pub}
}

// start запускает реплику до конца теста (или до stop).
func (r *replica) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel, r.done = cancel, make(chan error, 1)
	go func() { r.done <- r.bus.Run(ctx) }()
	t.Cleanup(func() { r.stop(t) })
}

func (r *replica) stop(t *testing.T) {
	t.Helper()
	if r.cancel == nil {
		return
	}
	r.cancel()
	r.cancel = nil
	assert.NoError(t, <-r.done)
}

func (d *db) publish(t *testing.T, pub msgbus.Publisher, tenant uuid.UUID, ev msgbus.Event) {
	t.Helper()
	require.NoError(t, d.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		return pub.Publish(t.Context(), tx, ev)
	}))
}

func devEvent(topic string, tenant, device uuid.UUID, n int) msgbus.Event {
	return msgbus.Event{
		Topic:    topic,
		Type:     "alveola.telemetry.v1.TelemetryValidated",
		TenantID: tenant,
		Key:      msgbus.PartitionKey(tenant, device),
		Payload:  json.RawMessage(fmt.Sprintf(`{"device_id":%q,"n":%d}`, device, n)),
	}
}

type payload struct {
	DeviceID uuid.UUID `json:"device_id"`
	N        int       `json:"n"`
}

func decode(t *testing.T, e msgbus.Event) payload {
	t.Helper()
	var p payload
	require.NoError(t, json.Unmarshal(e.Payload, &p))
	return p
}

type call struct {
	consumer string
	event    msgbus.Event
	ok       bool
}

type journal struct {
	mu    sync.Mutex
	calls []call
}

func (j *journal) add(c call) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.calls = append(j.calls, c)
}

func (j *journal) succeeded(consumer string) []msgbus.Event {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []msgbus.Event
	for _, c := range j.calls {
		if c.consumer == consumer && c.ok {
			out = append(out, c.event)
		}
	}
	return out
}

func (j *journal) snapshot() []call {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]call(nil), j.calls...)
}

// Порядок в пределах устройства (ключа) сохраняется: четыре раздела, два
// устройства, два подписчика, ошибка обработчика в середине потока одного
// устройства — у каждого подписчика события каждого устройства
// обработаны строго в порядке публикации, каждое — один раз.
func TestBus_PreservesOrderWithinDevice(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	topic := broker.Topic(t, "telemetry.validated")
	broker.CreateTopics(t, 4, topic)
	d := newDB(t)
	r := d.replica(t, broker, Options{})
	tenant := uuid.New()
	devices := []uuid.UUID{uuid.New(), uuid.New()}
	const perDevice = 25

	j := &journal{}
	var failedOnce sync.Once
	for _, consumer := range []string{"test.first", "test.second"} {
		require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
			Topic: topic, Consumer: consumer,
			Handler: func(_ context.Context, ev msgbus.Event) error {
				time.Sleep(time.Duration(ev.ID[15]%4) * time.Millisecond)
				p := decode(t, ev)
				fail := false
				if consumer == "test.first" && p.DeviceID == devices[0] && p.N == 10 {
					failedOnce.Do(func() { fail = true })
				}
				j.add(call{consumer: consumer, event: ev, ok: !fail})
				if fail {
					return errors.New("временный отказ")
				}
				return nil
			},
		}))
	}
	r.start(t)

	for n := range perDevice {
		for _, dev := range devices {
			d.publish(t, r.pub, tenant, devEvent(topic, tenant, dev, n))
		}
	}
	require.Eventually(t, func() bool {
		return len(j.succeeded("test.first")) == 2*perDevice && len(j.succeeded("test.second")) == 2*perDevice
	}, 90*time.Second, 50*time.Millisecond, "все события обработаны обоими подписчиками")

	last := map[string]int{}
	for _, c := range j.snapshot() {
		p := decode(t, c.event)
		k := c.consumer + "/" + p.DeviceID.String()
		if prev, seen := last[k]; seen {
			assert.GreaterOrEqual(t, p.N, prev, "%s: событие %d после %d", k, p.N, prev)
		}
		last[k] = p.N
	}
	for _, consumer := range []string{"test.first", "test.second"} {
		got := map[uuid.UUID][]int{}
		for _, ev := range j.succeeded(consumer) {
			p := decode(t, ev)
			got[p.DeviceID] = append(got[p.DeviceID], p.N)
		}
		for _, dev := range devices {
			want := make([]int, perDevice)
			for i := range want {
				want[i] = i
			}
			assert.Equal(t, want, got[dev], "%s, устройство %s", consumer, dev)
		}
	}
}

// Идемпотентность по event_id: событие, записанное в топик дважды
// (повтор публикатора outbox после падения до отметки), обработчик
// получает один раз; доставка отмечена в журнале.
func TestBus_IdempotentByEventID(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	topic := broker.Topic(t, "alerts.events")
	broker.CreateTopics(t, 1, topic)
	d := newDB(t)
	r := d.replica(t, broker, Options{})
	var mu sync.Mutex
	calls := map[uuid.UUID]int{}
	require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
		Topic: topic, Consumer: "test.alerts",
		Handler: func(_ context.Context, ev msgbus.Event) error {
			mu.Lock()
			defer mu.Unlock()
			calls[ev.ID]++
			return nil
		},
	}))
	count := func(id uuid.UUID) int {
		mu.Lock()
		defer mu.Unlock()
		return calls[id]
	}
	r.start(t)

	first, second := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	s := &sink{bus: r.bus}
	msg := func(id uuid.UUID) *kgo.Record {
		return mustRecord(t, s, outbox.Message{
			ID: id, TenantID: uuid.New(), Key: "alert-1", Kind: outbox.KindDomainEvent,
			Topic: topic, EventType: "alveola.alert.v1.AlertTriggered",
			Payload: json.RawMessage(`{}`), CreatedAt: time.Now().UTC(),
		})
	}
	cl := superClient(t, broker)
	require.NoError(t, cl.ProduceSync(t.Context(), msg(first), msg(first), msg(second)).FirstErr())

	require.Eventually(t, func() bool { return count(second) == 1 }, 60*time.Second, 50*time.Millisecond)
	assert.Equal(t, 1, count(first), "повтор события обработчик не получил")
	var status string
	require.NoError(t, d.admin.QueryRow(t.Context(), `
		SELECT status FROM platform.bus_deliveries WHERE consumer = 'test.alerts' AND event_id = $1`, first).Scan(&status))
	assert.Equal(t, statusProcessed, status)
}

// TC-NFR-REL2-03: каждая запись адаптера несёт обязательные заголовки
// конверта (06-data-contracts.md, раздел 3.0) — event_id, event_type,
// traceparent, tenant_id, producer; ключ записи — ключ партиционирования,
// отметка времени — момент события. Заголовок schema_id — R2.2.3.
// alertTriggered — тело AlertEvent (вариант AlertTriggered) по схеме
// alerts.events.v1 (06-data-contracts.md, раздел 3.5).
func alertTriggered(tenant, device uuid.UUID) string {
	return fmt.Sprintf(`{"alert_id":"%s","tenant_id":"%s","seq":1,"occurred_at":1759492800000,`+
		`"payload":{"device_id":"%s","site_id":null,"rule_id":null,"kind":"THRESHOLD_BREACH","severity":"WARNING",`+
		`"metric":"CO2_PPM","value":1450.5,"threshold":1000,"dedup_key":"k","repeat_index":0,"offline_reason":null}}`,
		uuid.New(), tenant, device)
}

// withRegistry — шина с реестром схем (R2.2.3): каталог сопоставляет
// топикам теста (уникальным именам) схемы каталога gen/avro, и каждая
// регистрируется в реестре пакета под темой топика теста.
func withRegistry(t *testing.T, opts Options, topics map[string]string) (Options, testkit.SchemaRegistry) {
	t.Helper()
	reg := testkit.Apicurio(t)
	embedded, err := avro.Embedded()
	require.NoError(t, err)
	files := fstest.MapFS{}
	cl := reg.Client(t)
	for testTopic, topic := range topics {
		s, ok := embedded.Schema(topic)
		require.True(t, ok, topic)
		files[testTopic+".avsc"] = &fstest.MapFile{Data: []byte(s.Text())}
		_, err := cl.Register(t.Context(), avro.Subject(testTopic), s.Text())
		require.NoError(t, err)
	}
	catalog, err := avro.Load(files)
	require.NoError(t, err)
	opts.Registry, opts.Catalog = cl, catalog
	return opts, reg
}

// TC-NFR-REL2-03: запись адаптера несёт все заголовки конверта (06,
// раздел 3.0), включая schema_id (идентификатор схемы в реестре, R2.2.3);
// тело — Avro в формате Confluent с тем же идентификатором, ключ —
// ключ партиционирования, отметка времени — момент события.
func TestBus_TC_NFR_REL2_03_EnvelopeHeaders(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	topic := broker.Topic(t, "alerts.events")
	broker.CreateTopics(t, 1, topic)
	d := newDB(t)
	opts, reg := withRegistry(t, Options{Producer: "alveola/test"}, map[string]string{topic: "alerts.events.v1"})
	r := d.replica(t, broker, opts)
	r.start(t)

	tenant, device := uuid.New(), uuid.New()
	id := uuid.Must(uuid.NewV7())
	occurred := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	const traceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	body := alertTriggered(tenant, device)
	d.publish(t, r.pub, tenant, msgbus.Event{
		ID: id, Topic: topic, Type: "alveola.alert.v1.AlertTriggered", TenantID: tenant,
		Key: msgbus.PartitionKey(tenant, device), Payload: json.RawMessage(body),
		OccurredAt: occurred, Traceparent: traceparent,
	})

	cl := superClient(t, broker, kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{
		topic: {0: kgo.NewOffset().AtStart()},
	}))
	rec := pollOne(t, cl)
	headers := map[string]string{}
	for _, h := range rec.Headers {
		_, dup := headers[h.Key]
		assert.False(t, dup, "заголовок %s повторён", h.Key)
		headers[h.Key] = string(h.Value)
	}
	schemaText, _ := opts.Catalog.Schema(topic)
	schemaID, err := reg.Client(t).Lookup(t.Context(), avro.Subject(topic), schemaText.Text())
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"event_id":    id.String(),
		"event_type":  "alveola.alert.v1.AlertTriggered",
		"tenant_id":   tenant.String(),
		"traceparent": traceparent,
		"schema_id":   strconv.Itoa(int(schemaID)),
		"producer":    "alveola/test",
	}, headers)
	assert.Equal(t, msgbus.PartitionKey(tenant, device), string(rec.Key))
	assert.True(t, rec.Timestamp.Equal(occurred), "отметка времени — момент события: %s", rec.Timestamp)

	framedID, avroBody, framed := avro.Unframe(rec.Value)
	require.True(t, framed, "тело — формат Confluent")
	assert.Equal(t, schemaID, framedID, "префикс тела и schema_id совпадают")
	decoded, err := avro.Decode(schemaText, schemaText, avroBody)
	require.NoError(t, err)
	assert.JSONEq(t, body, string(decoded))
}

// Тело Avro доходит до обработчика тем же JSON, что опубликован; запись
// JSON (R2.2.2, dev) читается и с реестром; запись с идентификатором
// схемы, которого нет в реестре, — в очередь неразобранных как
// SCHEMA_INVALID, и раздел идёт дальше.
func TestBus_AvroBodiesWithRegistry(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	topic := broker.Topic(t, "alerts.events")
	broker.CreateTopics(t, 1, topic, msgbus.DLQTopic(topic))
	d := newDB(t)
	metrics := sdkmetric.NewManualReader()
	opts, reg := withRegistry(t, Options{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(metrics))},
		map[string]string{topic: "alerts.events.v1", msgbus.DLQTopic(topic): "alerts.events.dlq.v1"})
	r := d.replica(t, broker, opts)
	got := make(chan msgbus.Event, 10)
	require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
		Topic: topic, Consumer: "test.avro",
		Handler: func(_ context.Context, ev msgbus.Event) error {
			got <- ev
			return nil
		},
	}))
	r.start(t)

	tenant, device := uuid.New(), uuid.New()
	viaOutbox := alertTriggered(tenant, device)
	d.publish(t, r.pub, tenant, msgbus.Event{
		Topic: topic, Type: "alveola.alert.v1.AlertTriggered", TenantID: tenant,
		Key: msgbus.PartitionKey(tenant, device), Payload: json.RawMessage(viaOutbox),
	})
	select {
	case ev := <-got:
		assert.JSONEq(t, viaOutbox, string(ev.Payload))
	case <-time.After(60 * time.Second):
		t.Fatal("событие через outbox не обработано")
	}

	legacy := uuid.Must(uuid.NewV7())
	unknown := uuid.Must(uuid.NewV7())
	envelope := func(id uuid.UUID) []kgo.RecordHeader {
		return []kgo.RecordHeader{{Key: "event_id", Value: []byte(id.String())}, {Key: "event_type", Value: []byte("t")}}
	}
	cl := superClient(t, broker)
	require.NoError(t, cl.ProduceSync(t.Context(),
		&kgo.Record{Topic: topic, Key: []byte("k"), Value: avro.Frame(1<<30, []byte{2, 'a'}), Headers: envelope(unknown)},
		&kgo.Record{Topic: topic, Key: []byte("k"), Value: []byte(`{"legacy":true}`), Headers: envelope(legacy)},
	).FirstErr())
	select {
	case ev := <-got:
		assert.Equal(t, legacy, ev.ID, "запись с неизвестной схемой обработчику не передана")
		assert.JSONEq(t, `{"legacy":true}`, string(ev.Payload))
	case <-time.After(60 * time.Second):
		t.Fatal("запись JSON не обработана")
	}
	var class string
	var replayable bool
	require.NoError(t, d.admin.QueryRow(t.Context(), `
		SELECT failure_class, replayable FROM platform.failed_messages WHERE consumer_group = 'test.avro'`).
		Scan(&class, &replayable))
	assert.Equal(t, "SCHEMA_INVALID", class)
	assert.False(t, replayable)

	// Производитель новее: в AlertSeverity добавлен символ (совместимое
	// изменение, 06, раздел 6.1). Потребитель получает UNKNOWN, событие не
	// теряется, замена — в счётчике alveola_msgbus_unknown_enum.
	embedded, err := avro.Embedded()
	require.NoError(t, err)
	current, _ := embedded.Schema("alerts.events.v1")
	newerText := strings.Replace(current.Text(), `"CRITICAL"`, `"CRITICAL",
                  "EMERGENCY"`, 1)
	require.NotEqual(t, current.Text(), newerText)
	newer, err := avro.Parse(newerText)
	require.NoError(t, err)
	newerID, err := reg.Client(t).Register(t.Context(), avro.Subject("newer-"+topic), newerText)
	require.NoError(t, err)
	body, err := newer.Encode([]byte(strings.Replace(alertTriggered(tenant, device), `"WARNING"`, `"EMERGENCY"`, 1)))
	require.NoError(t, err)
	fromNewer := uuid.Must(uuid.NewV7())
	require.NoError(t, cl.ProduceSync(t.Context(),
		&kgo.Record{Topic: topic, Key: []byte("k"), Value: avro.Frame(newerID, body), Headers: envelope(fromNewer)}).FirstErr())
	select {
	case ev := <-got:
		assert.Equal(t, fromNewer, ev.ID)
		assert.Contains(t, string(ev.Payload), `"severity":"UNKNOWN"`)
	case <-time.After(60 * time.Second):
		t.Fatal("запись производителя новее не обработана")
	}
	var rm metricdata.ResourceMetrics
	require.NoError(t, metrics.Collect(t.Context(), &rm))
	assert.Equal(t, int64(1), counterValue(rm, "alveola_msgbus_unknown_enum",
		attribute.String("consumer", "test.avro"), attribute.String("enum", "alveola.alert.v1.AlertSeverity")))
}

// counterValue — сумма счётчика name по точкам с атрибутами attrs.
func counterValue(rm metricdata.ResourceMetrics, name string, attrs ...attribute.KeyValue) int64 {
	var total int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if m.Name != name || !ok {
				continue
			}
		points:
			for _, dp := range sum.DataPoints {
				for _, a := range attrs {
					if v, found := dp.Attributes.Value(a.Key); !found || v != a.Value {
						continue points
					}
				}
				total += dp.Value
			}
		}
	}
	return total
}

func TestBus_FanOutAndEnvelope(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	topic, other := broker.Topic(t, "alerts.events"), broker.Topic(t, "rules.changed")
	broker.CreateTopics(t, 2, topic, other)
	d := newDB(t)
	r := d.replica(t, broker, Options{})
	got := make(chan call, 10)
	for _, s := range []struct{ topic, consumer string }{{topic, "test.a"}, {topic, "test.b"}, {other, "test.other"}} {
		require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
			Topic: s.topic, Consumer: s.consumer,
			Handler: func(ctx context.Context, ev msgbus.Event) error {
				ev.Traceparent = trace.SpanContextFromContext(ctx).TraceID().String()
				got <- call{consumer: s.consumer, event: ev, ok: true}
				return nil
			},
		}))
	}
	r.start(t)

	tenant := uuid.New()
	id := uuid.Must(uuid.NewV7())
	occurred := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	d.publish(t, r.pub, tenant, msgbus.Event{
		ID: id, Topic: topic, Type: "alveola.alert.v1.AlertTriggered",
		TenantID: tenant, Key: "alert-7", Payload: json.RawMessage(`{"alert_id":"alert-7"}`),
		OccurredAt: occurred, Traceparent: "00-" + traceID + "-00f067aa0ba902b7-01",
	})
	seen := map[string]msgbus.Event{}
	for range 2 {
		select {
		case c := <-got:
			seen[c.consumer] = c.event
		case <-time.After(60 * time.Second):
			t.Fatal("событие не доставлено")
		}
	}
	require.Contains(t, seen, "test.a")
	require.Contains(t, seen, "test.b")
	ev := seen["test.a"]
	assert.Equal(t, id, ev.ID)
	assert.Equal(t, topic, ev.Topic)
	assert.Equal(t, "alveola.alert.v1.AlertTriggered", ev.Type)
	assert.Equal(t, tenant, ev.TenantID)
	assert.Equal(t, "alert-7", ev.Key)
	assert.JSONEq(t, `{"alert_id":"alert-7"}`, string(ev.Payload))
	assert.True(t, ev.OccurredAt.Equal(occurred))
	assert.Equal(t, traceID, ev.Traceparent, "обработчик продолжает трассу производителя")
	select {
	case c := <-got:
		t.Fatalf("лишняя доставка: %s", c.consumer)
	case <-time.After(time.Second):
	}
}

// TC-NFR-REL2-01 через шину Kafka: дефект данных уходит в очередь
// неразобранных сразу, без повторов, с координатами записи, конвертом и
// зашифрованным телом; следующее событие ключа обрабатывается. Временный
// отказ повторяется и в очередь не попадает.
func TestBus_TC_NFR_REL2_01_DefectToDeadLetters(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	topic := broker.Topic(t, "telemetry.validated")
	broker.CreateTopics(t, 1, topic, msgbus.DLQTopic(topic))
	d := newDB(t)
	r := d.replica(t, broker, Options{})
	tenant, device := uuid.New(), uuid.New()
	type reading struct {
		N int `json:"n"`
	}
	var mu sync.Mutex
	calls := map[int]int{}
	processed := make(chan int, 10)
	require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
		Topic: topic, Consumer: "test.monitoring",
		Handler: func(_ context.Context, ev msgbus.Event) error {
			rd, err := msgbus.Decode[reading](ev)
			if err != nil {
				mu.Lock()
				calls[-1]++
				mu.Unlock()
				return err
			}
			mu.Lock()
			calls[rd.N]++
			n := calls[rd.N]
			mu.Unlock()
			if rd.N == 2 && n < 3 {
				return errors.New("временный отказ")
			}
			processed <- rd.N
			return nil
		},
	}))
	r.start(t)

	broken := devEvent(topic, tenant, device, 0)
	broken.ID = uuid.Must(uuid.NewV7())
	broken.Payload = json.RawMessage(`"не объект"`)
	d.publish(t, r.pub, tenant, broken)
	d.publish(t, r.pub, tenant, devEvent(topic, tenant, device, 1))
	d.publish(t, r.pub, tenant, devEvent(topic, tenant, device, 2))

	for _, want := range []int{1, 2} {
		select {
		case n := <-processed:
			assert.Equal(t, want, n)
		case <-time.After(60 * time.Second):
			t.Fatalf("событие %d не обработано", want)
		}
	}
	mu.Lock()
	assert.Equal(t, 1, calls[-1], "дефект данных не повторяется")
	assert.Equal(t, 3, calls[2], "временный отказ повторяется до успеха")
	mu.Unlock()

	var (
		id         uuid.UUID
		tenantID   *uuid.UUID
		class      string
		replayable bool
		headers    map[string]string
		payload    []byte
		origTopic  string
		partition  int32
		offset     int64
	)
	require.NoError(t, d.admin.QueryRow(t.Context(), `
		SELECT id, tenant_id, failure_class, replayable, original_headers, original_payload,
		       original_topic, original_partition, original_offset
		FROM platform.failed_messages WHERE consumer_group = 'test.monitoring'`).
		Scan(&id, &tenantID, &class, &replayable, &headers, &payload, &origTopic, &partition, &offset))
	assert.Equal(t, msgbus.DeadLetterID("test.monitoring", broken.ID), id)
	require.NotNil(t, tenantID)
	assert.Equal(t, tenant, *tenantID)
	assert.Equal(t, "SCHEMA_INVALID", class)
	assert.False(t, replayable)
	assert.Equal(t, broken.ID.String(), headers["event_id"])
	assert.Equal(t, tenant.String(), headers["tenant_id"])
	assert.Equal(t, topic, origTopic)
	assert.Equal(t, int32(0), partition)
	assert.Equal(t, int64(0), offset, "первая запись топика")
	plain, err := d.cipher.Open(payload, id[:])
	require.NoError(t, err)
	assert.JSONEq(t, `"не объект"`, string(plain))

	var n int
	require.NoError(t, d.admin.QueryRow(t.Context(), `SELECT count(*) FROM platform.failed_messages`).Scan(&n))
	assert.Equal(t, 1, n, "временный отказ в очередь неразобранных не попал")
	var status string
	require.NoError(t, d.admin.QueryRow(t.Context(), `
		SELECT status FROM platform.bus_deliveries WHERE consumer = 'test.monitoring' AND event_id = $1`, broken.ID).Scan(&status))
	assert.Equal(t, statusFailed, status)

	// R2.2.4: та же запись — в топике очереди, с ключом исходной записи.
	rec := pollOne(t, superClient(t, broker, kgo.ConsumeTopics(msgbus.DLQTopic(topic)),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart())))
	assert.Equal(t, broken.Key, string(rec.Key), "ключ исходной записи")
	var env envelope
	require.NoError(t, json.Unmarshal(rec.Value, &env))
	assert.Equal(t, topic, env.OriginalTopic)
	assert.Equal(t, int64(0), env.OriginalOffset)
	assert.Equal(t, "SCHEMA_INVALID", env.FailureClass)
	assert.False(t, env.Replayable)
	assert.Equal(t, "test.monitoring", env.ConsumerGroup)
	assert.JSONEq(t, `"не объект"`, string(env.OriginalPayload))
	assert.Equal(t, broken.ID.String(), string(env.OriginalHeaders["event_id"]))
	assert.Equal(t, id.String(), header(rec, headerEventID), "идентификатор отказа — как у строки таблицы")
	assert.Equal(t, tenant.String(), header(rec, headerTenantID))
}

// Исчерпанные попытки временного отказа не держат раздел вечно: событие
// уходит в очередь неразобранных с признаком «подлежит переигрыванию»,
// следующее событие ключа обрабатывается.
func TestBus_ExhaustedAttemptsReleasePartition(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	topic := broker.Topic(t, "telemetry.validated")
	broker.CreateTopics(t, 1, topic, msgbus.DLQTopic(topic))
	d := newDB(t)
	r := d.replica(t, broker, Options{MaxAttempts: 3})
	tenant, device := uuid.New(), uuid.New()
	processed := make(chan int, 10)
	require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
		Topic: topic, Consumer: "test.flaky",
		Handler: func(_ context.Context, ev msgbus.Event) error {
			p := decode(t, ev)
			if p.N == 0 {
				return apperr.New(apperr.Unavailable, "зависимость недоступна")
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
		assert.Equal(t, 1, n)
	case <-time.After(60 * time.Second):
		t.Fatal("следующее событие ключа не обработано")
	}
	var (
		class      string
		replayable bool
		retries    int
	)
	require.NoError(t, d.admin.QueryRow(t.Context(), `
		SELECT failure_class, replayable, retry_count FROM platform.failed_messages
		WHERE consumer_group = 'test.flaky'`).Scan(&class, &replayable, &retries))
	assert.Equal(t, "DOWNSTREAM_UNAVAILABLE", class)
	assert.True(t, replayable, "временный отказ подлежит переигрыванию")
	assert.Equal(t, 2, retries, "три попытки — два повтора")
}

// Запись без заголовка event_id (производитель вне шины нарушил конверт)
// — дефект SCHEMA_INVALID: в очередь неразобранных, раздел не стоит.
func TestBus_RecordWithoutEnvelopeToDeadLetters(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	topic := broker.Topic(t, "telemetry.validated")
	broker.CreateTopics(t, 1, topic, msgbus.DLQTopic(topic))
	d := newDB(t)
	r := d.replica(t, broker, Options{})
	processed := make(chan uuid.UUID, 10)
	require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
		Topic: topic, Consumer: "test.strict",
		Handler: func(_ context.Context, ev msgbus.Event) error {
			processed <- ev.ID
			return nil
		},
	}))
	r.start(t)

	good := uuid.Must(uuid.NewV7())
	cl := superClient(t, broker)
	require.NoError(t, cl.ProduceSync(t.Context(),
		&kgo.Record{Topic: topic, Key: []byte("k"), Value: []byte(`{}`)},
		&kgo.Record{Topic: topic, Key: []byte("k"), Value: []byte(`{}`),
			Headers: []kgo.RecordHeader{{Key: "event_id", Value: []byte(good.String())}, {Key: "event_type", Value: []byte("t")}}},
	).FirstErr())

	select {
	case id := <-processed:
		assert.Equal(t, good, id, "запись без конверта обработчику не передана")
	case <-time.After(60 * time.Second):
		t.Fatal("следующая запись не обработана")
	}
	var (
		class  string
		offset int64
	)
	require.NoError(t, d.admin.QueryRow(t.Context(), `
		SELECT failure_class, original_offset FROM platform.failed_messages WHERE consumer_group = 'test.strict'`).
		Scan(&class, &offset))
	assert.Equal(t, "SCHEMA_INVALID", class)
	assert.Equal(t, int64(0), offset)
}

// Реплики: подписка с группой обрабатывает событие один раз на все
// реплики, широковещательная — на каждой реплике. Остановка реплики
// передаёт её разделы оставшейся без потерь и без повторной обработки.
func TestBus_ReplicasGroupAndBroadcast(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	topic := broker.Topic(t, "tenant.status.changed")
	broker.CreateTopics(t, 4, topic)
	d := newDB(t)

	type hit struct {
		replica int
		id      uuid.UUID
	}
	var mu sync.Mutex
	var groupHits, broadcastHits []hit
	replicas := make([]*replica, 2)
	for i := range replicas {
		r := d.replica(t, broker, Options{})
		require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
			Topic: topic, Consumer: "test.group",
			Handler: func(_ context.Context, ev msgbus.Event) error {
				time.Sleep(2 * time.Millisecond)
				mu.Lock()
				defer mu.Unlock()
				groupHits = append(groupHits, hit{i, ev.ID})
				return nil
			},
		}))
		require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
			Topic: topic, Consumer: "test.broadcast", Broadcast: true,
			Handler: func(_ context.Context, ev msgbus.Event) error {
				mu.Lock()
				defer mu.Unlock()
				broadcastHits = append(broadcastHits, hit{i, ev.ID})
				return nil
			},
		}))
		r.start(t)
		replicas[i] = r
	}
	// Широковещательная подписка читает с конца: ждём, пока обе реплики
	// получили разделы, иначе ранние события им не достанутся.
	waitAssigned(t, broker, topic, "test.group", 2)
	time.Sleep(2 * time.Second)

	const total = 200
	tenant := uuid.New()
	ids := make([]uuid.UUID, total)
	for n := range total {
		ev := devEvent(topic, tenant, uuid.New(), n)
		ev.ID = uuid.Must(uuid.NewV7())
		ids[n] = ev.ID
		d.publish(t, replicas[n%2].pub, tenant, ev)
		if n == total/2 {
			replicas[0].stop(t) // реплика уходит посреди потока
		}
	}

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(uniq(groupHits, func(h hit) uuid.UUID { return h.id })) == total
	}, 120*time.Second, 100*time.Millisecond, "группа обработала все события")
	mu.Lock()
	defer mu.Unlock()
	assert.Len(t, groupHits, total, "каждое событие обработано группой один раз")
	perReplica := map[int]int{}
	for _, h := range broadcastHits {
		perReplica[h.replica]++
	}
	assert.Positive(t, perReplica[0], "широковещательная подписка на первой реплике")
	assert.Equal(t, total, perReplica[1], "вторая реплика получила все события широковещательно")
}

// Отказ брокера в правах — ошибка Run, а не молчаливое отставание:
// подписка принципала notifications на топик показаний (шаг 6, R2.2.1).
// Принципалы и права — из манифеста кластера; положительная проверка —
// публикатор monitoring-rules пишет тревогу, подписка Notifications её
// получает.
func TestBus_SASLPrincipalsAndAuthorization(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	users := testkit.KafkaUsers(t, "deploy/staging/kafka-users.yaml")
	var names []string
	for _, tp := range testkit.KafkaTopics(t, "deploy/staging/kafka-topics.yaml") {
		names = append(names, tp.Name)
	}
	broker.CreateTopics(t, 2, names...)
	passwords := broker.ApplyUsers(t, users)
	creds := func(_ context.Context, principal string) (string, error) {
		p, ok := passwords[principal]
		if !ok {
			return "", fmt.Errorf("нет пароля %s", principal)
		}
		return p, nil
	}
	principalOf := func(consumer string) (string, bool) {
		if len(consumer) > len("notification.") && consumer[:len("notification.")] == "notification." {
			return "notifications", true
		}
		return "", false
	}
	d := newDB(t)

	t.Run("allowed", func(t *testing.T) {
		r := d.replica(t, broker, Options{
			Brokers: broker.SASLBrokers, Credentials: creds, ConsumerPrincipal: principalOf,
			TablePrincipals: map[outbox.Table]string{table: "monitoring-rules"},
		})
		got := make(chan uuid.UUID, 1)
		require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
			Topic: "alerts.events.v1", Consumer: "notification.alerts",
			Handler: func(_ context.Context, ev msgbus.Event) error { got <- ev.ID; return nil },
		}))
		r.start(t)
		tenant := uuid.New()
		id := uuid.Must(uuid.NewV7())
		d.publish(t, r.pub, tenant, msgbus.Event{
			ID: id, Topic: "alerts.events.v1", Type: "alveola.alert.v1.AlertTriggered",
			TenantID: tenant, Key: "alert-1", Payload: json.RawMessage(`{}`),
		})
		select {
		case gotID := <-got:
			assert.Equal(t, id, gotID)
		case <-time.After(60 * time.Second):
			t.Fatal("тревога не доставлена через SASL")
		}
	})

	t.Run("subscription denied", func(t *testing.T) {
		r := d.replica(t, broker, Options{
			Brokers: broker.SASLBrokers, Credentials: creds, ConsumerPrincipal: principalOf,
			TablePrincipals: map[outbox.Table]string{table: "monitoring-rules"},
		})
		require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
			Topic: "telemetry.validated.v1", Consumer: "notification.readings",
			Handler: func(context.Context, msgbus.Event) error { return nil },
		}))
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		err := r.bus.Run(ctx)
		require.ErrorIs(t, err, kerr.TopicAuthorizationFailed)
		assert.Contains(t, err.Error(), "notification.readings")
	})

	t.Run("foreign group denied", func(t *testing.T) {
		// Группа Monitoring & Rules под принципалом notifications: тревоги
		// ему читать можно, а присоединиться к чужой группе — нет.
		r := d.replica(t, broker, Options{
			Brokers: broker.SASLBrokers, Credentials: creds,
			ConsumerPrincipal: func(string) (string, bool) { return "notifications", true },
			TablePrincipals:   map[outbox.Table]string{table: "monitoring-rules"},
		})
		require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
			Topic: "alerts.events.v1", Consumer: "monitoring.alerts",
			Handler: func(context.Context, msgbus.Event) error { return nil },
		}))
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		err := r.bus.Run(ctx)
		require.ErrorIs(t, err, kerr.GroupAuthorizationFailed)
	})

	t.Run("publish denied", func(t *testing.T) {
		// Владелец таблицы — notifications: записи ни в один топик у него
		// нет. Отказ брокера останавливает шину.
		r := d.replica(t, broker, Options{
			Brokers: broker.SASLBrokers, Credentials: creds, ConsumerPrincipal: principalOf,
			TablePrincipals: map[outbox.Table]string{table: "notifications"},
		})
		ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- r.bus.Run(ctx) }()
		tenant := uuid.New()
		d.publish(t, r.pub, tenant, msgbus.Event{
			Topic: "alerts.events.v1", Type: "alveola.alert.v1.AlertTriggered",
			TenantID: tenant, Key: "alert-2", Payload: json.RawMessage(`{}`),
		})
		err := <-done
		require.Error(t, err)
		assert.True(t, authError(err), "отказ в правах: %v", err)
	})

	t.Run("dead letter queues", func(t *testing.T) {
		// Потребитель пишет в очередь своего топика своим принципалом;
		// Notifications очередь показаний не читает; переигрывает dlq-replay.
		const topic = "telemetry.validated.v1"
		r := d.replica(t, broker, Options{
			Brokers: broker.SASLBrokers, Credentials: creds, MaxAttempts: 1,
			ConsumerPrincipal: func(string) (string, bool) { return "monitoring-rules", true },
			TablePrincipals:   map[outbox.Table]string{table: "monitoring-rules"},
		})
		require.NoError(t, r.bus.Subscribe(msgbus.Subscription{
			Topic: topic, Consumer: "monitoring.readings.dlq",
			Handler: func(context.Context, msgbus.Event) error {
				return apperr.New(apperr.Unavailable, "зависимость недоступна")
			},
		}))
		from := time.Now().Add(-time.Minute)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- r.bus.Run(ctx) }()
		t.Cleanup(func() { cancel(); <-done })
		waitAssigned(t, broker, topic, "monitoring.readings.dlq", 1)
		id := uuid.Must(uuid.NewV7())
		require.NoError(t, superClient(t, broker).ProduceSync(t.Context(), &kgo.Record{
			Topic: topic, Key: []byte("k"), Value: []byte(`{}`),
			Headers: []kgo.RecordHeader{{Key: "event_id", Value: []byte(id.String())}, {Key: "event_type", Value: []byte("t")}},
		}).FirstErr())
		queue := msgbus.DLQTopic(topic)
		rec := pollOne(t, superClient(t, broker, kgo.ConsumeTopics(queue), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart())))
		assert.Equal(t, "k", string(rec.Key))

		foreign := broker.Client(t, "notifications", passwords["notifications"],
			kgo.ConsumeTopics(queue), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
		pollCtx, stop := context.WithTimeout(t.Context(), 30*time.Second)
		defer stop()
		assert.ErrorIs(t, foreign.PollFetches(pollCtx).Err0(), kerr.TopicAuthorizationFailed, "Notifications не читает очередь показаний")

		res, err := Replay(t.Context(), ReplayOptions{
			Connection: Options{Brokers: broker.SASLBrokers, Credentials: creds},
			Topic:      topic, From: from, To: time.Now().Add(time.Minute), Apply: true,
		})
		require.NoError(t, err)
		assert.Equal(t, 1, res.Replayed, "dlq-replay читает очередь и пишет в исходный топик")
	})

	t.Run("no principal", func(t *testing.T) {
		r := d.replica(t, broker, Options{
			Brokers: broker.SASLBrokers, Credentials: creds, ConsumerPrincipal: principalOf,
			TablePrincipals: map[outbox.Table]string{table: "monitoring-rules"},
		})
		err := r.bus.Subscribe(msgbus.Subscription{
			Topic: "alerts.events.v1", Consumer: "unknown.alerts",
			Handler: func(context.Context, msgbus.Event) error { return nil },
		})
		assert.ErrorIs(t, err, ErrNoPrincipal)
		_, err = r.bus.Publisher("rules")
		assert.ErrorIs(t, err, ErrNoPrincipal)
	})
}

// Очистка удаляет только завершённые доставки старше срока хранения.
func TestBus_Cleanup(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	d := newDB(t)
	r := d.replica(t, broker, Options{})
	_, err := d.admin.Exec(t.Context(), `
		INSERT INTO platform.bus_deliveries (consumer, event_id, topic, partition_key, status, finished_at)
		VALUES ('test.c', gen_random_uuid(), 't', 'k1', 'PROCESSED', now() - interval '8 days'),
		       ('test.c', gen_random_uuid(), 't', 'k2', 'FAILED', now() - interval '1 day'),
		       ('test.c', gen_random_uuid(), 't', 'k3', 'PENDING', NULL)`)
	require.NoError(t, err)
	require.NoError(t, r.bus.cleanup(t.Context()))
	rows, err := d.admin.Query(t.Context(), `SELECT partition_key FROM platform.bus_deliveries ORDER BY 1`)
	require.NoError(t, err)
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Equal(t, []string{"k2", "k3"}, keys)
}

// Подписки и публикаторы регистрируются до запуска; имя потребителя
// уникально.
func TestBus_SubscribeRules(t *testing.T) {
	t.Parallel()
	broker := testkit.Kafka(t)
	topic := broker.Topic(t, "a")
	broker.CreateTopics(t, 1, topic)
	d := newDB(t)
	r := d.replica(t, broker, Options{})
	h := func(context.Context, msgbus.Event) error { return nil }
	require.NoError(t, r.bus.Subscribe(msgbus.Subscription{Topic: topic, Consumer: "test.one", Handler: h}))
	assert.ErrorIs(t, r.bus.Subscribe(msgbus.Subscription{Topic: topic, Consumer: "test.one", Handler: h}),
		msgbus.ErrDuplicateConsumer)
	assert.ErrorIs(t, r.bus.Subscribe(msgbus.Subscription{Topic: topic, Consumer: "", Handler: h}),
		msgbus.ErrInvalidSubscription)
	same, err := r.bus.Publisher(table)
	require.NoError(t, err)
	assert.Same(t, r.pub, same, "публикатор таблицы один")

	r.start(t)
	require.Eventually(t, func() bool {
		r.bus.mu.Lock()
		defer r.bus.mu.Unlock()
		return r.bus.running
	}, 5*time.Second, 10*time.Millisecond)
	assert.ErrorIs(t, r.bus.Subscribe(msgbus.Subscription{Topic: topic, Consumer: "test.late", Handler: h}), ErrStarted)
	_, err = r.bus.Publisher("rules")
	assert.ErrorIs(t, err, ErrStarted)
}

// superClient — клиент суперпользователя (слушатель без аутентификации).
func superClient(t *testing.T, b testkit.KafkaBroker, opts ...kgo.Opt) *kgo.Client {
	t.Helper()
	cl, err := kgo.NewClient(append([]kgo.Opt{kgo.SeedBrokers(b.Brokers...)}, opts...)...)
	require.NoError(t, err)
	t.Cleanup(cl.Close)
	return cl
}

// pollOne — первая запись клиента cl (не дольше 60 с).
func pollOne(t *testing.T, cl *kgo.Client) *kgo.Record {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	for {
		fs := cl.PollRecords(ctx, 1)
		require.NoError(t, ctx.Err(), "запись не прочитана")
		require.NoError(t, fs.Err0())
		if recs := fs.Records(); len(recs) > 0 {
			return recs[0]
		}
	}
}

// waitAssigned ждёт, пока в группе group не станет members участников с
// разделами topic.
func waitAssigned(t *testing.T, b testkit.KafkaBroker, topic, group string, members int) {
	t.Helper()
	adm := b.Admin(t)
	require.Eventually(t, func() bool {
		gs, err := adm.DescribeGroups(t.Context(), group)
		if err != nil {
			return false
		}
		g := gs[group]
		if g.State != "Stable" || len(g.Members) != members {
			return false
		}
		for _, m := range g.Members {
			a, ok := m.Assigned.AsConsumer()
			if !ok || len(a.Topics) == 0 || a.Topics[0].Topic != topic {
				return false
			}
		}
		return true
	}, 60*time.Second, 200*time.Millisecond, "группа %s: %d участников с разделами", group, members)
}

func uniq[T any, K comparable](xs []T, key func(T) K) map[K]bool {
	m := make(map[K]bool, len(xs))
	for _, x := range xs {
		m[key(x)] = true
	}
	return m
}
