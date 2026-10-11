//go:build integration

package jobs_test

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	monitoringjobs "alveola/internal/monitoring/adapter/jobs"
	"alveola/internal/monitoring/adapter/repo"
	"alveola/internal/monitoring/app/alerts"
	"alveola/internal/monitoring/app/repeat"
	"alveola/internal/monitoring/domain"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// env — жизненный цикл тревог с настоящей очередью river схемы rules
// (таблицы — Go-миграция 0030502_rules_river.go в шаблоне базы).
// События пишутся в rules.outbox и читаются оттуда. Часы поддельные:
// время постановки напоминания — от них; «наступление» напоминания тест
// задаёт переносом scheduled_at задания на текущий момент базы, как
// сделал бы ход времени.
type env struct {
	pool   *pg.Pool
	admin  *pgx.Conn
	clock  *clock.Fake
	svc    *alerts.Service
	tenant uuid.UUID
	device uuid.UUID
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := t.Context()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(ctx, config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 16})
	require.NoError(t, err)
	t.Cleanup(closePool)
	admin, err := pgx.Connect(ctx, db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })

	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	q, err := jobs.New(pool, jobs.Config{Schema: "rules", FetchPollInterval: 100 * time.Millisecond})
	require.NoError(t, err)
	events, err := inproc.OutboxPublisher(outbox.Table("rules"), clk)
	require.NoError(t, err)
	r := repo.New()
	svc := alerts.New(alerts.Deps{Pool: pool, Rules: r, States: r, Alerts: r, Events: events,
		Reminders: repeat.New(q, clk), Clock: clk})
	require.NoError(t, monitoringjobs.Register(q, svc))
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); assert.NoError(t, q.Run(runCtx)) }()
	t.Cleanup(func() { cancel(); <-done })
	return &env{pool: pool, admin: admin, clock: clk, svc: svc, tenant: uuid.New(), device: uuid.New()}
}

// breach — правило «CO₂ > 1000» с периодом напоминания repeat и
// срабатыванием на первом показании и показание выше порога: тревога и
// первое задание напоминания.
func (e *env) breach(t *testing.T, repeatEvery time.Duration) uuid.UUID {
	t.Helper()
	now := e.clock.Now()
	rule := domain.Rule{ID: uuid.Must(uuid.NewV7()), TenantID: e.tenant, Scope: domain.ScopeDevice, DeviceID: e.device,
		Metric: domain.MetricCO2PPM, Operator: domain.OperatorGT, Value: 1000, RepeatInterval: repeatEvery,
		Severity: domain.SeverityWarning, Enabled: true, CreatedAt: now, UpdatedAt: now}
	require.NoError(t, e.pool.InTenantTx(t.Context(), e.tenant, func(tx pgx.Tx) error {
		return repo.New().InsertRule(t.Context(), tx, rule)
	}))
	created, err := e.svc.Evaluate(t.Context(), alerts.Reading{TenantID: e.tenant, DeviceID: e.device, ObservedAt: now,
		Values: map[domain.Metric]float64{domain.MetricCO2PPM: 1200}})
	require.NoError(t, err)
	require.Len(t, created, 1)
	return created[0].ID
}

// job — задание напоминания по тревоге: состояние, момент выполнения,
// ожидаемый номер повтора.
type job struct {
	state     string
	scheduled time.Time
	expected  int32
	queue     string
}

func (e *env) jobs(t *testing.T, alertID uuid.UUID) []job {
	t.Helper()
	rows, err := e.admin.Query(t.Context(), `
		SELECT state::text, scheduled_at, (args->>'expected_repeat_index')::int, queue FROM rules.river_job
		WHERE kind = $1 AND args->>'alert_id' = $2 ORDER BY id`, repeat.Kind, alertID.String())
	require.NoError(t, err)
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (job, error) {
		var j job
		err := r.Scan(&j.state, &j.scheduled, &j.expected, &j.queue)
		j.scheduled = j.scheduled.UTC()
		return j, err
	})
	require.NoError(t, err)
	return out
}

// due переносит запланированное напоминание на «сейчас» — ход времени до
// периода напоминания.
func (e *env) due(t *testing.T, alertID uuid.UUID) {
	t.Helper()
	tag, err := e.admin.Exec(t.Context(), `
		UPDATE rules.river_job SET scheduled_at = now() WHERE kind = $1 AND args->>'alert_id' = $2 AND state = 'scheduled'`,
		repeat.Kind, alertID.String())
	require.NoError(t, err)
	require.Equal(t, int64(1), tag.RowsAffected(), "запланировано ровно одно напоминание")
}

