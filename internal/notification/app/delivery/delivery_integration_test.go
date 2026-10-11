//go:build integration

package delivery_test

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

// queue — очередь теста: запоминает поставленные задания (их выполняет
// тест вызовом Deliver, без river).
type queue struct {
	mu   sync.Mutex
	args []delivery.Args
}

func (q *queue) Enqueue(_ context.Context, _ pgx.Tx, args jobs.JobArgs, _ *jobs.InsertOpts) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	a, ok := args.(delivery.Args)
	if !ok {
		return errors.New("не задание доставки")
	}
	q.args = append(q.args, a)
	return nil
}

// mailbox — канал EMAIL теста: адреса, на которые ушли письма.
type mailbox struct {
	mu sync.Mutex
	to []string
}

func (m *mailbox) Send(_ context.Context, t delivery.Task) (delivery.Receipt, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.to = append(m.to, t.To)
	return delivery.Receipt{ProviderMessageID: "<" + t.DeliveryID.String() + "@test>"}, nil
}

type env struct {
	pool    *pg.Pool
	svc     *delivery.Service
	ch      *channels.Manager
	q       *queue
	mail    *mailbox
	tenant  uuid.UUID
	members []tenantport.MembershipInfo
	mu      sync.Mutex
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 8})
	require.NoError(t, err)
	t.Cleanup(closePool)
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, pgkeys.New(pool))
	require.NoError(t, err)
	mac, err := crypto.NewMAC(testkit.TestHMACKey)
	require.NoError(t, err)
	clk := clock.System{}
	e := &env{pool: pool, q: &queue{}, mail: &mailbox{}, tenant: uuid.New()}
	e.ch = channels.New(channels.Deps{Pool: pool, Repo: repo.NewChannels(), Keys: keys, MAC: mac, Clock: clk})
	members := tenantmocks.NewTenant(t)
	members.EXPECT().ListMembers(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, _ tenantport.ListMembersRequest) (tenantport.ListMembersResponse, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			return tenantport.ListMembersResponse{Members: append([]tenantport.MembershipInfo(nil), e.members...)}, nil
		}).Maybe()
	e.svc = delivery.New(delivery.Deps{Pool: pool, Deliveries: repo.New(), Queue: e.q,
		Recipients: recipients.New(members, e.ch), Addresses: e.ch,
		Senders: map[domain.Channel]delivery.Sender{domain.ChannelEmail: e.mail}, Clock: clk,
		Logger: slog.New(slog.DiscardHandler)})
	return e
}

func (e *env) member(email string, status tenantport.MemberStatus) uuid.UUID {
	e.mu.Lock()
	defer e.mu.Unlock()
	id := uuid.New()
	e.members = append(e.members, tenantport.MembershipInfo{TenantID: e.tenant, UserID: id, Email: email,
		Role: tenantport.RoleViewer, Status: status})
	return id
}

func (e *env) alert() domain.AlertRef {
	return domain.AlertRef{AlertID: uuid.New(), TenantID: e.tenant, DeviceID: uuid.New(),
		Kind: domain.AlertKindThresholdBreach, Severity: domain.SeverityWarning, Metric: domain.MetricCO2PPM,
		Value: 1500, Threshold: 1000, TriggeredAt: time.Now().UTC()}
}

type row struct {
	user          uuid.UUID
	masked        string
	status        string
	reason        string
	hasChannelRef bool
}

func (e *env) rows(t *testing.T, alertID uuid.UUID) map[uuid.UUID]row {
	t.Helper()
	out := map[uuid.UUID]row{}
	require.NoError(t, e.pool.InTenantTx(t.Context(), e.tenant, func(tx pgx.Tx) error {
		rs, err := tx.Query(t.Context(), `SELECT user_id, address_masked, status, coalesce(suppression_reason, ''),
			channel_id IS NOT NULL FROM notifications.notification_deliveries WHERE alert_id = $1`, alertID)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rs, func(r pgx.CollectableRow) (row, error) {
			var x row
			return x, r.Scan(&x.user, &x.masked, &x.status, &x.reason, &x.hasChannelRef)
		})
		for _, x := range list {
			out[x.user] = x
		}
		return err
	}))
	return out
}

// FR-26, FR-28: адресаты тревоги — активные участники организации
// (приглашённый и исключённый — нет); у каждого — канал EMAIL по адресу
// учётной записи, запись журнала с адресатом, каналом и маской, задание
// в очереди; письмо уходит на расшифрованный адрес канала. Повтор события
// второго задания не даёт; участник, принявший приглашение между
// повторами, получает своё оповещение.
func TestDispatch_RecipientsAreActiveMembers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	owner := e.member("Owner@Example.test", tenantport.MemberStatusActive)
	operator := e.member("operator@example.test", tenantport.MemberStatusActive)
	invited := e.member("invited@example.test", tenantport.MemberStatusInvited)
	e.member("", tenantport.MemberStatusRemoved)
	a := e.alert()

	require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	require.NoError(t, e.svc.DispatchAlert(t.Context(), a), "повтор события")
	got := e.rows(t, a.AlertID)
	require.Len(t, got, 2)
	assert.Equal(t, row{owner, "o***@example.test", "QUEUED", "", true}, got[owner])
	assert.Equal(t, row{operator, "o***@example.test", "QUEUED", "", true}, got[operator])
	require.Len(t, e.q.args, 2, "по заданию на адресата, повтор — без новых")

	for _, args := range e.q.args {
		res, err := e.svc.Deliver(t.Context(), args, 1, 4)
		require.NoError(t, err)
		assert.True(t, res.Sent)
		assert.Equal(t, domain.ChannelEmail, res.Channel)
	}
	assert.ElementsMatch(t, []string{"owner@example.test", "operator@example.test"}, e.mail.to,
		"письма — на адреса учётных записей, расшифрованные в момент отправки")
	for _, r := range e.rows(t, a.AlertID) {
		assert.Equal(t, "SENT", r.status)
	}

	e.mu.Lock()
	e.members[2].Status = tenantport.MemberStatusActive // приглашение принято
	e.mu.Unlock()
	require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	got = e.rows(t, a.AlertID)
	require.Len(t, got, 3)
	assert.Equal(t, "QUEUED", got[invited].status, "новый участник получает своё оповещение")
	assert.Len(t, e.q.args, 3)
}

// 10d/13: доставка — только на подтверждённый канал. Канал отозван между
// постановкой и отправкой (участник исключён, адрес изменился) — запись
// SUPPRESSED с причиной CHANNEL_REVOKED, письма нет; повторное
// выполнение задания ничего не отправляет.
func TestDeliver_RevokedChannelSuppressed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	user := e.member("gone@example.test", tenantport.MemberStatusActive)
	a := e.alert()
	require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	_, err := e.ch.RevokeUser(t.Context(), e.tenant, user)
	require.NoError(t, err)

	res, err := e.svc.Deliver(t.Context(), e.q.args[0], 1, 4)
	require.NoError(t, err)
	assert.False(t, res.Sent)
	assert.Equal(t, row{user, "g***@example.test", "SUPPRESSED", "CHANNEL_REVOKED", true}, e.rows(t, a.AlertID)[user])
	_, err = e.svc.Deliver(t.Context(), e.q.args[0], 2, 4)
	require.NoError(t, err)
	assert.Empty(t, e.mail.to)
}

// В организации нет ни одного активного участника — оповещение некому
// отправлять: ни записей, ни заданий, событие не повторяется (ошибки нет).
func TestDispatch_NoRecipients(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.alert()
	require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	assert.Empty(t, e.rows(t, a.AlertID))
	assert.Empty(t, e.q.args)
}
