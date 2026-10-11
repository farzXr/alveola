//go:build integration

package repo_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
	"alveola/internal/scheduler/adapter/repo"
	"alveola/internal/scheduler/domain"
)

type env struct {
	pool  *pg.Pool
	admin *pgx.Conn
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 5})
	require.NoError(t, err)
	t.Cleanup(closePool)
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	return &env{pool: pool, admin: admin}
}

// Номер прогона монотонен и общий для всех заданий; последний номер
// считается по области; сводка — последний успех и первый прогон.
func TestRuns_FenceAndSummary(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	runs := repo.NewRuns(e.pool)
	ctx := t.Context()
	t0 := time.Date(2026, 10, 6, 2, 0, 0, 0, time.UTC)

	f1, err := runs.Begin(ctx, "outbox-cleanup", "pod-1", t0)
	require.NoError(t, err)
	require.NoError(t, runs.Finish(ctx, f1, domain.Stats{Items: 3}, t0.Add(time.Minute)))
	f2, err := runs.Begin(ctx, "data-export/r1", "pod-2", t0.Add(time.Hour))
	require.NoError(t, err)
	f3, err := runs.Begin(ctx, "outbox-cleanup", "pod-2", t0.Add(24*time.Hour))
	require.NoError(t, err)
	require.NoError(t, runs.Fail(ctx, f3, "нет прав", t0.Add(24*time.Hour+time.Second)))
	assert.Less(t, f1, f2)
	assert.Less(t, f2, f3)

	latest, err := runs.Latest(ctx, "outbox-cleanup")
	require.NoError(t, err)
	assert.Equal(t, f3, latest)
	latest, err = runs.Latest(ctx, "nothing")
	require.NoError(t, err)
	assert.Zero(t, latest)

	sums, err := runs.Summaries(ctx, []string{"outbox-cleanup", "data-export/r1", "nothing"})
	require.NoError(t, err)
	assert.Equal(t, t0.Add(time.Minute), sums["outbox-cleanup"].LastSuccess.UTC(), "отказ f3 не сдвигает последний успех")
	assert.Equal(t, t0, sums["outbox-cleanup"].FirstStarted.UTC())
	assert.True(t, sums["data-export/r1"].LastSuccess.IsZero(), "прогон без исхода — не успех")
	assert.NotContains(t, sums, "nothing")

	var outcome, cause string
	var items int64
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT outcome, coalesce(error, ''), items FROM scheduler.scheduler_runs WHERE fence = $1`,
		f3).Scan(&outcome, &cause, &items))
	assert.Equal(t, "FAILED", outcome)
	assert.Equal(t, "нет прав", cause)
	// Повторная отметка исхода завершённого прогона ничего не меняет.
	require.NoError(t, runs.Finish(ctx, f3, domain.Stats{Items: 9}, t0.Add(48*time.Hour)))
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT outcome, items FROM scheduler.scheduler_runs WHERE fence = $1`,
		f3).Scan(&outcome, &items))
	assert.Equal(t, "FAILED", outcome)
	assert.Zero(t, items)
}

// Очистка (И-12): удаляются опубликованные раньше горизонта записи ВСЕХ
// организаций; неопубликованные и опубликованные позже — остаются;
// пакет ограничен.
func TestOutboxPurger_DeletesOnlyOldPublished(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	now := time.Now().UTC()
	horizon := now.Add(-7 * 24 * time.Hour)
	type row struct {
		id        uuid.UUID
		published *time.Time
		gone      bool
	}
	old, fresh := horizon.Add(-time.Hour), horizon.Add(time.Hour)
	tenants := []uuid.UUID{uuid.New(), uuid.New()}
	var rows []row
	for _, tenant := range tenants {
		for _, r := range []row{{published: &old, gone: true}, {published: &old, gone: true}, {published: &fresh}, {published: nil}} {
			r.id = uuid.Must(uuid.NewV7())
			_, err := e.admin.Exec(ctx, `
				INSERT INTO tenants.outbox (id, tenant_id, relation_key, kind, topic, event_type, payload, created_at, published_at)
				VALUES ($1, $2, $3, 'DOMAIN_EVENT', 't', 'e', '{"email":"x@example.test"}', $4, $5)`,
				r.id, tenant, tenant.String(), horizon.Add(-48*time.Hour), r.published)
			require.NoError(t, err)
			rows = append(rows, r)
		}
	}

	p := repo.NewOutboxPurger(e.pool)
	n, err := p.DeletePublished(ctx, outbox.Table("tenants"), horizon, 3)
	require.NoError(t, err)
	assert.Equal(t, int64(3), n, "пакет ограничен")
	n, err = p.DeletePublished(ctx, outbox.Table("tenants"), horizon, 3)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "остаток старых опубликованных")
	n, err = p.DeletePublished(ctx, outbox.Table("tenants"), horizon, 3)
	require.NoError(t, err)
	assert.Zero(t, n)

	for _, r := range rows {
		var exists bool
		require.NoError(t, e.admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenants.outbox WHERE id = $1)`, r.id).Scan(&exists))
		assert.Equal(t, !r.gone, exists, "запись %s (опубликована %v)", r.id, r.published)
	}
	// Все исходящие таблицы модулей доступны роли очистки.
	for _, table := range []outbox.Table{"devices", "rules", "ingestion", "runtime"} {
		_, err := p.DeletePublished(ctx, table, horizon, 10)
		require.NoError(t, err, "%s", table)
	}
}
