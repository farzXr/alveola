//go:build integration

package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

// Таблица-образец testkit.outbox создана функцией platform.create_outbox
// в шаблоне базы тестов (internal/platform/testkit/sql/testkit_outbox.sql)
// и содержит строки фикстуры TwoTenants только там, где она вызвана.
const table = Table("testkit")

type env struct {
	db     testkit.PostgresDB
	pool   *pg.Pool
	writer *Writer
	admin  *pgx.Conn
	a, b   uuid.UUID
}

func newEnv(t *testing.T, maxConns int32) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: maxConns})
	require.NoError(t, err)
	t.Cleanup(closePool)
	w, err := NewWriter(table, clock.System{})
	require.NoError(t, err)
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	return &env{db: db, pool: pool, writer: w, admin: admin, a: uuid.New(), b: uuid.New()}
}

func event(tenant uuid.UUID, key string, n int) Message {
	return Message{
		TenantID:  tenant,
		Key:       key,
		Topic:     "testkit.events.v1",
		EventType: "alveola.testkit.v1.Happened",
		Payload:   json.RawMessage(fmt.Sprintf(`{"n":%d}`, n)),
	}
}

// enqueue записывает события в одной транзакции организации tenant.
func (e *env) enqueue(t *testing.T, tenant uuid.UUID, msgs ...Message) []Message {
	t.Helper()
	var out []Message
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		for _, m := range msgs {
			got, err := e.writer.Enqueue(t.Context(), tx, m)
			if err != nil {
				return err
			}
			out = append(out, got)
		}
		return nil
	}))
	return out
}

// recorder — получатель, запоминающий переданные записи.
type recorder struct {
	mu   sync.Mutex
	msgs []Message
}

func (r *recorder) Publish(_ context.Context, msgs []Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, msgs...)
	return nil
}

func (r *recorder) ids() []uuid.UUID {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]uuid.UUID, len(r.msgs))
	for i, m := range r.msgs {
		out[i] = m.ID
	}
	return out
}

func (e *env) publisher(t *testing.T, sink Sink, opts PublisherOptions) *Publisher {
	t.Helper()
	if opts.MeterProvider == nil {
		opts.MeterProvider = sdkmetric.NewMeterProvider()
	}
	p, err := NewPublisher(e.pool, table, sink, opts)
	require.NoError(t, err)
	return p
}

// row — состояние записи глазами суперпользователя (в обход RLS).
type row struct {
	published bool
	attempts  int
	lastError *string
	leased    bool
	seq       int64
}

func (e *env) row(t *testing.T, id uuid.UUID) row {
	t.Helper()
	var r row
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT published_at IS NOT NULL, attempts, last_error,
		       locked_until IS NOT NULL AND locked_until > now(), seq
		FROM testkit.outbox WHERE id = $1`, id).Scan(&r.published, &r.attempts, &r.lastError, &r.leased, &r.seq))
	return r
}

func pgCode(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

// Результат задачи: событие публикуется ровно после фиксации транзакции.
// Пока транзакция с доменным изменением открыта, публикатор записи не
// видит; после COMMIT — публикует.
func TestOutbox_PublishedOnlyAfterCommit(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 4)
	rec := &recorder{}
	p := e.publisher(t, rec, PublisherOptions{})

	var id uuid.UUID
	require.NoError(t, e.pool.InTenantTx(t.Context(), e.a, func(tx pgx.Tx) error {
		m, err := e.writer.Enqueue(t.Context(), tx, event(e.a, "k1", 1))
		if err != nil {
			return err
		}
		id = m.ID
		// Публикатор работает в своих транзакциях на другом соединении.
		n, err := p.PublishOnce(t.Context())
		require.NoError(t, err)
		assert.Zero(t, n, "незафиксированная запись не публикуется")
		return nil
	}))

	n, err := p.PublishOnce(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, []uuid.UUID{id}, rec.ids())
	r := e.row(t, id)
	assert.True(t, r.published)
	assert.False(t, r.leased, "аренда снята отметкой")
	assert.Equal(t, 1, r.attempts)
}

// Откат транзакции доменного изменения откатывает и событие: публиковать
// нечего.
func TestOutbox_RollbackLeavesNoEvent(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 2)
	errDomain := errors.New("доменная ошибка")
	err := e.pool.InTenantTx(t.Context(), e.a, func(tx pgx.Tx) error {
		if _, err := e.writer.Enqueue(t.Context(), tx, event(e.a, "k1", 1)); err != nil {
			return err
		}
		return errDomain
	})
	require.ErrorIs(t, err, errDomain)

	var count int
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT count(*) FROM testkit.outbox`).Scan(&count))
	assert.Zero(t, count)

	rec := &recorder{}
	n, err := e.publisher(t, rec, PublisherOptions{}).PublishOnce(t.Context())
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Empty(t, rec.ids())
}

