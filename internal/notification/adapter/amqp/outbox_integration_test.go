//go:build integration

package amqp_test

import (
	"context"
	"errors"
	"log/slog"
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

	notificationamqp "alveola/internal/notification/adapter/amqp"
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

// sender — канал доставки теста: каждая отправка длится delay и
// записывается по порядку с моментом; fail — сколько первых попыток по
// тревоге отказывают; gates — уровни, отправка которых стоит до закрытия
// канала (hold).
type sender struct {
	delay time.Duration
	mu    sync.Mutex
	sent  []sentAt
	tries map[uuid.UUID]int
	fail  map[uuid.UUID]int
	gates map[domain.Severity]chan struct{}
}

type sentAt struct {
	alert domain.AlertRef
	at    time.Time
}

func newSender(delay time.Duration) *sender {
	return &sender{delay: delay, tries: map[uuid.UUID]int{}, fail: map[uuid.UUID]int{},
		gates: map[domain.Severity]chan struct{}{}}
}

func (s *sender) Send(ctx context.Context, t delivery.Task) (delivery.Receipt, error) {
	s.mu.Lock()
	gate := s.gates[t.Alert.Severity]
	s.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return delivery.Receipt{}, ctx.Err()
		}
	}
	select {
	case <-time.After(s.delay):
	case <-ctx.Done():
		return delivery.Receipt{}, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tries[t.Alert.AlertID]++
	if s.tries[t.Alert.AlertID] <= s.fail[t.Alert.AlertID] {
		return delivery.Receipt{}, &delivery.SendError{Reason: "SMTP 451", Err: errors.New("релей отказал")}
	}
	s.sent = append(s.sent, sentAt{alert: t.Alert, at: time.Now()})
	return delivery.Receipt{ProviderMessageID: "<" + t.DeliveryID.String() + "@test>"}, nil
}

// hold останавливает отправку оповещений уровня sev: она продолжится, когда
// вызывающий закроет возвращённый канал.
func (s *sender) hold(sev domain.Severity) chan struct{} {
	gate := make(chan struct{})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gates[sev] = gate
	return gate
}

func (s *sender) setFail(id uuid.UUID, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[id] = n
}

func (s *sender) order() []sentAt {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sentAt(nil), s.sent...)
}

// sentOf — принятые провайдером оповещения уровня sev.
func (s *sender) sentOf(sev domain.Severity) []sentAt {
	var out []sentAt
	for _, m := range s.order() {
		if m.alert.Severity == sev {
			out = append(out, m)
		}
	}
	return out
}

func (s *sender) attempts(id uuid.UUID) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tries[id]
}

// env — модуль доставки над RabbitMQ, как его собирает cmd/alveola
// (NotificationJobs.Queue и RegisterBroker): исходящая очередь river схемы
// notifications, исполнитель публикации и выделенные пулы потребителей.
type env struct {
	pool   *pg.Pool
	q      *jobs.Client
	svc    *delivery.Service
	send   *sender
	tenant uuid.UUID
	vhost  string
	conn   *notificationamqp.Conn
	server testkit.RabbitMQServer
	run    func()
}

type envOptions struct {
	delay                    time.Duration
	criticalWorkers, workers int
	// lateVhost — хост ещё не создан: брокер для приложения недоступен,
	// пока тест не создаст его (env.createVhost).
	lateVhost bool
	// meter — метрики потребителя; без него — noop.
	meter metric.MeterProvider
	// fetchPoll — опрос исходящей очереди river; без него — 100 мс.
	fetchPoll time.Duration
	// attemptTimeout — предел попытки потребителя; без него — умолчание.
	attemptTimeout time.Duration
}

