//go:build integration

package deliverylog_test

import (
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/repo"
	"alveola/internal/notification/app/deliverylog"
	"alveola/internal/notification/domain"
	"alveola/internal/notification/port"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// US-608, FR-31: журнал организации — новые первыми (и неотправленные,
// у которых нет момента отправки); адрес только маской; подавленная
// запись — с причиной; запись приглашения — без адресата-пользователя и
// без тревоги; фильтры тревоги, адресата и площадок; страницы по курсору;
// записи другой организации не видны.
func TestGetNotificationLog(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	r := repo.New()
	tenant, other := uuid.New(), uuid.New()
	alertA, alertB, site, user := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC)
	newID := func() uuid.UUID { id, err := uuid.NewV7(); require.NoError(t, err); return id }
	rows := []domain.Delivery{
		{ID: newID(), AlertID: alertA, SiteID: site, UserID: user, Channel: domain.ChannelEmail, Status: domain.StatusSent,
			AddressMasked: "o***@example.test", Attempt: 1, SentAt: at},
		{ID: newID(), AlertID: alertA, SiteID: site, UserID: user, Channel: domain.ChannelEmail,
			Status: domain.StatusSuppressed, SuppressionReason: domain.SuppressedAlertAcknowledged,
			AddressMasked: "o***@example.test", RepeatIndex: 1},
		{ID: newID(), AlertID: alertB, UserID: user, Channel: domain.ChannelEmail, Status: domain.StatusQueued,
			AddressMasked: "o***@example.test"},
		{ID: newID(), Channel: domain.ChannelEmail, Status: domain.StatusSent, AddressMasked: "g***@example.test",
			Attempt: 1, SentAt: at},
	}
	require.NoError(t, pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		for _, d := range rows {
			if err := r.Record(t.Context(), tx, d); err != nil {
				return err
			}
		}
		return nil
	}))
	require.NoError(t, pool.InTenantTx(t.Context(), other, func(tx pgx.Tx) error {
		return r.Record(t.Context(), tx, domain.Delivery{ID: newID(), AlertID: alertA, Channel: domain.ChannelEmail,
			Status: domain.StatusSent, AddressMasked: "x***@example.test", SentAt: at})
	}))
	svc := deliverylog.New(pool, r)
	ids := func(resp port.GetNotificationLogResponse) []uuid.UUID {
		out := make([]uuid.UUID, 0, len(resp.Deliveries))
		for _, d := range resp.Deliveries {
			out = append(out, d.DeliveryID)
		}
		return out
	}

	all, err := svc.GetNotificationLog(t.Context(), port.GetNotificationLogRequest{TenantID: tenant})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{rows[3].ID, rows[2].ID, rows[1].ID, rows[0].ID}, ids(all), "новые первыми, чужих нет")
	assert.Equal(t, port.SuppressionReason("ALERT_ACKNOWLEDGED"), all.Deliveries[2].SuppressionReason)
	assert.Equal(t, uuid.Nil, all.Deliveries[0].UserID, "приглашённый — не пользователь")
	assert.Equal(t, uuid.Nil, all.Deliveries[0].AlertID, "системное уведомление — без тревоги")
	assert.Equal(t, "g***@example.test", all.Deliveries[0].MaskedAddress)
	assert.Empty(t, all.Page.NextCursor)

	byAlert, err := svc.GetNotificationLog(t.Context(), port.GetNotificationLogRequest{TenantID: tenant, AlertID: alertA})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{rows[1].ID, rows[0].ID}, ids(byAlert))

	bySite, err := svc.GetNotificationLog(t.Context(), port.GetNotificationLogRequest{TenantID: tenant,
		SiteFilter: port.SiteFilter{SiteIDs: []uuid.UUID{site}}})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{rows[1].ID, rows[0].ID}, ids(bySite), "площадка — снимок площадки тревоги")
	withUnassigned, err := svc.GetNotificationLog(t.Context(), port.GetNotificationLogRequest{TenantID: tenant,
		SiteFilter: port.SiteFilter{SiteIDs: []uuid.UUID{site}, IncludeUnassigned: true}})
	require.NoError(t, err)
	assert.Len(t, withUnassigned.Deliveries, 4)

	byUser, err := svc.GetNotificationLog(t.Context(), port.GetNotificationLogRequest{TenantID: tenant, UserID: user})
	require.NoError(t, err)
	assert.Len(t, byUser.Deliveries, 3)

	first, err := svc.GetNotificationLog(t.Context(), port.GetNotificationLogRequest{TenantID: tenant,
		Page: port.PageRequest{Limit: 3}})
	require.NoError(t, err)
	require.Len(t, first.Deliveries, 3)
	require.Equal(t, rows[1].ID.String(), first.Page.NextCursor)
	second, err := svc.GetNotificationLog(t.Context(), port.GetNotificationLogRequest{TenantID: tenant,
		Page: port.PageRequest{Limit: 3, Cursor: first.Page.NextCursor}})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{rows[0].ID}, ids(second))
	bad, err := svc.GetNotificationLog(t.Context(), port.GetNotificationLogRequest{TenantID: tenant,
		Page: port.PageRequest{Cursor: "не курсор"}})
	require.NoError(t, err)
	assert.Empty(t, bad.Deliveries, "неразбираемый курсор — пустая страница")
}