// Результат задачи: потеря при падении публикатора исключена. Публикатор
// взял запись в аренду и «упал» (не передал и не отметил её): до
// истечения аренды запись не берёт никто, после — второй публикатор
// доставляет её повторно.
func TestOutbox_PublisherCrashAfterClaimRedelivers(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 4)
	ms := e.enqueue(t, e.a, event(e.a, "k1", 1))

	lease := 500 * time.Millisecond
	crashed := e.publisher(t, &recorder{}, PublisherOptions{Lease: lease})
	claimed, err := crashed.claim(t.Context())
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	// Здесь процесс публикатора завершается: ни Publish, ни markPublished.

	rec := &recorder{}
	survivor := e.publisher(t, rec, PublisherOptions{Lease: lease})
	n, err := survivor.PublishOnce(t.Context())
	require.NoError(t, err)
	assert.Zero(t, n, "запись в аренде у упавшего публикатора")

	require.Eventually(t, func() bool {
		n, err := survivor.PublishOnce(t.Context())
		require.NoError(t, err)
		return n == 1
	}, 10*time.Second, 50*time.Millisecond, "после истечения аренды запись доставлена")
	assert.Equal(t, []uuid.UUID{ms[0].ID}, rec.ids())
	r := e.row(t, ms[0].ID)
	assert.True(t, r.published)
	assert.Equal(t, 2, r.attempts, "две аренды: упавшего и выжившего публикатора")
}

