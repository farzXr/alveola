//go:build integration

package delivery_test

import (
	"log/slog"
	"net"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/email"
	"alveola/internal/notification/adapter/repo"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// closedAddr — адрес, на котором никто не слушает.
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	return addr
}

func service(t *testing.T, pool *pg.Pool, smtpAddr, recipient string) *delivery.Service {
	t.Helper()
	clk := clock.System{}
	relay, err := email.NewSMTPRelay(config.SMTP{Addr: smtpAddr, From: "noreply@alveola.local", TLS: "none"}, clk)
	require.NoError(t, err)
	tmpl, err := email.ParseTemplates()
	require.NoError(t, err)
	return delivery.New(pool, repo.New(), email.New(relay, tmpl, email.Config{From: "noreply@alveola.local"}),
		recipient, clk, slog.New(slog.DiscardHandler))
}

// Релей недоступен — транзиентный отказ: запись остаётся QUEUED с
// причиной без адреса, ошибка уходит шине (повтор). Повтор после
// восстановления релея отправляет письмо в ТУ ЖЕ запись журнала
// (attempt = 2), а третий вызов ничего не отправляет.
func TestDispatchAlert_RetryAfterRelayFailure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mp := testkit.Mailpit(t)
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(ctx, config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)

	recipient := "retry-" + uuid.NewString()[:8] + "@example.com"
	alert := domain.AlertRef{
		AlertID: uuid.New(), TenantID: uuid.New(), DeviceID: uuid.New(),
		Kind: domain.AlertKindThresholdBreach, Severity: domain.SeverityWarning,
		Metric: domain.MetricCO2PPM, Value: 1500, Threshold: 1000, TriggeredAt: time.Now(),
	}
	type row struct {
		status, reason string
		attempt        int32
	}
	rows := func() []row {
		var out []row
		require.NoError(t, pool.InTenantTx(ctx, alert.TenantID, func(tx pgx.Tx) error {
			r, err := tx.Query(ctx, `SELECT status, coalesce(failure_reason, ''), attempt
				FROM notifications.notification_deliveries WHERE alert_id = $1`, alert.AlertID)
			if err != nil {
				return err
			}
			out, err = pgx.CollectRows(r, func(r pgx.CollectableRow) (row, error) {
				var x row
				return x, r.Scan(&x.status, &x.reason, &x.attempt)
			})
			return err
		}))
		return out
	}

	err = service(t, pool, closedAddr(t), recipient).DispatchAlert(ctx, alert)
	var se *delivery.SendError
	require.ErrorAs(t, err, &se)
	assert.False(t, se.Permanent)
	assert.Equal(t, []row{{"QUEUED", "соединение с релеем", 1}}, rows())

	ok := service(t, pool, mp.SMTPAddr, recipient)
	require.NoError(t, ok.DispatchAlert(ctx, alert))
	assert.Equal(t, []row{{"SENT", "", 2}}, rows(), "та же запись, вторая попытка")
	require.NoError(t, ok.DispatchAlert(ctx, alert))
	assert.Len(t, mp.WaitFor(t, recipient, 1, 10*time.Second), 1)
	time.Sleep(300 * time.Millisecond)
	msgs, err := mp.Search(ctx, "to:"+recipient)
	require.NoError(t, err)
	assert.Len(t, msgs, 1, "отправленное повторно не отправляется")
	assert.Equal(t, []row{{"SENT", "", 2}}, rows())
}
