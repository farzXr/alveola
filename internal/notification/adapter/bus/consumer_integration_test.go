//go:build integration

package bus_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	"alveola/internal/notification/adapter/bus"
	"alveola/internal/notification/adapter/email"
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
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// Результат задачи R0.3.6: событие AlertTriggered, прошедшее шину,
// превращается в письмо в SMTP-заглушке и запись журнала доставки
// SENT (с R0.8.2 — через задание очереди доставки). Второе событие с той же парой (alert_id, repeat_index) — та же
// тревога, доставленная повторно, — второго письма не даёт; напоминание
// (repeat_index = 1) — законное второе письмо.
func TestConsumer_AlertTriggeredToMailpit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mp := testkit.Mailpit(t)
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(ctx, config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 8})
	require.NoError(t, err)
	t.Cleanup(closePool)

	cipher, err := crypto.New(bytes.Repeat([]byte{9}, crypto.KeySize))
	require.NoError(t, err)
	clk := clock.System{}
	dlq, err := msgbus.NewFailedMessages(pool, cipher, clk, nil)
	require.NoError(t, err)
	b, err := inproc.New(pool, clk, inproc.Options{DeadLetters: dlq, FetchPollInterval: 100 * time.Millisecond,
		Outbox: outbox.PublisherOptions{Interval: 50 * time.Millisecond}})
	require.NoError(t, err)

	recipient := "ops-" + uuid.NewString()[:8] + "@example.com"
	relay, err := email.NewSMTPRelay(config.SMTP{Addr: mp.SMTPAddr, From: "noreply@alveola.local", TLS: "none"}, clk)
	require.NoError(t, err)
	tmpl, err := email.ParseTemplates()
	require.NoError(t, err)
	// Очередь доставки (R0.8.2): обработчик события ставит задание, письмо
	// отправляет исполнитель задания.
	q, err := jobs.New(pool, jobs.Config{Schema: "notifications", FetchPollInterval: 100 * time.Millisecond})
	require.NoError(t, err)
	// Адресат (R0.8.3) — участник организации с адресом recipient: канал
	// EMAIL заводится при отборе адресатов, адрес шифруется ключом
	// организации и расшифровывается в момент отправки.
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, pgkeys.New(pool))
	require.NoError(t, err)
	mac, err := crypto.NewMAC(testkit.TestHMACKey)
	require.NoError(t, err)
	ch := channels.New(channels.Deps{Pool: pool, Repo: repo.NewChannels(), Keys: keys, MAC: mac, Clock: clk})
	members := tenantmocks.NewTenant(t)
	member := uuid.New()
	members.EXPECT().ListMembers(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.ListMembersRequest) (tenantport.ListMembersResponse, error) {
			return tenantport.ListMembersResponse{Members: []tenantport.MembershipInfo{{TenantID: req.TenantID,
				UserID: member, Email: recipient, Role: tenantport.RoleViewer, Status: tenantport.MemberStatusActive}}}, nil
		}).Maybe()
	svc := delivery.New(delivery.Deps{Pool: pool, Deliveries: repo.New(), Queue: q,
		Recipients: selector(t, members, ch), Addresses: ch,
		Senders: map[domain.Channel]delivery.Sender{domain.ChannelEmail: email.New(relay, tmpl,
			email.Config{From: "noreply@alveola.local", BaseURL: "http://localhost:8000"})},
		Clock: clk, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, notificationjobs.Register(q, svc, notificationjobs.Options{Clock: clk, Meter: noop.NewMeterProvider()}))
	require.NoError(t, b.Subscribe(bus.New(svc).Subscription()))
	in, err := b.Publisher(outbox.Table("testkit"))
	require.NoError(t, err)

	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, 2)
	go func() { defer func() { done <- struct{}{} }(); assert.NoError(t, b.Run(runCtx)) }()
	go func() { defer func() { done <- struct{}{} }(); assert.NoError(t, q.Run(runCtx)) }()
	t.Cleanup(func() { cancel(); <-done; <-done })

	tenant := uuid.New()
	v, e := triggered(t, tenant)
	publish := func(e msgbus.Event) {
		e.ID = uuid.Nil // новое событие: шина присвоит свой event_id
		require.NoError(t, pool.InTenantTx(ctx, tenant, func(tx pgx.Tx) error { return in.Publish(ctx, tx, e) }))
	}
	publish(e)
	msgs := mp.WaitFor(t, recipient, 1, 15*time.Second)
	require.Len(t, msgs, 1)
	assert.Equal(t, "[Alveola] Предупреждение: CO₂ 1200 ppm — порог 1000 ppm", msgs[0].Subject)
	text, err := mp.Text(ctx, msgs[0].ID)
	require.NoError(t, err)
	assert.Contains(t, text, "Устройство:   "+v.Payload.DeviceID.String())
	assert.Contains(t, text, "Номер тревоги: "+v.AlertID.String())

	type row struct {
		id                    uuid.UUID
		status, masked, msgID string
		attempt, repeatIndex  int32
		userID                *uuid.UUID
		sentAt                *time.Time
	}
	rows := func() []row {
		var out []row
		require.NoError(t, pool.InTenantTx(ctx, tenant, func(tx pgx.Tx) error {
			r, err := tx.Query(ctx, `
				SELECT delivery_id, status, address_masked, coalesce(provider_message_id, ''), attempt,
				       repeat_index, user_id, sent_at
				FROM notifications.notification_deliveries WHERE alert_id = $1 ORDER BY repeat_index`, v.AlertID)
			if err != nil {
				return err
			}
			defer r.Close()
			for r.Next() {
				var x row
				if err := r.Scan(&x.id, &x.status, &x.masked, &x.msgID, &x.attempt, &x.repeatIndex, &x.userID, &x.sentAt); err != nil {
					return err
				}
				out = append(out, x)
			}
			return r.Err()
		}))
		return out
	}
	got := rows()
	require.Len(t, got, 1)
	assert.Equal(t, "SENT", got[0].status)
	assert.Equal(t, int32(1), got[0].attempt)
	assert.Equal(t, "o***@example.com", got[0].masked, "адрес в журнале — по маске")
	require.NotNil(t, got[0].userID)
	assert.Equal(t, member, *got[0].userID, "адресат — участник организации (R0.8.3)")
	assert.NotNil(t, got[0].sentAt)
	assert.Equal(t, email.MessageID(got[0].id, "noreply@alveola.local"), got[0].msgID)
	assert.Equal(t, got[0].msgID, "<"+msgs[0].MessageID+">", "Message-ID письма — из delivery_id")

	// Повторная доставка той же тревоги: второго письма нет.
	publish(e)
	// Напоминание — второе письмо (FR-29: ключ — пара, а не alert_id);
	// номер события у него больше (SeqGuard, R0.8.4).
	v.Payload.RepeatIndex = 1
	v.Seq++
	_, reminder := triggered(t, tenant)
	reminder.Payload = mustJSON(t, v)
	reminder.Key = v.AlertID.String()
	publish(reminder)
	msgs = mp.WaitFor(t, recipient, 2, 15*time.Second)
	assert.Equal(t, "[Alveola] Напоминание (1): CO₂ 1200 ppm — порог 1000 ppm", msgs[0].Subject)
	// Повтор и напоминание идут одним ключом (alert_id) по порядку: раз
	// напоминание уже доставлено, повтор обработан до него.
	time.Sleep(500 * time.Millisecond)
	msgs, err = mp.Search(ctx, "to:"+recipient)
	require.NoError(t, err)
	assert.Len(t, msgs, 2, "повторная доставка события не дала второго письма")
	got = rows()
	require.Len(t, got, 2)
	assert.Equal(t, int32(1), got[1].repeatIndex)
	assert.Equal(t, "SENT", got[1].status)
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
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
