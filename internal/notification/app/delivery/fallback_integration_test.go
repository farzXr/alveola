//go:build integration

package delivery_test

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
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/push"
	"alveola/internal/notification/adapter/repo"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/testkit"
	tenantport "alveola/internal/tenant/port"
)

// provider — поддельный провайдер push теста: адреса принятых сообщений
// и отказ, заданный на все сообщения.
type provider struct {
	mu   sync.Mutex
	to   []string
	fail error
}

func (p *provider) Send(_ context.Context, t delivery.Task) (delivery.Receipt, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail != nil {
		return delivery.Receipt{}, p.fail
	}
	p.to = append(p.to, t.To)
	return delivery.Receipt{ProviderMessageID: "m-" + t.DeliveryID.String()}, nil
}

func (p *provider) sent() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.to...)
}

// pushEnv — окружение доставки с каналом push: диспетчер над поддельными
// провайдерами RuStore Push, FCM и Web Push.
type pushEnv struct {
	*env
	svc       *delivery.Service
	providers map[domain.PushProvider]*provider
}

func newPushEnv(t *testing.T) *pushEnv {
	t.Helper()
	e := newEnv(t)
	p := &pushEnv{env: e, providers: map[domain.PushProvider]*provider{
		domain.PushRuStore: {}, domain.PushFCM: {}, domain.PushWebPush: {}}}
	senders := map[domain.PushProvider]delivery.Sender{}
	for k, v := range p.providers {
		senders[k] = v
	}
	p.svc = delivery.New(delivery.Deps{Pool: e.pool, Deliveries: repo.New(), Queue: e.q,
		Recipients: selector(t, e.port, e.ch), Addresses: e.ch,
		Senders: map[domain.Channel]delivery.Sender{domain.ChannelEmail: e.mail,
			domain.ChannelPush: push.NewDispatcher(senders)},
		Clock: e.clk, Logger: slog.New(slog.DiscardHandler)})
	return p
}

// pushChannel заводит пользователю user подтверждённый push-канал
// провайдера pp с токеном token — так же, как его оставляет
// подтверждение кодом: шифротекст ключом организации со связанными
// данными канала (channels.addressAAD), имитовставка, маска.
func (p *pushEnv) pushChannel(t *testing.T, user uuid.UUID, pp domain.PushProvider, token string,
	verifiedAt time.Time) domain.ContactChannel {
	t.Helper()
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, pgkeys.New(p.pool))
	require.NoError(t, err)
	id := uuid.New()
	sealed, err := keys.Seal(t.Context(), p.tenant, []byte(token), []byte("alveola.contact.v1|"+id.String()))
	require.NoError(t, err)
	mac := make([]byte, 32)
	copy(mac, id[:])
	c := domain.ContactChannel{ID: id, TenantID: p.tenant, UserID: user, Channel: domain.ChannelPush, PushProvider: pp,
		AddressCiphertext: sealed, AddressMAC: mac, MaskedAddress: push.MaskToken(string(pp), token),
		Status: domain.StatusVerified, VerifiedAt: verifiedAt, ConsentVersion: "v", ConsentAt: verifiedAt}
	require.NoError(t, p.pool.InTenantTx(t.Context(), p.tenant, func(tx pgx.Tx) error {
		return repo.NewChannels().Insert(t.Context(), tx, c)
	}))
	return c
}

// pushRow — запись журнала push тревоги.
type pushRow struct {
	channel  uuid.UUID
	provider string
	status   string
	reason   string
}

func (p *pushEnv) pushRows(t *testing.T, alertID uuid.UUID) []pushRow {
	t.Helper()
	var out []pushRow
	require.NoError(t, p.pool.InTenantTx(t.Context(), p.tenant, func(tx pgx.Tx) error {
		rs, err := tx.Query(t.Context(), `SELECT channel_id, coalesce(push_provider, ''), status, coalesce(failure_reason, '')
			FROM notifications.notification_deliveries WHERE alert_id = $1 AND channel = 'PUSH' ORDER BY delivery_id`, alertID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rs, func(r pgx.CollectableRow) (pushRow, error) {
			var x pushRow
			return x, r.Scan(&x.channel, &x.provider, &x.status, &x.reason)
		})
		return err
	}))
	return out
}

