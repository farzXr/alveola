//go:build isolation

package isolation

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	notificationrepo "alveola/internal/notification/adapter/repo"
	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/app/delivery"
	"alveola/internal/notification/app/recipients"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/jobs"
	"alveola/internal/platform/testkit"
)

// deliveryMarker — признак шага 11 в выводе (mutate-isolation.sh).
const deliveryMarker = "ОПОВЕЩЕНИЕ ВНЕ ОБЛАСТИ ДЕЙСТВИЯ"

// noQueue — очередь доставки стенда: задания не выполняются, проверяется
// постановка (запись журнала создаётся вместе с заданием).
type noQueue struct{}

func (noQueue) Enqueue(context.Context, pgx.Tx, jobs.JobArgs, *jobs.InsertOpts) error { return nil }

func (noQueue) CancelByArg(context.Context, pgx.Tx, string, string, string) (int, error) {
	return 0, nil
}

// Шаг 11 (10-test-strategy.md, раздел 5; FR-58, US-605; R1.3.10): канал
// доставки как обходной путь. Тревога на site-A2 — оповещение ставится
// владельцу (роль организации) и не ставится пользователю с ролью только
// на site-A1: записи журнала доставки для него нет, сообщение не уйдёт ни
// по одному каналу. Контроль — тревога site-A1 ему ставится. Отбор
// получателей — тем же портом авторизации, что у Gateway стенда (обратный
// запрос встроенной реализации над ролями модуля tenant).
func TestStep11_DeliveryChannelRespectsSiteScope(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesReal)
	a := s.tenants.A
	sites := testkit.SiteLayer(t, s.db, a)
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, pgkeys.New(s.pool))
	require.NoError(t, err)
	mac, err := crypto.NewMAC(testkit.TestHMACKey)
	require.NoError(t, err)
	ch := channels.New(channels.Deps{Pool: s.pool, Repo: notificationrepo.NewChannels(), Keys: keys, MAC: mac,
		Members: s.tenantSvc, Clock: clock.System{}})
	lookup, ok := s.authz.(authz.SubjectLookup)
	require.True(t, ok, "порт авторизации стенда — authz.SubjectLookup")
	sel, err := recipients.New(recipients.Deps{Members: s.tenantSvc, Channels: ch, Scope: lookup,
		Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	svc := delivery.New(delivery.Deps{Pool: s.pool, Deliveries: notificationrepo.New(), Queue: noQueue{},
		Recipients: sel, Addresses: ch, Clock: clock.System{}, Logger: slog.New(slog.DiscardHandler)})

	alert := func(id, device, site uuid.UUID) domain.AlertRef {
		return domain.AlertRef{AlertID: id, TenantID: a.ID, DeviceID: device, SiteID: site,
			Kind: domain.AlertKindThresholdBreach, Severity: domain.SeverityCritical, Metric: domain.MetricCO2PPM,
			Value: 1500, Threshold: 1000, TriggeredAt: time.Now().UTC(), Seq: 1_000_000}
	}
	recipientsOf := func(alertID uuid.UUID) []uuid.UUID {
		var out []uuid.UUID
		require.NoError(t, s.pool.InTenantTx(t.Context(), a.ID, func(tx pgx.Tx) error {
			rows, err := tx.Query(t.Context(), `
				SELECT DISTINCT user_id FROM notifications.notification_deliveries WHERE alert_id = $1`, alertID)
			if err != nil {
				return err
			}
			out, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			return err
		}))
		return out
	}

	require.NoError(t, svc.DispatchAlert(t.Context(), alert(sites.AlertA2, sites.DeviceA2, sites.SiteA2)))
	got := recipientsOf(sites.AlertA2)
	assert.Contains(t, got, a.UserIDs[0], "владелец получает оповещение о тревоге site-A2")
	assert.NotContains(t, got, sites.SiteUser, "%s: пользователь site-A1 получил оповещение о тревоге site-A2",
		deliveryMarker)

	require.NoError(t, svc.DispatchAlert(t.Context(), alert(sites.AlertA1, sites.DeviceA1, sites.SiteA1)))
	assert.ElementsMatch(t, []uuid.UUID{a.UserIDs[0], sites.SiteUser}, recipientsOf(sites.AlertA1),
		"тревога site-A1 — владельцу и пользователю площадки")
}