// Конкурентные публикаторы (реплики) не публикуют одну запись дважды и
// не нарушают порядок внутри ключа: пока голова ключа не отмечена,
// следующую запись ключа не берёт никто.
func TestOutbox_ConcurrentPublishersNoDoubleDelivery(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 12)
	const keys, perKey = 10, 15
	var all []Message
	for k := range keys {
		tenant := e.a
		if k%2 == 1 {
			tenant = e.b
		}
		for i := range perKey {
			all = append(all, e.enqueue(t, tenant, event(tenant, fmt.Sprintf("key-%d", k), i))...)
		}
	}

	var (
		mu        sync.Mutex
		delivered = map[uuid.UUID]int{}
		inFlight  = map[string]bool{} // ключи, публикуемые прямо сейчас
		lastSeq   = map[string]int64{}
		problems  []string
	)
	sink := SinkFunc(func(_ context.Context, msgs []Message) error {
		mu.Lock()
		for _, m := range msgs {
			if inFlight[m.Key] {
				problems = append(problems, "ключ "+m.Key+" публикуется двумя публикаторами одновременно")
			}
			inFlight[m.Key] = true
			if m.Seq <= lastSeq[m.Key] {
				problems = append(problems, fmt.Sprintf("ключ %s: seq %d после %d", m.Key, m.Seq, lastSeq[m.Key]))
			}
			lastSeq[m.Key] = m.Seq
			delivered[m.ID]++
		}
		mu.Unlock()
		time.Sleep(2 * time.Millisecond) // окно для гонки реплик
		mu.Lock()
		for _, m := range msgs {
			inFlight[m.Key] = false
		}
		mu.Unlock()
		return nil
	})

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for range 4 {
		p := e.publisher(t, sink, PublisherOptions{Batch: 4})
		wg.Go(func() {
			for ctx.Err() == nil {
				mu.Lock()
				done := len(delivered) == len(all)
				mu.Unlock()
				if done {
					return
				}
				if _, err := p.PublishOnce(ctx); err != nil && ctx.Err() == nil {
					t.Errorf("PublishOnce: %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
	require.NoError(t, ctx.Err(), "все записи опубликованы до таймаута")

	assert.Empty(t, problems)
	require.Len(t, delivered, len(all))
	for _, m := range all {
		assert.Equal(t, 1, delivered[m.ID], "запись %s доставлена ровно один раз", m.ID)
	}
}

// Получатель отверг пакет: причина и число попыток сохраняются, повтор —
// после паузы, а не в следующем цикле; после успеха отметка снимает
// причину.
func TestOutbox_SinkFailureRetriedWithBackoff(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 2)
	ms := e.enqueue(t, e.a, event(e.a, "k1", 1))

	fail := true
	var calls int
	sink := SinkFunc(func(context.Context, []Message) error {
		calls++
		if fail {
			return errors.New("получатель недоступен")
		}
		return nil
	})
	p := e.publisher(t, sink, PublisherOptions{Lease: 300 * time.Millisecond})

	_, err := p.PublishOnce(t.Context())
	require.ErrorContains(t, err, "получатель недоступен")
	r := e.row(t, ms[0].ID)
	assert.False(t, r.published)
	assert.Equal(t, 1, r.attempts)
	require.NotNil(t, r.lastError)
	assert.Equal(t, "получатель недоступен", *r.lastError)
	assert.True(t, r.leased, "повтор отложен")

	n, err := p.PublishOnce(t.Context())
	require.NoError(t, err)
	assert.Zero(t, n, "до истечения паузы запись не берётся")
	assert.Equal(t, 1, calls)

	fail = false
	require.Eventually(t, func() bool {
		n, err := p.PublishOnce(t.Context())
		require.NoError(t, err)
		return n == 1
	}, 10*time.Second, 50*time.Millisecond)
	r = e.row(t, ms[0].ID)
	assert.True(t, r.published)
	assert.Nil(t, r.lastError)
	assert.Equal(t, 2, r.attempts)
}

// Приоритет действует между разными ключами, внутри ключа порядок задаёт
// только seq: запись с высоким приоритетом не обгоняет более раннюю
// запись своего ключа (transactional-outbox.puml).
func TestOutbox_PriorityBetweenKeysSeqWithinKey(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 2)
	grant := Message{TenantID: e.a, Key: "site:S#admin@user:U", Kind: KindRelation, Op: OpWrite, Payload: json.RawMessage(`{}`)}
	revokeSame := grant
	revokeSame.Op, revokeSame.Priority = OpDelete, 10
	revokeOther := Message{TenantID: e.a, Key: "site:T#admin@user:V", Kind: KindRelation, Op: OpDelete, Priority: 10, Payload: json.RawMessage(`{}`)}
	ms := e.enqueue(t, e.a, grant, revokeSame, revokeOther)

	rec := &recorder{}
	p := e.publisher(t, rec, PublisherOptions{})
	n, err := p.PublishOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, n)
	// Первым — отзыв другого ключа (приоритет), затем голова ключа S.
	assert.Equal(t, []uuid.UUID{ms[2].ID, ms[0].ID}, rec.ids())

	n, err = p.PublishOnce(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, n)
	assert.Equal(t, []uuid.UUID{ms[2].ID, ms[0].ID, ms[1].ID}, rec.ids())
}

// Два публикатора одной таблицы делят записи по видам (R1.3.2): шина
// берёт только доменные события, публикатор отношений — только записи
// RELATION; запись другого вида публикатор не трогает и не помечает.
func TestOutbox_KindsSplitBetweenPublishers(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 4)
	rel := Message{TenantID: e.a, Key: "organization:T#role@user:U", Kind: KindRelation, Op: OpWrite, Payload: json.RawMessage(`{}`)}
	ms := e.enqueue(t, e.a, event(e.a, "k1", 1), rel, event(e.a, "k2", 2))

	events, relations := &recorder{}, &recorder{}
	pe := e.publisher(t, events, PublisherOptions{Kinds: []Kind{KindDomainEvent}})
	pr := e.publisher(t, relations, PublisherOptions{Kinds: []Kind{KindRelation}})

	n, err := pe.PublishOnce(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	assert.ElementsMatch(t, []uuid.UUID{ms[0].ID, ms[2].ID}, events.ids())
	assert.False(t, e.row(t, ms[1].ID).published, "запись отношения шина не публикует")
	assert.Zero(t, e.row(t, ms[1].ID).attempts, "и в аренду не берёт")

	n, err = pr.PublishOnce(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, []uuid.UUID{ms[1].ID}, relations.ids())

	_, err = NewPublisher(e.pool, table, events, PublisherOptions{Kinds: []Kind{"EVENT"}})
	assert.ErrorIs(t, err, ErrInvalidKind)
}

// Две транзакции одного ключа фиксируются в порядке seq: вторая ждёт
// блокировку ключа до фиксации первой. Без блокировки поздняя запись
// получила бы меньший seq, но была бы видна публикатору раньше.
func TestWriter_SameKeyTransactionsSerialized(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 4)

	firstEnqueued := make(chan struct{})
	releaseFirst := make(chan struct{})
	var first, second Message
	var wg sync.WaitGroup
	wg.Go(func() {
		assert.NoError(t, e.pool.InTenantTx(t.Context(), e.a, func(tx pgx.Tx) error {
			m, err := e.writer.Enqueue(t.Context(), tx, event(e.a, "k1", 1))
			first = m
			close(firstEnqueued)
			<-releaseFirst
			return err
		}))
	})
	<-firstEnqueued

	secondDone := make(chan struct{})
	wg.Go(func() {
		defer close(secondDone)
		assert.NoError(t, e.pool.InTenantTx(t.Context(), e.a, func(tx pgx.Tx) error {
			m, err := e.writer.Enqueue(t.Context(), tx, event(e.a, "k1", 2))
			second = m
			return err
		}))
	})
	waited := false
	select {
	case <-secondDone:
	case <-time.After(300 * time.Millisecond):
		waited = true
	}
	close(releaseFirst)
	wg.Wait()
	assert.True(t, waited, "вторая транзакция ключа не дождалась фиксации первой")

	assert.Less(t, e.row(t, first.ID).seq, e.row(t, second.ID).seq)
}

// Запись чужой организации отвергается политикой WITH CHECK: Writer
// пишет в транзакции вызывающего и подчиняется его контексту.
func TestWriter_ForeignTenantRejected(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 2)
	err := e.pool.InTenantTx(t.Context(), e.a, func(tx pgx.Tx) error {
		_, err := e.writer.Enqueue(t.Context(), tx, event(e.b, "k1", 1))
		return err
	})
	assert.Equal(t, "42501", pgCode(err))
}