// pushJobs — задания доставки push-записей тревоги в порядке постановки.
func (p *pushEnv) pushJobs(t *testing.T, a domain.AlertRef) []delivery.Args {
	t.Helper()
	ids := map[uuid.UUID]bool{}
	require.NoError(t, p.pool.InTenantTx(t.Context(), p.tenant, func(tx pgx.Tx) error {
		rs, err := tx.Query(t.Context(), `SELECT delivery_id FROM notifications.notification_deliveries
			WHERE alert_id = $1 AND channel = 'PUSH'`, a.AlertID)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rs, pgx.RowTo[uuid.UUID])
		for _, id := range list {
			ids[id] = true
		}
		return err
	}))
	p.q.mu.Lock()
	defer p.q.mu.Unlock()
	var out []delivery.Args
	for _, args := range p.q.args {
		if ids[args.DeliveryID] {
			out = append(out, args)
		}
	}
	return out
}

// TC-FR27a-01, US-606 (R2.7.3): у пользователя токены RuStore Push и FCM
// и подписка браузера — оповещение ставится ОДНОЙ push-записью через
// RuStore Push (снимок провайдера в журнале), письмо — как всегда. RuStore
// отвечает «токен недействителен»: запись FAILED с причиной, канал
// отозван, в той же транзакции поставлена запись и задание на следующий
// по резидентности канал (Web Push); его отказ на последней попытке —
// переключение на FCM, и FCM доставляет. Повтор выполненного задания
// второго резерва не ставит.
func TestDeliver_PushFallbackByResidency(t *testing.T) {
	t.Parallel()
	p := newPushEnv(t)
	user := p.member("operator@example.test", tenantport.MemberStatusActive)
	at := time.Now().UTC().Add(-time.Hour)
	rustore := p.pushChannel(t, user, domain.PushRuStore, "rs-token-0001", at)
	fcm := p.pushChannel(t, user, domain.PushFCM, "fcm-token-0002", at)
	web := p.pushChannel(t, user, domain.PushWebPush, `{"endpoint":"https://fcm.googleapis.com/x"}`, at)
	a := p.alert()
	a.Severity = domain.SeverityCritical

	require.NoError(t, p.svc.DispatchAlert(t.Context(), a))
	rows := p.pushRows(t, a.AlertID)
	require.Len(t, rows, 1, "одна push-запись, а не на каждое устройство")
	assert.Equal(t, pushRow{rustore.ID, "RUSTORE", "QUEUED", ""}, rows[0])

	p.providers[domain.PushRuStore].fail = &delivery.SendError{Reason: "RuStore 404 NOT_FOUND", Permanent: true,
		ChannelGone: true, Err: errors.New("токен недействителен")}
	jobs := p.pushJobs(t, a)
	require.Len(t, jobs, 1)
	res, err := p.svc.Deliver(t.Context(), jobs[0], 1, 3)
	require.NoError(t, err, "окончательный отказ не повторяется")
	assert.True(t, res.ProviderFailed)
	assert.Equal(t, domain.PushWebPush, res.FallbackTo)
	rows = p.pushRows(t, a.AlertID)
	require.Len(t, rows, 2)
	assert.Equal(t, pushRow{rustore.ID, "RUSTORE", "FAILED", "RuStore 404 NOT_FOUND"}, rows[0])
	assert.Equal(t, pushRow{web.ID, "WEBPUSH", "QUEUED", ""}, rows[1])
	c, _, err := p.ch.Address(t.Context(), p.tenant, rustore.ID)
	require.NoError(t, err)
	assert.Equal(t, domain.StatusRevoked, c.Status, "недействительный токен отозван")

	// Резерв Web Push отказывает транзиентно: на последней попытке —
	// переключение на FCM.
	p.providers[domain.PushWebPush].fail = &delivery.SendError{Reason: "push 503", Err: errors.New("служба недоступна")}
	jobs = p.pushJobs(t, a)
	require.Len(t, jobs, 2)
	_, err = p.svc.Deliver(t.Context(), jobs[1], 1, 3)
	require.Error(t, err, "не последняя попытка — повтор по лестнице, без резерва")
	assert.Len(t, p.pushRows(t, a.AlertID), 2)
	res, err = p.svc.Deliver(t.Context(), jobs[1], 3, 3)
	require.NoError(t, err)
	assert.Equal(t, domain.PushFCM, res.FallbackTo)

	jobs = p.pushJobs(t, a)
	require.Len(t, jobs, 3)
	res, err = p.svc.Deliver(t.Context(), jobs[2], 1, 3)
	require.NoError(t, err)
	assert.True(t, res.Sent)
	rows = p.pushRows(t, a.AlertID)
	require.Len(t, rows, 3)
	assert.Equal(t, pushRow{fcm.ID, "FCM", "SENT", ""}, rows[2])
	assert.Equal(t, []string{"fcm-token-0002"}, p.providers[domain.PushFCM].sent(), "токен расшифрован в момент отправки")

	// Повтор выполненного задания (river выдал его ещё раз) ничего не
	// отправляет и резерва не ставит.
	_, err = p.svc.Deliver(t.Context(), jobs[0], 1, 3)
	require.NoError(t, err)
	assert.Len(t, p.pushRows(t, a.AlertID), 3)
	assert.Len(t, p.pushJobs(t, a), 3)

	// Резерв исчерпан: отказ FCM на следующем напоминании — FAILED без
	// новой записи (RuStore отозван, Web Push и FCM уже пробовались только
	// для первичного оповещения — у напоминания свой ключ).
	reminder := a
	reminder.RepeatIndex, reminder.Seq = 1, a.Seq+1
	p.providers[domain.PushFCM].fail = &delivery.SendError{Reason: "FCM 400 INVALID_ARGUMENT", Permanent: true,
		Err: errors.New("запрос отвергнут")}
	require.NoError(t, p.svc.DispatchAlert(t.Context(), reminder))
	rows = p.pushRows(t, reminder.AlertID)
	require.Len(t, rows, 4)
	assert.Equal(t, "WEBPUSH", rows[3].provider, "у напоминания — первый действующий по резидентности")
	jobs = p.pushJobs(t, reminder)
	res, err = p.svc.Deliver(t.Context(), jobs[3], 3, 3)
	require.NoError(t, err)
	assert.Equal(t, domain.PushFCM, res.FallbackTo)
	jobs = p.pushJobs(t, reminder)
	require.Len(t, jobs, 5)
	res, err = p.svc.Deliver(t.Context(), jobs[4], 1, 3)
	require.NoError(t, err)
	assert.Empty(t, res.FallbackTo, "резерва больше нет")
	assert.Len(t, p.pushRows(t, reminder.AlertID), 5)
}

