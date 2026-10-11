//go:build integration

package jobs

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
	pgmigrations "alveola/migrations/postgres"
)

// schema — очередь модуля в базе теста. В dev и в кластере таблицы river
// схемы модуля создаёт Go-миграция (migrations/postgres/river.go); здесь —
// тот же код через MigrateRiverSchema.
const schema = "jobs_test"

type env struct {
	db    testkit.PostgresDB
	pool  *pg.Pool
	admin *pgx.Conn
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	require.NoError(t, pgmigrations.MigrateRiverSchema(t.Context(), db.OwnerDSN, schema))
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 20})
	require.NoError(t, err)
	t.Cleanup(closePool)
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	return &env{db: db, pool: pool, admin: admin}
}

func (e *env) client(t *testing.T, cfg Config) *Client {
	t.Helper()
	cfg.Schema = schema
	if cfg.FetchPollInterval == 0 {
		cfg.FetchPollInterval = 100 * time.Millisecond
	}
	c, err := New(e.pool, cfg)
	require.NoError(t, err)
	return c
}

// run запускает клиент до конца теста.
func run(t *testing.T, c *Client) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})
}

// tick — выполнение периодического задания.
type tick struct {
	replica     string
	jobID       int64
	scheduledAt time.Time
}

type tickWorker struct {
	WorkerDefaults[tickArgs]
	replica string
	mu      *sync.Mutex
	ticks   *[]tick
}

func (w *tickWorker) Work(_ context.Context, j *Job[tickArgs]) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	*w.ticks = append(*w.ticks, tick{replica: w.replica, jobID: j.ID, scheduledAt: j.ScheduledAt})
	return nil
}