// Writer заполняет конверт: event_id (UUIDv7), момент события и
// traceparent текущего спана.
func TestWriter_FillsEnvelope(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 2)
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	w, err := NewWriter(table, clock.NewFake(at))
	require.NoError(t, err)

	var got Message
	require.NoError(t, e.pool.InTenantTx(t.Context(), e.a, func(tx pgx.Tx) error {
		got, err = w.Enqueue(t.Context(), tx, event(e.a, "k1", 1))
		return err
	}))
	assert.Equal(t, uuid.Version(7), got.ID.Version())
	assert.Equal(t, KindDomainEvent, got.Kind)
	assert.True(t, got.CreatedAt.Equal(at))

	rec := &recorder{}
	_, err = e.publisher(t, rec, PublisherOptions{}).PublishOnce(t.Context())
	require.NoError(t, err)
	require.Len(t, rec.msgs, 1)
	m := rec.msgs[0]
	assert.Equal(t, got.ID, m.ID)
	assert.Equal(t, e.a, m.TenantID)
	assert.Equal(t, "k1", m.Key)
	assert.Equal(t, "testkit.events.v1", m.Topic)
	assert.Equal(t, "alveola.testkit.v1.Happened", m.EventType)
	assert.JSONEq(t, `{"n":1}`, string(m.Payload))
	assert.True(t, m.CreatedAt.Equal(at))
	assert.Positive(t, m.Seq)
}

// Сверщик: расхождение исправляется записью через тот же outbox, вторая
// сверка расхождений не находит; счётчик расхождений растёт.
func TestReconciler_EnqueuesCorrections(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 2)
	rec := &recorder{}
	p := e.publisher(t, rec, PublisherOptions{})

	// Желаемое состояние — три ключа; фактическое — то, что дошло до
	// получателя.
	desired := []string{"k1", "k2", "k3"}
	check := Check{Name: "testkit", Run: func(ctx context.Context) (int, error) {
		have := map[string]bool{}
		rec.mu.Lock()
		for _, m := range rec.msgs {
			have[m.Key] = true
		}
		rec.mu.Unlock()
		drift := 0
		for _, k := range desired {
			if have[k] {
				continue
			}
			drift++
			if err := e.pool.InTenantTx(ctx, e.a, func(tx pgx.Tx) error {
				_, err := e.writer.Enqueue(ctx, tx, event(e.a, k, 0))
				return err
			}); err != nil {
				return drift, err
			}
		}
		return drift, nil
	}}
	reader := sdkmetric.NewManualReader()
	r, err := NewReconciler(ReconcilerOptions{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))}, check)
	require.NoError(t, err)

	e.enqueue(t, e.a, event(e.a, "k1", 0))
	_, err = p.PublishOnce(t.Context())
	require.NoError(t, err)

	drift, err := r.RunOnce(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 2, drift)
	_, err = p.PublishOnce(t.Context())
	require.NoError(t, err)

	drift, err = r.RunOnce(t.Context())
	require.NoError(t, err)
	assert.Zero(t, drift, "после публикации исправлений расхождений нет")
	assert.Equal(t, int64(2), counterValue(t, reader, "alveola_outbox_drift"))
}