// 10d/05: подавление по правилу — не отказ провайдера. Канал отозван к
// моменту отправки — резерв ставится (CHANNEL_REVOKED); тревога
// подтверждена до отправки (отмена) — нет.
func TestDeliver_PushFallbackOnlyOnChannelFailure(t *testing.T) {
	t.Parallel()
	p := newPushEnv(t)
	user := p.member("viewer@example.test", tenantport.MemberStatusActive)
	at := time.Now().UTC().Add(-time.Hour)
	rustore := p.pushChannel(t, user, domain.PushRuStore, "rs-token-0101", at)
	p.pushChannel(t, user, domain.PushFCM, "fcm-token-0102", at)
	a := p.alert()
	require.NoError(t, p.svc.DispatchAlert(t.Context(), a))
	require.NoError(t, p.ch.RevokeGone(t.Context(), p.tenant, rustore.ID))
	res, err := p.svc.Deliver(t.Context(), p.pushJobs(t, a)[0], 1, 4)
	require.NoError(t, err)
	assert.Equal(t, domain.PushFCM, res.FallbackTo, "канал отозван к отправке — резерв")

	b := p.alert()
	b.Seq = 1
	require.NoError(t, p.svc.DispatchAlert(t.Context(), b))
	require.NoError(t, p.svc.CancelPending(t.Context(), domain.AlertStateRef{AlertID: b.AlertID, TenantID: p.tenant,
		Seq: 2, State: domain.AlertAcknowledged}))
	res, err = p.svc.Deliver(t.Context(), p.pushJobs(t, b)[0], 1, 4)
	require.NoError(t, err)
	assert.Empty(t, res.FallbackTo, "отмена подтверждённой тревоги — не отказ канала")
	assert.Len(t, p.pushRows(t, b.AlertID), 1)
}
