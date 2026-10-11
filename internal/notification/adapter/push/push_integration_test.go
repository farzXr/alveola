//go:build integration

package push_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/cache"
	"alveola/internal/notification/adapter/repo"
	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/app/recipients"
	"alveola/internal/notification/domain"
	"alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/ratelimit"
	"alveola/internal/platform/testkit"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// queue — очередь теста: задания выполняет тест вызовом Deliver.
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

func (q *queue) CancelByArg(context.Context, pgx.Tx, string, string, string) (int, error) {
	return 0, nil
}

// mailbox — канал EMAIL теста.
type mailbox struct{}

func (mailbox) Send(_ context.Context, t delivery.Task) (delivery.Receipt, error) {
	return delivery.Receipt{ProviderMessageID: "<" + t.DeliveryID.String() + "@test>"}, nil
}

// US-903 (серверная часть) и NFR-COMPL-3 сквозь модуль: push-подписка
// браузера без принятого предупреждения о трансграничной передаче не
// добавляется (422 /consentVersion); с принятым — канал pending, версия и
// момент согласия сохранены, адрес — шифротекстом (в базе нет ни адреса
// службы push, ни ключей), маска — узел службы; код подтверждения приходит
// браузеру зашифрованным push-сообщением, им канал подтверждается. Тревога
// — задания на почту и на push; push-сообщение несёт только
// идентификатор тревоги. Служба push ответила 410 (подписка отменена) —
// канал отозван, следующие тревоги на него не ставятся.
func TestWebPush_US903_SubscribeVerifyDeliver(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	svc := newService(t)
	wp := svc.adapter(t)
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(ctx, config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 8})
	require.NoError(t, err)
	t.Cleanup(closePool)
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, pgkeys.New(pool))
	require.NoError(t, err)
	mac, err := crypto.NewMAC(testkit.TestHMACKey)
	require.NoError(t, err)
	tenant, user := uuid.New(), uuid.New()
	members := tenantmocks.NewTenant(t)
	members.EXPECT().ListMembers(mock.Anything, mock.Anything).Return(tenantport.ListMembersResponse{
		Members: []tenantport.MembershipInfo{{TenantID: tenant, UserID: user, Email: "ops@example.test",
			Role: tenantport.RoleViewer, Status: tenantport.MemberStatusActive}}}, nil).Maybe()
	clk := clock.System{}
	ch := channels.New(channels.Deps{Pool: pool, Repo: repo.NewChannels(), Keys: keys, MAC: mac,
		Codes: cache.NewCodes(rdb), Attempts: ratelimit.New(rdb, clk), Members: members, Clock: clk,
		Providers: map[channels.ProviderKey]channels.Provider{{Channel: domain.ChannelPush, Push: domain.PushWebPush}: wp}})
	sub := svc.subscription("/fcm/send/device-1")
	add := port.AddContactChannelRequest{TenantID: tenant, UserID: user, Channel: port.ChannelPush,
		PushProvider: port.PushWebPush, Address: sub}

	_, err = ch.AddContactChannel(ctx, add)
	require.True(t, apperr.Is(err, apperr.Invalid), "%v", err)
	assert.Equal(t, "/consentVersion", apperr.ViolationsOf(err)[0].Pointer)
	assert.Zero(t, svc.count(), "без согласия ничего не отправлено за пределы РФ")

	add.ConsentVersion = port.CrossBorderNoticeVersion
	added, err := ch.AddContactChannel(ctx, add)
	require.NoError(t, err)
	c := added.Channel
	assert.Equal(t, port.VerificationPending, c.VerificationStatus)
	assert.Equal(t, port.CrossBorderNoticeVersion, c.ConsentVersion)
	assert.False(t, c.ConsentAt.IsZero())
	assert.Equal(t, strings.TrimPrefix(svc.srv.URL, "https://")+"/…ce-1", c.MaskedAddress)

	admin, err := pgx.Connect(ctx, db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	var sealed []byte
	var consent string
	require.NoError(t, admin.QueryRow(ctx, `SELECT address_ciphertext, consent_version FROM notifications.contact_channels
		WHERE channel_id = $1`, c.ChannelID).Scan(&sealed, &consent))
	assert.Equal(t, byte(2), sealed[0])
	assert.NotContains(t, string(sealed), "device-1", "адрес службы push — шифротекстом")
	assert.Equal(t, port.CrossBorderNoticeVersion, consent)

	plain, _ := svc.decrypt(t, svc.last(t).body)
	var code struct {
		Type, ChannelID, Code string
	}
	require.NoError(t, json.Unmarshal(plain, &code))
	assert.Equal(t, "channel_verification", code.Type)
	assert.Equal(t, c.ChannelID.String(), code.ChannelID)
	verified, err := ch.VerifyContactChannel(ctx, port.VerifyContactChannelRequest{ChannelID: c.ChannelID,
		TenantID: tenant, UserID: user, VerificationCode: code.Code})
	require.NoError(t, err)
	assert.Equal(t, port.VerificationVerified, verified.Channel.VerificationStatus)

	q := &queue{}
	deliveries := delivery.New(delivery.Deps{Pool: pool, Deliveries: repo.New(), Queue: q,
		Recipients: selector(t, members, ch), Addresses: ch,
		Senders: map[domain.Channel]delivery.Sender{domain.ChannelEmail: mailbox{}, domain.ChannelPush: wp},
		Clock:   clk, Logger: slog.New(slog.DiscardHandler)})
	alert := domain.AlertRef{AlertID: uuid.New(), TenantID: tenant, DeviceID: uuid.New(), Seq: 1,
		Kind: domain.AlertKindThresholdBreach, Severity: domain.SeverityCritical, Metric: domain.MetricCO2PPM,
		Value: 1500, Threshold: 1000, TriggeredAt: time.Now().UTC()}
	require.NoError(t, deliveries.DispatchAlert(ctx, alert))
	require.Len(t, q.args, 2, "почта (гарантированный канал) и push (дополнительный)")
	sent := svc.count()
	for _, a := range q.args {
		res, err := deliveries.Deliver(ctx, a, 1, 3)
		require.NoError(t, err)
		assert.True(t, res.Sent)
	}
	require.Equal(t, sent+1, svc.count(), "одно push-сообщение")
	plain, _ = svc.decrypt(t, svc.last(t).body)
	assert.Contains(t, string(plain), alert.AlertID.String())
	assert.NotContains(t, string(plain), alert.DeviceID.String())
	assert.NotContains(t, string(plain), "1500")
	var pushRow string
	require.NoError(t, admin.QueryRow(ctx, `SELECT status FROM notifications.notification_deliveries
		WHERE alert_id = $1 AND channel = 'PUSH'`, alert.AlertID).Scan(&pushRow))
	assert.Equal(t, "SENT", pushRow)

	// Подписка отменена браузером: служба push отвечает 410.
	svc.setStatus(http.StatusGone)
	next := alert
	next.AlertID, next.Seq = uuid.New(), 1
	q.args = nil
	require.NoError(t, deliveries.DispatchAlert(ctx, next))
	for _, a := range q.args {
		_, err := deliveries.Deliver(ctx, a, 1, 3)
		require.NoError(t, err)
	}
	var status string
	require.NoError(t, admin.QueryRow(ctx, `SELECT verification_status FROM notifications.contact_channels
		WHERE channel_id = $1`, c.ChannelID).Scan(&status))
	assert.Equal(t, "REVOKED", status, "канал с отменённой подпиской отозван")
	q.args = nil
	third := alert
	third.AlertID = uuid.New()
	require.NoError(t, deliveries.DispatchAlert(ctx, third))
	assert.Len(t, q.args, 1, "дальше — только почта")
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
