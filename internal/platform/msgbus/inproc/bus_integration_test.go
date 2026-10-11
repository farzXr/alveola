//go:build integration

package inproc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/trace"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

// Шина проверяется на исходящей таблице-образце testkit.outbox (R0.2.8):
// модулей с собственными outbox ещё нет.
const table = outbox.Table("testkit")

// fastRetry — повтор без отсрочки: тесту не нужно ждать экспоненту river.
type fastRetry struct{}

func (fastRetry) NextRetry(*rivertype.JobRow) time.Time { return time.Now() }

type env struct {
	db     testkit.PostgresDB
	pool   *pg.Pool
	bus    *Bus
	pub    msgbus.Publisher
	admin  *pgx.Conn
	cipher *crypto.Cipher
}

func newEnv(t *testing.T, opts Options) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 20})
	require.NoError(t, err)
	t.Cleanup(closePool)

	if opts.FetchPollInterval == 0 {
		opts.FetchPollInterval = 100 * time.Millisecond
	}
	if opts.RetryPolicy == nil {
		opts.RetryPolicy = fastRetry{}
	}
	if opts.Outbox.Interval == 0 {
		opts.Outbox.Interval = 50 * time.Millisecond
	}
	opts.MeterProvider = sdkmetric.NewMeterProvider()
	cipher, err := crypto.New(bytes.Repeat([]byte{5}, crypto.KeySize))
	require.NoError(t, err)
	opts.DeadLetters, err = msgbus.NewFailedMessages(pool, cipher, clock.System{}, opts.MeterProvider)
	require.NoError(t, err)
	b, err := New(pool, clock.System{}, opts)
	require.NoError(t, err)
	pub, err := b.Publisher(table)
	require.NoError(t, err)

	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	return &env{db: db, pool: pool, bus: b, pub: pub, admin: admin, cipher: cipher}
}

// run запускает шину до конца теста.
func (e *env) run(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.bus.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})
}

// publish публикует событие в отдельной транзакции организации tenant.
func (e *env) publish(t *testing.T, tenant uuid.UUID, ev msgbus.Event) {
	t.Helper()
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		return e.pub.Publish(t.Context(), tx, ev)
	}))
}

