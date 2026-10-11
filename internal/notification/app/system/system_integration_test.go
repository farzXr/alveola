//go:build integration

package system_test

import (
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/email"
	"alveola/internal/notification/adapter/repo"
	"alveola/internal/notification/app/system"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// Письмо-приглашение (FR-7, R0.4.7) доходит до релея со ссылкой на экран
// приёма приглашения; журнал доставки — одна запись системного
// уведомления (без тревоги и пользователя, адрес по маске) с delivery_id
// = request_id. Повтор того же запроса (повторная доставка события)
// второго письма не даёт.
func TestSendSystem_InvitationOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mp := testkit.Mailpit(t)
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(ctx, config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	clk := clock.System{}
	relay, err := email.NewSMTPRelay(config.SMTP{Addr: mp.SMTPAddr, From: "noreply@alveola.local", TLS: "none"}, clk)
	require.NoError(t, err)
	tmpl, err := email.ParseTemplates()
	require.NoError(t, err)
	svc := system.New(pool, repo.New(),
		email.New(relay, tmpl, email.Config{From: "noreply@alveola.local", BaseURL: "http://localhost:5173"}),
		clk, slog.New(slog.DiscardHandler))

	to := "invitee-" + uuid.NewString()[:8] + "@example.com"
	n := domain.SystemNotification{
		RequestID: uuid.New(), TenantID: uuid.New(), Template: domain.TemplateInvitation, Channel: domain.ChannelEmail,
		Address: to, OrganizationName: "Гимназия № 1", Role: "VIEWER",
		ExpiresAt: time.Now().Add(7 * 24 * time.Hour), Secret: "secret-token-value",
	}
	require.NoError(t, svc.SendSystem(ctx, n))
	require.NoError(t, svc.SendSystem(ctx, n), "повтор события")

	msgs := mp.WaitFor(t, to, 1, 10*time.Second)
	require.Len(t, msgs, 1)
	assert.Equal(t, "[Alveola] Приглашение в организацию «Гимназия № 1»", msgs[0].Subject)
	text, err := mp.Text(ctx, msgs[0].ID)
	require.NoError(t, err)
	assert.Contains(t, text, "http://localhost:5173/invitations/secret-token-value")
	// Оба вызова синхронны: второе письмо, если бы оно было, Mailpit уже
	// принял бы к этому моменту.
	again, err := mp.Search(ctx, "to:"+to)
	require.NoError(t, err)
	assert.Len(t, again, 1, "второго письма нет")

	require.NoError(t, pool.InTenantTx(ctx, n.TenantID, func(tx pgx.Tx) error {
		var (
			id                      uuid.UUID
			status, masked, channel string
			alert, user             *uuid.UUID
			attempt                 int
		)
		require.NoError(t, tx.QueryRow(ctx, `
			SELECT delivery_id, status, address_masked, channel, alert_id, user_id, attempt
			FROM notifications.notification_deliveries`).Scan(&id, &status, &masked, &channel, &alert, &user, &attempt))
		assert.Equal(t, n.RequestID, id)
		assert.Equal(t, "SENT", status)
		assert.Equal(t, domain.MaskEmail(to), masked)
		assert.Equal(t, "EMAIL", channel)
		assert.Nil(t, alert, "системное уведомление — без тревоги")
		assert.Nil(t, user, "адресат — адрес, а не пользователь")
		assert.Equal(t, 1, attempt)
		return nil
	}))
}