// Результат задачи: периодическое задание выполняется ровно на одной
// реплике из двух. Две реплики (два клиента одной схемы) с одним и тем же
// периодическим заданием: задание каждого периода выполнено один раз —
// его ставит только лидер, а уникальность в пределах периода отсекает
// повтор при смене лидера.
func TestJobs_PeriodicRunsOnceAcrossReplicas(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var mu sync.Mutex
	var ticks []tick
	const interval = time.Second

	for _, replica := range []string{"replica-1", "replica-2"} {
		c := e.client(t, Config{})
		require.NoError(t, Register(c, &tickWorker{replica: replica, mu: &mu, ticks: &ticks}))
		require.NoError(t, c.Periodic(Every(interval, "test.tick", func() JobArgs { return tickArgs{} })))
		run(t, c)
	}

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(ticks) >= 4
	}, 30*time.Second, 50*time.Millisecond)

	mu.Lock()
	got := slices.Clone(ticks)
	mu.Unlock()
	slices.SortFunc(got, func(a, b tick) int { return a.scheduledAt.Compare(b.scheduledAt) })
	ids := map[int64]bool{}
	for i, tk := range got {
		assert.False(t, ids[tk.jobID], "задание %d выполнено дважды", tk.jobID)
		ids[tk.jobID] = true
		if i > 0 {
			gap := tk.scheduledAt.Sub(got[i-1].scheduledAt)
			assert.GreaterOrEqual(t, gap, interval-100*time.Millisecond,
				"два задания одного периода: %s и %s", got[i-1].scheduledAt, tk.scheduledAt)
		}
	}

	var leaders int
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT count(*) FROM jobs_test.river_leader`).Scan(&leaders))
	assert.Equal(t, 1, leaders, "лидер один")
}

type slowArgs struct {
	N int `json:"n"`
}

func (slowArgs) Kind() string { return "test.slow" }

type slowWorker struct {
	WorkerDefaults[slowArgs]
	release <-chan struct{}
}

func (w *slowWorker) Work(ctx context.Context, _ *Job[slowArgs]) error {
	select {
	case <-w.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type urgentArgs struct{}

func (urgentArgs) Kind() string { return "test.urgent" }

type urgentWorker struct {
	WorkerDefaults[urgentArgs]
	done chan<- struct{}
}

func (w *urgentWorker) Work(context.Context, *Job[urgentArgs]) error {
	w.done <- struct{}{}
	return nil
}

// Две очереди — два пула воркеров: критичное задание выполняется, пока
// все воркеры очереди default заняты долгими заданиями.
func TestJobs_CriticalQueueNotBlockedByDefault(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	release := make(chan struct{})
	urgentDone := make(chan struct{}, 1)
	c := e.client(t, Config{DefaultWorkers: 1, CriticalWorkers: 1})
	require.NoError(t, Register(c, &slowWorker{release: release}))
	require.NoError(t, Register(c, &urgentWorker{done: urgentDone}))
	run(t, c)
	t.Cleanup(func() { close(release) })

	require.NoError(t, e.pool.InPlatformTx(t.Context(), func(tx pgx.Tx) error {
		for n := range 3 {
			if err := c.Enqueue(t.Context(), tx, slowArgs{N: n}, nil); err != nil {
				return err
			}
		}
		return nil
	}))
	// Единственный воркер default занят первым долгим заданием.
	require.Eventually(t, func() bool {
		var running int
		require.NoError(t, e.admin.QueryRow(t.Context(),
			`SELECT count(*) FROM jobs_test.river_job WHERE kind = 'test.slow' AND state = 'running'`).Scan(&running))
		return running == 1
	}, 10*time.Second, 50*time.Millisecond)

	require.NoError(t, e.pool.InPlatformTx(t.Context(), func(tx pgx.Tx) error {
		return c.Enqueue(t.Context(), tx, urgentArgs{}, &InsertOpts{Queue: QueueCritical})
	}))
	select {
	case <-urgentDone:
	case <-time.After(10 * time.Second):
		t.Fatal("критичное задание ждёт за очередью default")
	}
}

type noteArgs struct {
	ID uuid.UUID `json:"id"`
}

func (noteArgs) Kind() string { return "test.note" }

type noteWorker struct {
	WorkerDefaults[noteArgs]
	seen chan<- uuid.UUID
}

func (w *noteWorker) Work(_ context.Context, j *Job[noteArgs]) error {
	w.seen <- j.Args.ID
	return nil
}

// Задание ставится в транзакции доменного изменения: откат транзакции
// отменяет и задание, фиксация — ставит его. Транзакция может быть
// транзакцией организации (InTenantTx).
func TestJobs_EnqueueIsTransactional(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seen := make(chan uuid.UUID, 2)
	c := e.client(t, Config{})
	require.NoError(t, Register(c, &noteWorker{seen: seen}))
	run(t, c)

	tenant := uuid.New()
	rolledBack, committed := uuid.New(), uuid.New()
	errDomain := errors.New("доменная ошибка")
	err := e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		if err := c.Enqueue(t.Context(), tx, noteArgs{ID: rolledBack}, nil); err != nil {
			return err
		}
		return errDomain
	})
	require.ErrorIs(t, err, errDomain)
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		return c.Enqueue(t.Context(), tx, noteArgs{ID: committed}, nil)
	}))

	select {
	case id := <-seen:
		assert.Equal(t, committed, id)
	case <-time.After(10 * time.Second):
		t.Fatal("задание зафиксированной транзакции не выполнено")
	}
	var total int
	require.NoError(t, e.admin.QueryRow(t.Context(),
		`SELECT count(*) FROM jobs_test.river_job WHERE kind = 'test.note'`).Scan(&total))
	assert.Equal(t, 1, total, "задание откаченной транзакции не поставлено")
}

// EnqueueAt откладывает выполнение; регистрация после запуска отвергается.
func TestJobs_EnqueueAtAndRegistrationRules(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.client(t, Config{})
	require.NoError(t, Register(c, &noteWorker{seen: make(chan uuid.UUID, 1)}))
	at := time.Now().Add(time.Hour).UTC()
	require.NoError(t, e.pool.InPlatformTx(t.Context(), func(tx pgx.Tx) error {
		return c.EnqueueAt(t.Context(), tx, noteArgs{ID: uuid.New()}, at)
	}))
	var state string
	var scheduled time.Time
	require.NoError(t, e.admin.QueryRow(t.Context(),
		`SELECT state, scheduled_at FROM jobs_test.river_job WHERE kind = 'test.note'`).Scan(&state, &scheduled))
	assert.Equal(t, "scheduled", state)
	assert.WithinDuration(t, at, scheduled, time.Second)

	run(t, c)
	require.Eventually(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.running
	}, 5*time.Second, 10*time.Millisecond)
	assert.ErrorIs(t, Register(c, &slowWorker{}), ErrStarted)
	assert.ErrorIs(t, c.Periodic(Every(time.Minute, "late", func() JobArgs { return tickArgs{} })), ErrStarted)
}

// NewInsertOnly (R1.5.3, alveola data retry): клиент без исполнителей
// ставит задание типа, которого у него нет, — исполняет его клиент с
// исполнителем; регистрировать исполнителей ему нельзя.
func TestJobs_InsertOnlyClient(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seen := make(chan uuid.UUID, 1)
	c := e.client(t, Config{})
	require.NoError(t, Register(c, &noteWorker{seen: seen}))
	run(t, c)

	insert, err := NewInsertOnly(e.pool, "jobs_test")
	require.NoError(t, err)
	assert.ErrorIs(t, Register(insert, &noteWorker{seen: seen}), ErrInsertOnly)
	id := uuid.New()
	require.NoError(t, e.pool.InTenantTx(t.Context(), uuid.New(), func(tx pgx.Tx) error {
		return insert.Enqueue(t.Context(), tx, noteArgs{ID: id}, nil)
	}))
	select {
	case got := <-seen:
		assert.Equal(t, id, got)
	case <-time.After(10 * time.Second):
		t.Fatal("задание клиента постановки не выполнено")
	}
	_, err = NewInsertOnly(e.pool, "Bad")
	assert.ErrorContains(t, err, "недопустимое имя схемы")
}
