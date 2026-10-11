//go:build integration

package jobs_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	notificationjobs "alveola/internal/notification/adapter/jobs"
	"alveola/internal/notification/adapter/repo"
	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/app/recipients"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// sender — канал доставки теста: каждая отправка длится delay и
// записывается по порядку; fail — сколько первых попыток по тревоге
// отказывают и как.
type sender struct {
	delay time.Duration
	mu    sync.Mutex
	sent  []domain.AlertRef
	tries map[uuid.UUID]int
	fail  map[uuid.UUID]failure
}

type failure struct {
	times     int
	permanent bool
}

func newSender(delay time.Duration) *sender {
	return &sender{delay: delay, tries: map[uuid.UUID]int{}, fail: map[uuid.UUID]failure{}}
}

func (s *sender) Send(ctx context.Context, t delivery.Task) (delivery.Receipt, error) {
	select {
	case <-time.After(s.delay):
	case <-ctx.Done():
		return delivery.Receipt{}, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tries[t.Alert.AlertID]++
	if f, ok := s.fail[t.Alert.AlertID]; ok && s.tries[t.Alert.AlertID] <= f.times {
		code := "SMTP 451"
		if f.permanent {
			code = "SMTP 550"
		}
		return delivery.Receipt{}, &delivery.SendError{Reason: code, Permanent: f.permanent, Err: errors.New("релей отказал")}
	}
	s.sent = append(s.sent, t.Alert)
	return delivery.Receipt{ProviderMessageID: "<" + t.DeliveryID.String() + "@test>"}, nil
}

func (s *sender) order() []domain.AlertRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.AlertRef(nil), s.sent...)
}

func (s *sender) attempts(id uuid.UUID) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tries[id]
}

type env struct {
	pool   *pg.Pool
	q      *jobs.Client
	svc    *delivery.Service
	send   *sender
	tenant uuid.UUID
	run    func()
}

// newEnv — очередь river схемы notifications (таблицы — Go-миграция
// 0080201 в шаблоне базы) с одним исполнителем на очередь: так очередь
// default «занята», и порядок выборки виден. Лестница повторов — 50 и
// 100 мс вместо 1 и 5 с.
func newEnv(t *testing.T, delay time.Duration, meter ...metric.MeterProvider) *env {
	t.Helper()
	var mp metric.MeterProvider = noop.NewMeterProvider()
	if len(meter) > 0 {
		mp = meter[0] // показатели исполнителя проверяет TestQueue_AttemptsMetric (R1.7.3)
	}
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 16})
	require.NoError(t, err)
	t.Cleanup(closePool)
	q, err := jobs.New(pool, jobs.Config{Schema: "notifications", CriticalWorkers: 1, DefaultWorkers: 1,
		FetchPollInterval: 100 * time.Millisecond})
	require.NoError(t, err)
	send := newSender(delay)
	clk := clock.System{}
	// Адресат — единственный участник организации с каналом EMAIL
	// (R0.8.3): по заданию на тревогу.
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, pgkeys.New(pool))
	require.NoError(t, err)
	mac, err := crypto.NewMAC(testkit.TestHMACKey)
	require.NoError(t, err)
	ch := channels.New(channels.Deps{Pool: pool, Repo: repo.NewChannels(), Keys: keys, MAC: mac, Clock: clk})
	members := tenantmocks.NewTenant(t)
	members.EXPECT().ListMembers(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.ListMembersRequest) (tenantport.ListMembersResponse, error) {
			return tenantport.ListMembersResponse{Members: []tenantport.MembershipInfo{{TenantID: req.TenantID,
				UserID: uuid.NewSHA1(req.TenantID, []byte("ops")), Email: "ops@example.test",
				Role: tenantport.RoleViewer, Status: tenantport.MemberStatusActive}}}, nil
		}).Maybe()
	svc := delivery.New(delivery.Deps{Pool: pool, Deliveries: repo.New(), Queue: q,
		Recipients: selector(t, members, ch), Addresses: ch,
		Senders: map[domain.Channel]delivery.Sender{domain.ChannelEmail: send},
		Clock:   clk, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, notificationjobs.Register(q, svc, notificationjobs.Options{
		Ladder: []time.Duration{50 * time.Millisecond, 100 * time.Millisecond}, Clock: clk, Meter: mp}))
	e := &env{pool: pool, q: q, svc: svc, send: send, tenant: uuid.New()}
	var once sync.Once
	e.run = func() {
		once.Do(func() {
			runCtx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); assert.NoError(t, q.Run(runCtx)) }()
			t.Cleanup(func() { cancel(); <-done })
		})
	}
	return e
}