func newEnv(t *testing.T, o envOptions) *env {
	t.Helper()
	server := testkit.RabbitMQ(t)
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 16})
	require.NoError(t, err)
	t.Cleanup(closePool)
	fetchPoll := o.fetchPoll
	if fetchPoll == 0 {
		fetchPoll = 100 * time.Millisecond
	}
	q, err := jobs.New(pool, jobs.Config{Schema: "notifications", FetchPollInterval: fetchPoll})
	require.NoError(t, err)

	e := &env{pool: pool, q: q, send: newSender(o.delay), tenant: uuid.New(), server: server}
	var url, user, password string
	if o.lateVhost {
		e.vhost = server.VhostName(t)
		url, user, password = server.VhostURL(e.vhost), testkit.RabbitAdminUser, testkit.RabbitAdminPassword
	} else {
		v := server.Vhost(t)
		e.vhost, url, user, password = v.Name, v.URL, v.AdminUser, v.AdminPassword
	}
	e.conn = adminConn(t, url, user, password)

	clk := clock.System{}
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
	sel, err := recipients.New(recipients.Deps{Members: members, Channels: ch, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	e.svc = delivery.New(delivery.Deps{Pool: pool, Deliveries: repo.New(), Queue: notificationamqp.NewOutbox(q),
		Recipients: sel, Addresses: ch, Senders: map[domain.Channel]delivery.Sender{domain.ChannelEmail: e.send},
		Clock: clk, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, notificationjobs.Register(q, e.svc, notificationjobs.Options{Clock: clk,
		Meter: noop.NewMeterProvider()}))
	// Публикатор и потребители — на разных соединениях, как в процессе serve.
	pub := notificationamqp.NewPublisher(adminConn(t, url, user, password), 20)
	require.NoError(t, notificationamqp.RegisterRelay(q, pub))
	meter := o.meter
	if meter == nil {
		meter = noop.NewMeterProvider()
	}
	metrics, err := delivery.NewMetrics(meter)
	require.NoError(t, err)
	consumer := notificationamqp.NewConsumer(e.conn, pub, e.svc, notificationamqp.ConsumerOptions{
		CriticalWorkers: max(o.criticalWorkers, 1), DefaultWorkers: max(o.workers, 1), Metrics: metrics,
		AttemptTimeout: o.attemptTimeout, Clock: clk, Logger: slog.New(slog.DiscardHandler),
		Jitter: func() float64 { return 0 }})
	var once sync.Once
	e.run = func() {
		once.Do(func() {
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{}, 2)
			go func() { defer func() { done <- struct{}{} }(); assert.NoError(t, q.Run(ctx)) }()
			go func() { defer func() { done <- struct{}{} }(); assert.NoError(t, consumer.Run(ctx)) }()
			t.Cleanup(func() { cancel(); <-done; <-done })
		})
	}
	return e
}

func (e *env) alert(sev domain.Severity) domain.AlertRef {
	return domain.AlertRef{AlertID: uuid.New(), TenantID: e.tenant, DeviceID: uuid.New(),
		Kind: domain.AlertKindThresholdBreach, Severity: sev, Metric: domain.MetricCO2PPM, Value: 1500,
		Threshold: 1000, TriggeredAt: time.Now().UTC()}
}

func (e *env) dispatch(t testing.TB, sev domain.Severity) domain.AlertRef {
	t.Helper()
	a := e.alert(sev)
	require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	return a
}

type row struct {
	status, reason string
	attempt        int32
}

func (e *env) row(t testing.TB, alertID uuid.UUID) row {
	t.Helper()
	var r row
	require.NoError(t, e.pool.InTenantTx(t.Context(), e.tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT status, coalesce(failure_reason, ''), attempt
			FROM notifications.notification_deliveries WHERE alert_id = $1`, alertID).Scan(&r.status, &r.reason, &r.attempt)
	}))
	return r
}

// jobs — задания river тревоги: тип и состояние.
func (e *env) jobs(t testing.TB, alertID uuid.UUID) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, e.pool.InTenantTx(t.Context(), e.tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(t.Context(), `SELECT kind, state::text FROM notifications.river_job
			WHERE args ->> 'alert_id' = $1`, alertID.String())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind, state string
			if err := rows.Scan(&kind, &state); err != nil {
				return err
			}
			out[kind] = state
		}
		return rows.Err()
	}))
	return out
}

// Результат R2.4.1: оповещение о тревоге доставляется через RabbitMQ.
// Запись журнала и задание публикации — одна транзакция (исходящая
// очередь: до фиксации в брокер ничего не уходит); задание публикации
// завершается после подтверждения брокера, потребитель отправляет
// письмо — запись SENT с первой попытки. Задания доставки river нет.
func TestOutbox_DeliveredThroughRabbitMQ(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{})
	a := e.dispatch(t, domain.SeverityWarning)
	assert.Equal(t, row{"QUEUED", "", 0}, e.row(t, a.AlertID))
	assert.Equal(t, map[string]string{notificationamqp.PublishKind: "available"}, e.jobs(t, a.AlertID),
		"задание публикации вместо задания доставки")
	e.run()
	require.Eventually(t, func() bool { return e.row(t, a.AlertID).status == "SENT" }, 20*time.Second, 50*time.Millisecond)
	assert.Equal(t, row{"SENT", "", 1}, e.row(t, a.AlertID))
	// Отметку о завершении river пишет пакетами: она может отстать от
	// доставки на доли секунды.
	require.Eventually(t, func() bool {
		return e.jobs(t, a.AlertID)[notificationamqp.PublishKind] == "completed"
	}, 5*time.Second, 50*time.Millisecond, "задание публикации завершено")
	assert.Len(t, e.jobs(t, a.AlertID), 1)
	assert.Len(t, e.send.order(), 1)
}

// Транзиентный отказ релея — повтор по лестнице RabbitMQ: третья попытка
// проходит, запись SENT с attempt = 3 (номер попытки — из заголовка
// сообщения); окончательный отказ при исчерпании попыток — FAILED, в
// очередь неразобранных не уходит (запись журнала отмечена).
func TestOutbox_RetryThenSentAndExhausted(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{})
	retried := e.alert(domain.SeverityWarning)
	e.send.setFail(retried.AlertID, 2)
	exhausted := e.alert(domain.SeverityCritical)
	e.send.setFail(exhausted.AlertID, 100)
	for _, a := range []domain.AlertRef{retried, exhausted} {
		require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	}
	e.run()
	require.Eventually(t, func() bool {
		return e.row(t, retried.AlertID).status == "SENT" && e.row(t, exhausted.AlertID).status == "FAILED"
	}, 40*time.Second, 100*time.Millisecond)
	assert.Equal(t, row{"SENT", "", 3}, e.row(t, retried.AlertID))
	assert.Equal(t, row{"FAILED", "SMTP 451", 3}, e.row(t, exhausted.AlertID), "критическое — три попытки")
	assert.Equal(t, 3, e.send.attempts(exhausted.AlertID))
	b := &broker{conn: e.conn}
	assert.Equal(t, 0, b.depth(t, notificationamqp.QueueDLQ), "окончательный отказ отмечен в журнале")
}

// US-602, FR-29 над RabbitMQ: тревога подтверждена, пока её оповещение
// ждёт в ступени повтора, — запись SUPPRESSED (ALERT_ACKNOWLEDGED);
// сообщение, вернувшееся из ступени, ничего не отправляет (окончательное
// состояние записи) и подтверждается.
func TestOutbox_AcknowledgeSuppressesPending(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{})
	a := e.alert(domain.SeverityWarning)
	a.Seq = 1
	e.send.setFail(a.AlertID, 100)
	require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	e.run()
	require.Eventually(t, func() bool { return e.send.attempts(a.AlertID) >= 1 }, 20*time.Second, 20*time.Millisecond)
	require.NoError(t, e.svc.CancelPending(t.Context(), domain.AlertStateRef{AlertID: a.AlertID, TenantID: e.tenant,
		Seq: 2, State: domain.AlertAcknowledged}))
	assert.Equal(t, "SUPPRESSED", e.row(t, a.AlertID).status)
	attempts := e.send.attempts(a.AlertID)
	time.Sleep(7 * time.Second) // ступени 1 и 5 с прошли бы
	assert.Equal(t, attempts, e.send.attempts(a.AlertID), "после подтверждения попыток нет")
	assert.Equal(t, "SUPPRESSED", e.row(t, a.AlertID).status)
	b := &broker{conn: e.conn}
	for _, q := range []string{notificationamqp.QueueDefault, notificationamqp.QueueDLQ} {
		assert.Equal(t, 0, b.depth(t, q), q)
	}
}

// Неподтверждённая публикацией тревога не отменяется на брокере, но и не
// публикуется: отмена в транзакции подтверждения снимает задание
// публикации (CancelByArg по alert_id).
func TestOutbox_AcknowledgeCancelsUnpublished(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{})
	a := e.alert(domain.SeverityWarning)
	a.Seq = 1
	require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	require.NoError(t, e.svc.CancelPending(t.Context(), domain.AlertStateRef{AlertID: a.AlertID, TenantID: e.tenant,
		Seq: 2, State: domain.AlertAcknowledged}))
	assert.Equal(t, map[string]string{notificationamqp.PublishKind: "cancelled"}, e.jobs(t, a.AlertID))
	e.run()
	time.Sleep(time.Second)
	assert.Zero(t, e.send.attempts(a.AlertID))
}

// Брокер недоступен приложению (хоста нет — как при отказе кластера
// RabbitMQ): задание публикации повторяется и ждёт в PostgreSQL, запись
// журнала — QUEUED; после восстановления брокера оповещение доставляется
// без вмешательства.
func TestOutbox_BrokerOutageBuffersInPostgres(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{lateVhost: true})
	a := e.dispatch(t, domain.SeverityCritical)
	e.run()
	var attempt int
	require.Eventually(t, func() bool {
		require.NoError(t, e.pool.InTenantTx(t.Context(), e.tenant, func(tx pgx.Tx) error {
			return tx.QueryRow(t.Context(), `SELECT attempt FROM notifications.river_job WHERE kind = $1
				AND args ->> 'alert_id' = $2`, notificationamqp.PublishKind, a.AlertID.String()).Scan(&attempt)
		}))
		return attempt >= 2
	}, 30*time.Second, 100*time.Millisecond, "публикация повторяется")
	assert.Equal(t, "QUEUED", e.row(t, a.AlertID).status)
	assert.NotEqual(t, "completed", e.jobs(t, a.AlertID)[notificationamqp.PublishKind], "ждёт брокер")

	e.server.VhostNamed(t, e.vhost) // брокер снова доступен; топологию объявит соединение
	require.Eventually(t, func() bool { return e.row(t, a.AlertID).status == "SENT" }, 60*time.Second,
		100*time.Millisecond, "доставлено после восстановления брокера")
	assert.Equal(t, int32(1), e.row(t, a.AlertID).attempt, "попытка доставки — одна: ждала публикация")
}

// Дубликат сообщения (повтор публикации после потерянного подтверждения,
// повторная выдача после разрыва) второго письма не даёт: запись журнала
// уже SENT (10d/07, dedupRule).
func TestOutbox_DuplicateMessageDeduplicated(t *testing.T) {
	t.Parallel()
	e := newEnv(t, envOptions{})
	a := e.dispatch(t, domain.SeverityWarning)
	e.run()
	require.Eventually(t, func() bool { return e.row(t, a.AlertID).status == "SENT" }, 20*time.Second, 50*time.Millisecond)
	var args delivery.Args
	require.NoError(t, e.pool.InTenantTx(t.Context(), e.tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT delivery_id FROM notifications.notification_deliveries WHERE alert_id = $1`,
			a.AlertID).Scan(&args.DeliveryID)
	}))
	args.TenantID, args.AlertID, args.Alert = e.tenant, a.AlertID, delivery.SnapshotOf(a)
	b := &broker{conn: e.conn, pub: notificationamqp.NewPublisher(e.conn, 1)}
	b.publish(t, notificationamqp.PoolDefault, args, 2, 4)
	require.Eventually(t, func() bool { return b.depth(t, notificationamqp.QueueDefault) == 0 }, 10*time.Second,
		50*time.Millisecond)
	time.Sleep(500 * time.Millisecond)
	assert.Len(t, e.send.order(), 1, "второго письма нет")
	assert.Equal(t, 1, e.send.attempts(a.AlertID))
}
