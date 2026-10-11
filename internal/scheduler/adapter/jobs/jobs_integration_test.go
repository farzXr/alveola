//go:build integration

package jobs_test

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
	schedulerjobs "alveola/internal/scheduler/adapter/jobs"
	"alveola/internal/scheduler/adapter/repo"
	"alveola/internal/scheduler/app/cleanup"
	"alveola/internal/scheduler/app/lease"
	"alveola/internal/scheduler/app/schedule"
	"alveola/internal/scheduler/domain"
)

type env struct {
	pool  *pg.Pool
	admin *pgx.Conn
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 20})
	require.NoError(t, err)
	t.Cleanup(closePool)
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	return &env{pool: pool, admin: admin}
}

// client — клиент очереди схемы scheduler (таблицы — Go-миграция
// 1050102_scheduler_river.go в шаблоне базы теста).
func (e *env) client(t *testing.T) *jobs.Client {
	t.Helper()
	c, err := jobs.New(e.pool, jobs.Config{Schema: "scheduler", FetchPollInterval: 100 * time.Millisecond,
		Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	return c
}

func run(t *testing.T, c *jobs.Client) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})
}

type tickArgs struct{}

func (tickArgs) Kind() string { return "test.scheduler_tick" }

// tickWorker — прогон под ограждением, длящийся заметное время: два
// одновременных прогона одного задания пересеклись бы по времени.
type tickWorker struct {
	jobs.WorkerDefaults[tickArgs]
	guard   *lease.Guard
	replica string
	mu      *sync.Mutex
	by      map[string]int
}

func (w *tickWorker) Work(ctx context.Context, _ *jobs.Job[tickArgs]) error {
	return w.guard.WithFence(ctx, lease.Job{Name: "tick"}, func(context.Context, lease.Fence) (domain.Stats, error) {
		time.Sleep(100 * time.Millisecond)
		w.mu.Lock()
		w.by[w.replica]++
		w.mu.Unlock()
		return domain.Stats{Items: 1}, nil
	})
}

// Результат задачи: задание выполняется на единственном экземпляре. Две
// реплики планировщика (два клиента схемы scheduler) с одним перечнем
// периодических заданий: прогоны задания не пересекаются по времени и
// идут с периодом расписания — задание каждого периода ставит только
// лидер river, а выполняет одна реплика.
func TestScheduler_PeriodicJobRunsOnSingleInstance(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	runs := repo.NewRuns(e.pool)
	var mu sync.Mutex
	by := map[string]int{}
	const period = time.Second

	for _, replica := range []string{"replica-1", "replica-2"} {
		c := e.client(t)
		defs := &schedule.Registry{}
		defs.Register(schedule.Definition{Name: "tick", Schedule: domain.Every(period),
			Args: func() jobs.JobArgs { return tickArgs{} }})
		guard := lease.New(runs, replica, clock.System{}, nil)
		require.NoError(t, jobs.Register(c, &tickWorker{guard: guard, replica: replica, mu: &mu, by: by}))
		require.NoError(t, defs.Install(c))
		run(t, c)
	}

	require.Eventually(t, func() bool {
		var n int
		require.NoError(t, e.admin.QueryRow(t.Context(),
			`SELECT count(*) FROM scheduler.scheduler_runs WHERE job_key = 'tick' AND outcome = 'SUCCEEDED'`).Scan(&n))
		return n >= 4
	}, 30*time.Second, 100*time.Millisecond)

	rows, err := e.admin.Query(t.Context(), `
		SELECT started_at, finished_at FROM scheduler.scheduler_runs
		WHERE job_key = 'tick' AND finished_at IS NOT NULL ORDER BY fence`)
	require.NoError(t, err)
	type span struct{ Start, End time.Time }
	spans, err := pgx.CollectRows(rows, pgx.RowToStructByPos[span])
	require.NoError(t, err)
	for i := 1; i < len(spans); i++ {
		assert.False(t, spans[i].Start.Before(spans[i-1].End), "прогоны %d и %d пересекаются", i-1, i)
		assert.GreaterOrEqual(t, spans[i].Start.Sub(spans[i-1].Start), period-200*time.Millisecond,
			"два прогона одного периода")
	}
	var leaders int
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT count(*) FROM scheduler.river_leader`).Scan(&leaders))
	assert.Equal(t, 1, leaders, "лидер один")
}

// Задание очистки outbox — прогон под ограждением с записью в таблицу
// прогонов: опубликованная неделю назад запись удалена, неопубликованная
// осталась.
func TestOutboxCleanup_Job(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	tenant := uuid.New()
	oldID, pendingID := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	for id, published := range map[uuid.UUID]*time.Time{oldID: new(time.Now().Add(-8 * 24 * time.Hour)), pendingID: nil} {
		_, err := e.admin.Exec(ctx, `
			INSERT INTO rules.outbox (id, tenant_id, relation_key, kind, topic, event_type, payload, created_at, published_at)
			VALUES ($1, $2, $3, 'DOMAIN_EVENT', 't', 'e', '{}', now() - interval '9 days', $4)`,
			id, tenant, tenant.String(), published)
		require.NoError(t, err)
	}

	runs := repo.NewRuns(e.pool)
	c := e.client(t)
	defs := schedulerjobs.Definitions()
	require.NoError(t, schedulerjobs.Register(c, defs, schedulerjobs.Deps{
		Guard:   lease.New(runs, "pod-1", clock.System{}, nil),
		Cleanup: cleanup.New(repo.NewOutboxPurger(e.pool), nil, clock.System{}),
		Logger:  slog.New(slog.DiscardHandler),
	}))
	require.NoError(t, e.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		return c.Enqueue(ctx, tx, schedulerjobs.OutboxCleanupArgs{}, nil)
	}))
	run(t, c)

	require.Eventually(t, func() bool {
		var n int
		require.NoError(t, e.admin.QueryRow(ctx, `
			SELECT count(*) FROM scheduler.scheduler_runs WHERE job_key = $1 AND outcome = 'SUCCEEDED' AND items >= 1`,
			schedulerjobs.JobOutboxCleanup).Scan(&n))
		return n == 1
	}, 30*time.Second, 100*time.Millisecond)

	var left []uuid.UUID
	rows, err := e.admin.Query(ctx, `SELECT id FROM rules.outbox WHERE tenant_id = $1`, tenant)
	require.NoError(t, err)
	left, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{pendingID}, left)
}
