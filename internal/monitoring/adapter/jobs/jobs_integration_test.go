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
	"alveola/internal/platform/apperr"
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

// stateChanged — события AlertStateChanged тревоги в rules.outbox.
func (e *env) stateChanged(t *testing.T, alertID uuid.UUID) []port.AlertStateChangedEvent {
	t.Helper()
	rows, err := e.admin.Query(t.Context(), `
		SELECT payload FROM rules.outbox WHERE relation_key = $1 AND event_type = $2 ORDER BY id`,
		alertID.String(), port.EventTypeAlertStateChanged)
	require.NoError(t, err)
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	require.NoError(t, err)
	out := make([]port.AlertStateChangedEvent, 0, len(payloads))
	for _, p := range payloads {
		var ev port.AlertStateChangedEvent
		require.NoError(t, json.Unmarshal(p, &ev))
		out = append(out, ev)
	}
	return out
}

// US-602, TC-FR29-01 (уровень модуля): «Given тревога активна, When
// Operator нажимает «Подтвердить», Then тревога помечена acknowledged,
// событие доходит до Notifications и запланированные напоминания по ней
// отменяются». В одной транзакции: состояние и подтвердивший, отмена
// задания river, AlertStateChanged (ACKNOWLEDGED, актор USER) с бо́льшим
// seq. Повторное подтверждение — та же тревога без нового события;
// закрытая — 409; чужая организация — 404.
func TestAcknowledge_US602_CancelsRemindersAndPublishes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	alertID := e.breach(t, 5*time.Minute)
	user := uuid.New()
	e.clock.Advance(time.Minute)

	resp, err := e.svc.AcknowledgeAlert(t.Context(), port.AcknowledgeAlertRequest{AlertID: alertID, TenantID: e.tenant,
		AcknowledgedByUserID: user})
	require.NoError(t, err)
	a := resp.Alert
	assert.Equal(t, port.AlertStateAcknowledged, a.State)
	assert.Equal(t, user, a.AcknowledgedBy)
	assert.Equal(t, e.clock.Now(), a.AcknowledgedAt)
	js := e.jobs(t, alertID)
	require.Len(t, js, 1)
	assert.Equal(t, "cancelled", js[0].state, "запланированное напоминание отменено")

	events := e.stateChanged(t, alertID)
	require.Len(t, events, 1)
	assert.Equal(t, "ACKNOWLEDGED", events[0].Payload.State)
	assert.Equal(t, "USER", events[0].Payload.ActorType)
	require.NotNil(t, events[0].Payload.ActorID)
	assert.Equal(t, user, *events[0].Payload.ActorID)
	assert.Nil(t, events[0].Payload.Resolution)
	_, seqs := e.triggered(t, alertID)
	assert.Greater(t, events[0].Seq, seqs[0])
	assert.Equal(t, a.Seq, events[0].Seq)

	again, err := e.svc.AcknowledgeAlert(t.Context(), port.AcknowledgeAlertRequest{AlertID: alertID, TenantID: e.tenant,
		AcknowledgedByUserID: uuid.New()})
	require.NoError(t, err, "повторное подтверждение идемпотентно")
	assert.Equal(t, user, again.Alert.AcknowledgedBy, "подтвердивший не перезаписан")
	assert.Len(t, e.stateChanged(t, alertID), 1, "нового события нет")

	_, err = e.svc.AcknowledgeAlert(t.Context(), port.AcknowledgeAlertRequest{AlertID: alertID, TenantID: uuid.New(),
		AcknowledgedByUserID: user})
	assert.True(t, apperr.Is(err, apperr.NotFound), "тревога чужой организации")

	_, err = e.admin.Exec(t.Context(), `
		UPDATE rules.alerts SET state = 'RESOLVED', resolution = 'MANUAL', resolved_at = now() WHERE alert_id = $1`, alertID)
	require.NoError(t, err)
	_, err = e.svc.AcknowledgeAlert(t.Context(), port.AcknowledgeAlertRequest{AlertID: alertID, TenantID: e.tenant,
		AcknowledgedByUserID: user})
	assert.True(t, apperr.Is(err, apperr.Conflict), "закрытая тревога")
	assert.Contains(t, apperr.DetailOf(err), "уже закрыта")
}