func (e *env) alert(sev domain.Severity) domain.AlertRef {
	return domain.AlertRef{AlertID: uuid.New(), TenantID: e.tenant, DeviceID: uuid.New(),
		Kind: domain.AlertKindThresholdBreach, Severity: sev, Metric: domain.MetricCO2PPM, Value: 1500,
		Threshold: 1000, TriggeredAt: time.Now().UTC()}
}

func (e *env) dispatch(t *testing.T, sev domain.Severity) domain.AlertRef {
	t.Helper()
	a := e.alert(sev)
	require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	return a
}

type row struct {
	status, reason string
	attempt        int32
}

func (e *env) row(t *testing.T, alertID uuid.UUID) row {
	t.Helper()
	var r row
	require.NoError(t, e.pool.InTenantTx(t.Context(), e.tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT status, coalesce(failure_reason, ''), attempt
			FROM notifications.notification_deliveries WHERE alert_id = $1`, alertID).Scan(&r.status, &r.reason, &r.attempt)
	}))
	return r
}

// Результат R0.8.2 (16-roadmap-backlog.md, раздел 2.1; US-607 — задел):
// критическое оповещение обгоняет очередь некритических. Исполнитель
// очереди default занят скоплением предупреждений; критическая тревога,
// пришедшая следом, доставляется своим пулом (очередь critical, решение
// Р-12) почти сразу, а не после всего скопления.
func TestQueue_CriticalOvertakesNonCritical(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 100*time.Millisecond)
	e.run()
	var backlog []domain.AlertRef
	for range 20 {
		backlog = append(backlog, e.dispatch(t, domain.SeverityWarning))
	}
	require.Eventually(t, func() bool { return len(e.send.order()) >= 1 }, 10*time.Second, 10*time.Millisecond,
		"очередь default начала разбор")

	start := time.Now()
	critical := e.dispatch(t, domain.SeverityCritical)
	require.Eventually(t, func() bool { return e.row(t, critical.AlertID).status == "SENT" }, 10*time.Second,
		10*time.Millisecond)
	took := time.Since(start)

	sent := e.send.order()
	pos := -1
	for i, a := range sent {
		if a.AlertID == critical.AlertID {
			pos = i
		}
	}
	require.GreaterOrEqual(t, pos, 0)
	// Запас на перегруженную машину CI: критическое — в первой трети
	// очереди и быстрее 1,5 с при скоплении в 2 с (20 × 100 мс).
	assert.Less(t, pos, 7, "критическое — среди первых, а не после %d предупреждений", len(backlog))
	assert.Less(t, took, 1500*time.Millisecond, "критическое не ждёт разбора скопления (20 × 100 мс)")
	require.Eventually(t, func() bool { return len(e.send.order()) == len(backlog)+1 }, 15*time.Second,
		20*time.Millisecond, "скопление разобрано полностью")
}

// Приоритет сортировкой внутри очереди: river выбирает задания по
// priority, затем по времени — предупреждения, поставленные позже
// информационных, доставляются раньше них.
func TestQueue_PrioritySortWithinQueue(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 20*time.Millisecond)
	var infos, warnings []uuid.UUID
	for range 4 {
		infos = append(infos, e.dispatch(t, domain.SeverityInfo).AlertID)
	}
	for range 3 {
		warnings = append(warnings, e.dispatch(t, domain.SeverityWarning).AlertID)
	}
	e.run()
	require.Eventually(t, func() bool { return len(e.send.order()) == 7 }, 10*time.Second, 10*time.Millisecond)
	var got []uuid.UUID
	for _, a := range e.send.order() {
		got = append(got, a.AlertID)
	}
	assert.ElementsMatch(t, warnings, got[:3], "сначала — предупреждения")
	assert.Equal(t, infos, got[3:], "затем — информационные в порядке постановки")
}

// Повтор с отсрочкой (10d/11): транзиентный отказ релея — запись остаётся
// QUEUED с причиной без адреса, задание повторяется по лестнице; третья
// попытка проходит — та же запись SENT с attempt = 3 и без причины.
func TestQueue_RetryWithBackoff(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 0)
	a := e.alert(domain.SeverityWarning)
	e.send.fail[a.AlertID] = failure{times: 2}
	require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	assert.Equal(t, row{"QUEUED", "", 0}, e.row(t, a.AlertID), "запись и задание — одной транзакцией")
	e.run()
	require.Eventually(t, func() bool { return e.row(t, a.AlertID).status == "SENT" }, 10*time.Second, 20*time.Millisecond)
	assert.Equal(t, row{"SENT", "", 3}, e.row(t, a.AlertID))
	assert.Equal(t, 3, e.send.attempts(a.AlertID))
}

// Исчерпанные попытки (10d/11, terminalFailure): у критической тревоги —
// три попытки (бюджет доставки), затем FAILED с причиной; задание больше
// не повторяется. Окончательный отказ (5xx) — FAILED с первой попытки.
func TestQueue_ExhaustedAndPermanent(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 0)
	exhausted := e.alert(domain.SeverityCritical)
	e.send.fail[exhausted.AlertID] = failure{times: 100}
	permanent := e.alert(domain.SeverityWarning)
	e.send.fail[permanent.AlertID] = failure{times: 100, permanent: true}
	for _, a := range []domain.AlertRef{exhausted, permanent} {
		require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	}
	e.run()
	require.Eventually(t, func() bool {
		return e.row(t, exhausted.AlertID).status == "FAILED" && e.row(t, permanent.AlertID).status == "FAILED"
	}, 10*time.Second, 20*time.Millisecond)
	assert.Equal(t, row{"FAILED", "SMTP 451", 3}, e.row(t, exhausted.AlertID))
	assert.Equal(t, row{"FAILED", "SMTP 550", 1}, e.row(t, permanent.AlertID))
	time.Sleep(300 * time.Millisecond)
	assert.Equal(t, 3, e.send.attempts(exhausted.AlertID), "после исчерпания попыток повторов нет")
	assert.Equal(t, 1, e.send.attempts(permanent.AlertID))
}

// Идемпотентность постановки (10d/01, DispatchKey): повторная доставка
// события той же тревоги второго задания и второго письма не даёт;
// напоминание (repeat_index = 1) — законное второе.
func TestQueue_DispatchIdempotent(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 0)
	a := e.alert(domain.SeverityWarning)
	require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	reminder := a
	reminder.RepeatIndex, reminder.Seq = 1, a.Seq+1
	require.NoError(t, e.svc.DispatchAlert(t.Context(), reminder))
	e.run()
	require.Eventually(t, func() bool { return len(e.send.order()) == 2 }, 10*time.Second, 20*time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	assert.Len(t, e.send.order(), 2)
	var jobsCount int
	require.NoError(t, e.pool.InTenantTx(t.Context(), e.tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT count(*) FROM notifications.river_job WHERE args ->> 'alert_id' = $1`,
			a.AlertID.String()).Scan(&jobsCount)
	}))
	assert.Equal(t, 2, jobsCount, "задание на первичное оповещение и на напоминание")
}