func devEvent(tenant, device uuid.UUID, n int) msgbus.Event {
	return msgbus.Event{
		Topic:    "telemetry.validated.v1",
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

// call — вызов обработчика.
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

// Результат задачи: порядок в пределах устройства сохраняется. Два
// устройства, два подписчика, десять воркеров, случайная длительность
// обработки и ошибка обработчика в середине потока одного устройства: у
// каждого подписчика события каждого устройства обработаны строго в
// порядке публикации, каждое — один раз.
func TestBus_PreservesOrderWithinDevice(t *testing.T) {
	t.Parallel()
	e := newEnv(t, Options{MaxWorkers: 10})
	tenant := uuid.New()
	devices := []uuid.UUID{uuid.New(), uuid.New()}
	const perDevice = 25

	j := &journal{}
	var failedOnce sync.Once
	for _, consumer := range []string{"test.first", "test.second"} {
		require.NoError(t, e.bus.Subscribe(msgbus.Subscription{
			Topic: "telemetry.validated.v1", Consumer: consumer,
			Handler: func(_ context.Context, ev msgbus.Event) error {
				// Длительность обработки 0–3 мс — из случайных битов UUIDv7
				// события: воркеры завершают задания не в порядке взятия.
				time.Sleep(time.Duration(ev.ID[15]%4) * time.Millisecond)
				p := decode(t, ev)
				// Первый обработчик один раз отказывает на 10-м событии
				// первого устройства: следующие события устройства ждут
				// успешного повтора.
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
	e.run(t)

	for n := range perDevice {
		for _, d := range devices {
			e.publish(t, tenant, devEvent(tenant, d, n))
		}
	}

	require.Eventually(t, func() bool {
		return len(j.succeeded("test.first")) == 2*perDevice && len(j.succeeded("test.second")) == 2*perDevice
	}, 60*time.Second, 50*time.Millisecond, "все события обработаны обоими подписчиками")

	// Ни один вызов обработчика (в том числе неудачный) не обогнал
	// предыдущее событие своего устройства.
	last := map[string]int{}
	for _, c := range j.snapshot() {
		p := decode(t, c.event)
		k := c.consumer + "/" + p.DeviceID.String()
		prev, seen := last[k]
		if seen {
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
		for _, d := range devices {
			want := make([]int, perDevice)
			for i := range want {
				want[i] = i
			}
			assert.Equal(t, want, got[d], "%s, устройство %s", consumer, d)
		}
	}
}

// Идемпотентность по event_id. Повторная передача пакета публикатором
// outbox (после его падения) не создаёт второй доставки, а повторное
// выполнение задания уже обработанной доставки не вызывает обработчик.
func TestBus_IdempotentByEventID(t *testing.T) {
	t.Parallel()
	e := newEnv(t, Options{})
	var mu sync.Mutex
	calls := map[uuid.UUID]int{}
	require.NoError(t, e.bus.Subscribe(msgbus.Subscription{
		Topic: "alerts.events.v1", Consumer: "test.alerts",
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

	m := outbox.Message{
		ID: uuid.Must(uuid.NewV7()), TenantID: uuid.New(), Key: "alert-1", Kind: outbox.KindDomainEvent,
		Topic: "alerts.events.v1", EventType: "alveola.alert.v1.AlertTriggered",
		Payload: json.RawMessage(`{}`), CreatedAt: time.Now().UTC(),
	}
	// Публикатор outbox передал пакет, упал до отметки и передал снова.
	require.NoError(t, e.bus.Publish(t.Context(), []outbox.Message{m}))
	require.NoError(t, e.bus.Publish(t.Context(), []outbox.Message{m}))
	var jobs int
	require.NoError(t, e.admin.QueryRow(t.Context(),
		`SELECT count(*) FROM platform.river_job WHERE kind = 'msgbus.delivery'`).Scan(&jobs))
	assert.Equal(t, 1, jobs, "второе задание не создано")

	e.run(t)
	require.Eventually(t, func() bool { return count(m.ID) == 1 }, 30*time.Second, 50*time.Millisecond)

	// river выполняет задание повторно (at-least-once): например, после
	// падения процесса между обработкой и отметкой задания.
	res, err := e.bus.river.Insert(t.Context(), newDeliveryArgs("test.alerts", m), nil)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		job, err := e.bus.river.JobGet(t.Context(), res.Job.ID)
		require.NoError(t, err)
		return job.State == rivertype.JobStateCompleted
	}, 30*time.Second, 50*time.Millisecond)
	assert.Equal(t, 1, count(m.ID), "обработчик не вызван повторно")
}

// Событие уходит всем подписчикам своего топика и только им; поля
// конверта и трасса производителя доходят до обработчика.
func TestBus_FanOutAndEnvelope(t *testing.T) {
	t.Parallel()
	e := newEnv(t, Options{})
	got := make(chan call, 10)
	for _, s := range []struct{ topic, consumer string }{
		{"alerts.events.v1", "test.a"},
		{"alerts.events.v1", "test.b"},
		{"rules.changed.v1", "test.other"},
	} {
		require.NoError(t, e.bus.Subscribe(msgbus.Subscription{
			Topic: s.topic, Consumer: s.consumer,
			Handler: func(ctx context.Context, ev msgbus.Event) error {
				// Трасса производителя продолжается в обработчике.
				ev.Traceparent = trace.SpanContextFromContext(ctx).TraceID().String()
				got <- call{consumer: s.consumer, event: ev, ok: true}
				return nil
			},
		}))
	}
	e.run(t)

	tenant := uuid.New()
	id := uuid.Must(uuid.NewV7())
	occurred := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	e.publish(t, tenant, msgbus.Event{
		ID: id, Topic: "alerts.events.v1", Type: "alveola.alert.v1.AlertTriggered",
		TenantID: tenant, Key: "alert-7", Payload: json.RawMessage(`{"alert_id":"alert-7"}`),
		OccurredAt: occurred, Traceparent: "00-" + traceID + "-00f067aa0ba902b7-01",
	})

	seen := map[string]msgbus.Event{}
	for range 2 {
		select {
		case c := <-got:
			seen[c.consumer] = c.event
		case <-time.After(30 * time.Second):
			t.Fatal("событие не доставлено")
		}
	}
	require.Contains(t, seen, "test.a")
	require.Contains(t, seen, "test.b")
	ev := seen["test.a"]
	assert.Equal(t, id, ev.ID)
	assert.Equal(t, "alerts.events.v1", ev.Topic)
	assert.Equal(t, "alveola.alert.v1.AlertTriggered", ev.Type)
	assert.Equal(t, tenant, ev.TenantID)
	assert.Equal(t, "alert-7", ev.Key)
	assert.JSONEq(t, `{"alert_id":"alert-7"}`, string(ev.Payload))
	assert.True(t, ev.OccurredAt.Equal(occurred))
	assert.Equal(t, traceID, ev.Traceparent, "обработчик продолжает трассу производителя")

	var other int
	require.NoError(t, e.admin.QueryRow(t.Context(),
		`SELECT count(*) FROM platform.bus_deliveries WHERE consumer = 'test.other'`).Scan(&other))
	assert.Zero(t, other, "подписчик другого топика события не получил")
}

// Исчерпанные попытки временного отказа не держат ключ вечно: событие
// уходит в очередь неразобранных с признаком «подлежит переигрыванию»,
// доставка завершается отказом (FAILED), следующее событие ключа
// обрабатывается.
func TestBus_ExhaustedAttemptsReleaseKey(t *testing.T) {
	t.Parallel()
	e := newEnv(t, Options{MaxAttempts: 2})
	tenant, device := uuid.New(), uuid.New()
	processed := make(chan int, 10)
	require.NoError(t, e.bus.Subscribe(msgbus.Subscription{
		Topic: "telemetry.validated.v1", Consumer: "test.flaky",
		Handler: func(_ context.Context, ev msgbus.Event) error {
			p := decode(t, ev)
			if p.N == 0 {
				return apperr.New(apperr.Unavailable, "зависимость недоступна")
			}
			processed <- p.N
			return nil
		},
	}))
	e.run(t)
	e.publish(t, tenant, devEvent(tenant, device, 0))
	e.publish(t, tenant, devEvent(tenant, device, 1))

	select {
	case n := <-processed:
		assert.Equal(t, 1, n)
	case <-time.After(60 * time.Second):
		t.Fatal("следующее событие ключа не обработано")
	}
	var status string
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT d.status FROM platform.bus_deliveries d
		JOIN platform.river_job j ON j.id = d.job_id
		WHERE d.consumer = 'test.flaky' AND j.args->>'payload' LIKE '%"n": 0%'`).Scan(&status))
	assert.Equal(t, statusFailed, status)

	var class string
	var replayable bool
	var retries int
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT failure_class, replayable, retry_count FROM platform.failed_messages
		WHERE consumer_group = 'test.flaky'`).Scan(&class, &replayable, &retries))
	assert.Equal(t, "DOWNSTREAM_UNAVAILABLE", class)
	assert.True(t, replayable, "временный отказ подлежит переигрыванию")
	assert.Equal(t, 1, retries, "две попытки — один повтор")
}

// TC-NFR-REL2-01 через шину: дефект данных (тело не разбирается) уходит
// в очередь неразобранных сразу, без повторов, с конвертом и
// зашифрованным телом; следующее событие ключа обрабатывается. Временный
// отказ повторяется и в очередь не попадает.
func TestBus_TC_NFR_REL2_01_DefectToDeadLetters(t *testing.T) {
	t.Parallel()
	e := newEnv(t, Options{})
	tenant, device := uuid.New(), uuid.New()
	type reading struct {
		N int `json:"n"`
	}
	var mu sync.Mutex
	calls := map[int]int{}
	processed := make(chan int, 10)
	require.NoError(t, e.bus.Subscribe(msgbus.Subscription{
		Topic: "telemetry.validated.v1", Consumer: "test.monitoring",
		Handler: func(_ context.Context, ev msgbus.Event) error {
			r, err := msgbus.Decode[reading](ev)
			if err != nil {
				mu.Lock()
				calls[-1]++
				mu.Unlock()
				return err
			}
			mu.Lock()
			calls[r.N]++
			n := calls[r.N]
			mu.Unlock()
			if r.N == 2 && n < 3 {
				return errors.New("временный отказ") // два повтора, затем успех
			}
			processed <- r.N
			return nil
		},
	}))
	e.run(t)

	broken := devEvent(tenant, device, 0)
	broken.ID = uuid.Must(uuid.NewV7())
	broken.Payload = json.RawMessage(`"не объект"`)
	e.publish(t, tenant, broken)
	e.publish(t, tenant, devEvent(tenant, device, 1))
	e.publish(t, tenant, devEvent(tenant, device, 2))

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
	)
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT id, tenant_id, failure_class, replayable, original_headers, original_payload
		FROM platform.failed_messages WHERE consumer_group = 'test.monitoring'`).
		Scan(&id, &tenantID, &class, &replayable, &headers, &payload))
	assert.Equal(t, msgbus.DeadLetterID("test.monitoring", broken.ID), id)
	require.NotNil(t, tenantID)
	assert.Equal(t, tenant, *tenantID)
	assert.Equal(t, "SCHEMA_INVALID", class)
	assert.False(t, replayable)
	assert.Equal(t, broken.ID.String(), headers["event_id"])
	assert.Equal(t, tenant.String(), headers["tenant_id"])
	plain, err := e.cipher.Open(payload, id[:])
	require.NoError(t, err)
	assert.JSONEq(t, `"не объект"`, string(plain))

	var n int
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT count(*) FROM platform.failed_messages`).Scan(&n))
	assert.Equal(t, 1, n, "временный отказ в очередь неразобранных не попал")
}

// Очистка удаляет только завершённые доставки старше срока хранения.
func TestBus_CleanupKeepsPending(t *testing.T) {
	t.Parallel()
	e := newEnv(t, Options{})
	_, err := e.admin.Exec(t.Context(), `
		INSERT INTO platform.bus_deliveries (consumer, event_id, topic, partition_key, status, finished_at)
		VALUES ('test.c', gen_random_uuid(), 't', 'k1', 'PROCESSED', now() - interval '8 days'),
		       ('test.c', gen_random_uuid(), 't', 'k2', 'PROCESSED', now() - interval '1 day'),
		       ('test.c', gen_random_uuid(), 't', 'k3', 'PENDING', NULL)`)
	require.NoError(t, err)

	require.NoError(t, e.bus.cleanup(t.Context()))
	rows, err := e.admin.Query(t.Context(), `SELECT partition_key FROM platform.bus_deliveries ORDER BY 1`)
	require.NoError(t, err)
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Equal(t, []string{"k2", "k3"}, keys)
}

// Подписки регистрируются до запуска; имя потребителя уникально.
func TestBus_SubscribeRules(t *testing.T) {
	t.Parallel()
	e := newEnv(t, Options{})
	h := func(context.Context, msgbus.Event) error { return nil }
	require.NoError(t, e.bus.Subscribe(msgbus.Subscription{Topic: "a.v1", Consumer: "test.one", Handler: h}))
	assert.ErrorIs(t, e.bus.Subscribe(msgbus.Subscription{Topic: "b.v1", Consumer: "test.one", Handler: h}),
		msgbus.ErrDuplicateConsumer)
	assert.ErrorIs(t, e.bus.Subscribe(msgbus.Subscription{Topic: "b.v1", Consumer: "", Handler: h}),
		msgbus.ErrInvalidSubscription)

	same, err := e.bus.Publisher(table)
	require.NoError(t, err)
	assert.Same(t, e.pub, same, "публикатор таблицы один")

	e.run(t)
	require.Eventually(t, func() bool {
		e.bus.mu.RLock()
		defer e.bus.mu.RUnlock()
		return e.bus.running
	}, 5*time.Second, 10*time.Millisecond)
	assert.ErrorIs(t, e.bus.Subscribe(msgbus.Subscription{Topic: "c.v1", Consumer: "test.late", Handler: h}), ErrStarted)
	_, err = e.bus.Publisher("rules")
	assert.ErrorIs(t, err, ErrStarted)
}