// TC-FR29-02: подтверждение одновременно с выполнением задания
// напоминания не даёт напоминания после подтверждения. Кто бы ни взял
// блокировку строки тревоги первым, событие напоминания (если оно есть)
// имеет seq меньше, чем событие подтверждения, а следующего задания нет.
func TestAcknowledge_TC_FR29_02_ConcurrentWithReminder(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	alertID := e.breach(t, 5*time.Minute)
	e.due(t, alertID)
	_, err := e.svc.AcknowledgeAlert(t.Context(), port.AcknowledgeAlertRequest{AlertID: alertID, TenantID: e.tenant,
		AcknowledgedByUserID: uuid.New()})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		for _, j := range e.jobs(t, alertID) {
			if j.state == "scheduled" || j.state == "available" || j.state == "running" {
				return false
			}
		}
		return true
	}, 20*time.Second, 100*time.Millisecond, "заданий в ожидании нет")
	ack := e.stateChanged(t, alertID)
	require.Len(t, ack, 1)
	indexes, seqs := e.triggered(t, alertID)
	for i, seq := range seqs {
		assert.Less(t, seq, ack[0].Seq, "напоминание %d — до подтверждения", indexes[i])
	}
}

// R0.7.6: закрытие тревоги подтверждённым возвратом отменяет
// запланированное напоминание в той же транзакции (10c/11,
// cancelSemantics: «Закрытие → отмена»). Выдержка 0: возврат за
// гистерезис (умолчание — 950) подтверждается вторым показанием.
func TestRecovery_CancelsReminders(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	alertID := e.breach(t, 5*time.Minute)
	for i := range 2 {
		e.clock.Advance(30 * time.Second)
		_, err := e.svc.Evaluate(t.Context(), alerts.Reading{TenantID: e.tenant, DeviceID: e.device,
			ObservedAt: e.clock.Now(), Values: map[domain.Metric]float64{domain.MetricCO2PPM: 900}})
		require.NoError(t, err, "показание %d", i)
	}
	var state, resolution string
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT state, resolution FROM rules.alerts WHERE alert_id = $1`,
		alertID).Scan(&state, &resolution))
	assert.Equal(t, "RESOLVED", state)
	assert.Equal(t, "RECOVERY_CONFIRMED", resolution)
	js := e.jobs(t, alertID)
	require.Len(t, js, 1)
	assert.Equal(t, "cancelled", js[0].state)
	events := e.stateChanged(t, alertID)
	require.Len(t, events, 1)
	assert.Equal(t, "SYSTEM", events[0].Payload.ActorType)
}

// R0.7.7: тревога о потере связи напоминает с периодом по умолчанию
// организации — 60 минут (правила, откуда брать период, у неё нет;
// 10c/06, offlineRepeatRule); напоминание идёт и при замолчавшем
// устройстве — по времени, а не по показаниям.
func TestRepeat_OfflineAlertRemindsHourly(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	start := e.clock.Now()
	a, created, err := e.svc.OnDeviceOffline(t.Context(), e.tenant, e.device, uuid.Nil, start)
	require.NoError(t, err)
	require.True(t, created)
	assert.Equal(t, []job{{state: "scheduled", scheduled: start.Add(time.Hour), expected: 0, queue: jobs.QueueCritical}},
		e.jobs(t, a.ID))
	e.clock.Advance(time.Hour)
	e.due(t, a.ID)
	require.Eventually(t, func() bool {
		idx, _ := e.triggered(t, a.ID)
		return len(idx) == 2
	}, 20*time.Second, 100*time.Millisecond)
	js := e.jobs(t, a.ID)
	require.Len(t, js, 2)
	assert.Equal(t, start.Add(2*time.Hour), js[1].scheduled, "следующее — через час от напоминания")
}