// US-602 (Notifications), FR-29: тревога подтверждена, пока её
// оповещение ждёт повтора после отказа релея, — задание доставки
// отменено (river: cancelled), запись журнала SUPPRESSED с причиной
// ALERT_ACKNOWLEDGED; писем по подтверждённой тревоге больше нет.
func TestQueue_AcknowledgeCancelsPendingDelivery(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 0)
	a := e.alert(domain.SeverityWarning)
	a.Seq = 1
	e.send.fail[a.AlertID] = failure{times: 100}
	require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	e.run()
	require.Eventually(t, func() bool { return e.send.attempts(a.AlertID) >= 1 }, 10*time.Second, 10*time.Millisecond,
		"первая попытка отказала, задание ждёт повтора")

	require.NoError(t, e.svc.CancelPending(t.Context(), domain.AlertStateRef{AlertID: a.AlertID, TenantID: e.tenant,
		Seq: 2, State: domain.AlertAcknowledged}))
	jobState := func() string {
		var state string
		require.NoError(t, e.pool.InTenantTx(t.Context(), e.tenant, func(tx pgx.Tx) error {
			return tx.QueryRow(t.Context(), `SELECT state::text FROM notifications.river_job WHERE args ->> 'alert_id' = $1`,
				a.AlertID.String()).Scan(&state)
		}))
		return state
	}
	// Ожидающее задание отменено сразу; выполнявшееся в момент отмены
	// завершается, не затерев отмену и не повторяясь.
	require.Eventually(t, func() bool { s := jobState(); return s == "cancelled" || s == "completed" },
		5*time.Second, 20*time.Millisecond)
	var reason string
	require.NoError(t, e.pool.InTenantTx(t.Context(), e.tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT suppression_reason FROM notifications.notification_deliveries
			WHERE alert_id = $1`, a.AlertID).Scan(&reason)
	}))
	assert.Equal(t, "SUPPRESSED", e.row(t, a.AlertID).status)
	assert.Equal(t, "ALERT_ACKNOWLEDGED", reason)
	attempts := e.send.attempts(a.AlertID)
	time.Sleep(500 * time.Millisecond)
	assert.Equal(t, attempts, e.send.attempts(a.AlertID), "после подтверждения попыток нет")
	assert.Empty(t, e.send.order())
}

// selector — отбор адресатов над участниками members: тревоги теста без
// площадки, и адресаты — участники с ролью уровня организации (R1.3.9);
// обратный запрос движка отбору не нужен.
func selector(t *testing.T, members recipients.Members, ch recipients.Channels) *recipients.Selector {
	t.Helper()
	sel, err := recipients.New(recipients.Deps{Members: members, Channels: ch, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	return sel
}