// triggered — номера повтора событий AlertTriggered тревоги в rules.outbox
// по порядку и их seq.
func (e *env) triggered(t *testing.T, alertID uuid.UUID) (indexes []int32, seqs []int64) {
	t.Helper()
	rows, err := e.admin.Query(t.Context(), `
		SELECT payload FROM rules.outbox WHERE relation_key = $1 AND event_type = $2 ORDER BY id`,
		alertID.String(), port.EventTypeAlertTriggered)
	require.NoError(t, err)
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	require.NoError(t, err)
	for _, p := range payloads {
		var ev port.AlertTriggeredEvent
		require.NoError(t, json.Unmarshal(p, &ev))
		indexes, seqs = append(indexes, ev.Payload.RepeatIndex), append(seqs, ev.Seq)
	}
	return indexes, seqs
}

// US-503 (вторая часть), Р-3: напоминания по неподтверждённой тревоге —
// не чаще repeat_interval. Первое запланировано при срабатывании через
// период правила (очередь critical); выполненное — AlertTriggered с
// repeat_index 1, 2, … и растущим seq, задание завершено, следующее —
// снова через период от момента напоминания.
func TestRepeat_US503_RemindersNotMoreOftenThanInterval(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	start := e.clock.Now()
	alertID := e.breach(t, 5*time.Minute)
	assert.Equal(t, []job{{state: "scheduled", scheduled: start.Add(5 * time.Minute), expected: 0, queue: jobs.QueueCritical}},
		e.jobs(t, alertID), "первое напоминание — через период правила")

	for i := int32(1); i <= 2; i++ {
		e.clock.Advance(5 * time.Minute)
		e.due(t, alertID)
		require.Eventually(t, func() bool {
			idx, _ := e.triggered(t, alertID)
			return len(idx) == int(i)+1
		}, 20*time.Second, 100*time.Millisecond, "напоминание %d", i)
		js := e.jobs(t, alertID)
		require.Len(t, js, int(i)+1)
		assert.Equal(t, "completed", js[i-1].state, "выполненное задание завершено в транзакции напоминания")
		assert.Equal(t, job{state: "scheduled", scheduled: e.clock.Now().Add(5 * time.Minute), expected: i,
			queue: jobs.QueueCritical}, js[i], "следующее — через период от напоминания")
	}
	indexes, seqs := e.triggered(t, alertID)
	assert.Equal(t, []int32{0, 1, 2}, indexes)
	assert.Less(t, seqs[0], seqs[1])
	assert.Less(t, seqs[1], seqs[2])
	var repeatIndex int32
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT repeat_index FROM rules.alerts WHERE alert_id = $1`, alertID).
		Scan(&repeatIndex))
	assert.Equal(t, int32(2), repeatIndex)
}

// Период 0 — напоминания отключены (10c/11, intervalRule): задание не
// ставится вовсе.
func TestRepeat_ZeroIntervalSchedulesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	alertID := e.breach(t, 0)
	assert.Empty(t, e.jobs(t, alertID))
}

// Задание по тревоге не в FIRING (подтверждённой или закрытой) и
// устаревшее задание (номер повтора ушёл вперёд) завершаются без
// напоминания (10c/11, workFlow, шаги 2–3): проверка — под блокировкой
// строки тревоги, в транзакции напоминания.
func TestRepeat_SkipsNotFiringAndStale(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	alertID := e.breach(t, 5*time.Minute)
	_, err := e.admin.Exec(t.Context(), `
		UPDATE rules.alerts SET state = 'ACKNOWLEDGED', acknowledged_at = now(), acknowledged_by_user_id = $2
		WHERE alert_id = $1`, alertID, uuid.New())
	require.NoError(t, err)
	e.due(t, alertID)
	require.Eventually(t, func() bool {
		js := e.jobs(t, alertID)
		return len(js) == 1 && js[0].state == "completed"
	}, 20*time.Second, 100*time.Millisecond, "задание завершено")
	indexes, _ := e.triggered(t, alertID)
	assert.Equal(t, []int32{0}, indexes, "напоминания по подтверждённой тревоге нет")

	e.device = uuid.New()
	stale := e.breach(t, 5*time.Minute)
	_, err = e.admin.Exec(t.Context(), `UPDATE rules.alerts SET repeat_index = 3 WHERE alert_id = $1`, stale)
	require.NoError(t, err)
	e.due(t, stale)
	require.Eventually(t, func() bool {
		js := e.jobs(t, stale)
		return len(js) == 1 && js[0].state == "completed"
	}, 20*time.Second, 100*time.Millisecond)
	indexes, _ = e.triggered(t, stale)
	assert.Equal(t, []int32{0}, indexes, "устаревшее задание не напоминает")
}
