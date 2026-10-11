//go:build integration

package alertquery_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/monitoring/adapter/repo"
	"alveola/internal/monitoring/app/alertquery"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// ListAlerts и GetAlert: тревоги своей организации, новые первыми (журнал
// тревог, FR-31; R0.7.2), с фильтрами состояния, устройства, вида,
// интервала срабатывания и площадок и постраничным курсором; тревоги
// другой организации не видны (RLS схемы rules) и не читаются (404).
func TestListAlerts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(ctx, config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	admin, err := pgx.Connect(ctx, db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })

	tenant, foreign, d1, d2, site := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	base := time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC)
	seq := int64(0)
	insert := func(tenant, device uuid.UUID, state string, at time.Time, siteID any) uuid.UUID {
		t.Helper()
		id := uuid.Must(uuid.NewV7())
		seq++
		resolvedAt, resolution := any(nil), any(nil)
		if state == "RESOLVED" {
			resolvedAt, resolution = at.Add(time.Hour), "DEVICE_ONLINE"
		}
		_, err := admin.Exec(ctx, `
			INSERT INTO rules.alerts (alert_id, tenant_id, device_id, site_id, kind, state, resolution, dedup_key,
			                          severity, seq, triggered_at, resolved_at)
			VALUES ($1, $2, $3, $4, 'DEVICE_OFFLINE', $5, $6, $7, 'WARNING', $8, $9, $10)`,
			id, tenant, device, siteID, state, resolution, tenant.String()+":"+device.String()+"::"+id.String(), seq, at,
			resolvedAt)
		require.NoError(t, err)
		return id
	}
	a1 := insert(tenant, d1, "FIRING", base, nil)
	a2 := insert(tenant, d1, "ACKNOWLEDGED", base.Add(time.Hour), nil)
	a3 := insert(tenant, d1, "RESOLVED", base.Add(2*time.Hour), nil)
	a4 := insert(tenant, d2, "FIRING", base.Add(3*time.Hour), site)
	foreignAlert := insert(foreign, d1, "FIRING", base, nil)

	svc := alertquery.New(pool, repo.New())
	ids := func(r port.ListAlertsResponse) []uuid.UUID {
		var out []uuid.UUID
		for _, a := range r.Alerts {
			out = append(out, a.ID)
		}
		return out
	}
	list := func(req port.ListAlertsRequest) []uuid.UUID {
		t.Helper()
		req.TenantID = tenant
		resp, err := svc.ListAlerts(ctx, req)
		require.NoError(t, err)
		return ids(resp)
	}
	open := []port.AlertState{port.AlertStateFiring, port.AlertStateAcknowledged}
	assert.Equal(t, []uuid.UUID{a4, a2, a1}, list(port.ListAlertsRequest{States: open}),
		"открытые тревоги своей организации, новые первыми")
	assert.Equal(t, []uuid.UUID{a3, a2, a1}, list(port.ListAlertsRequest{DeviceID: d1}), "фильтр устройства, все состояния")
	assert.Equal(t, []uuid.UUID{a3, a2}, list(port.ListAlertsRequest{Range: port.TimeRange{
		From: base.Add(time.Hour), To: base.Add(3 * time.Hour)}}), "интервал полуоткрыт: [from, to)")
	assert.Equal(t, []uuid.UUID{a4}, list(port.ListAlertsRequest{SiteFilter: port.SiteFilter{SiteIDs: []uuid.UUID{site}}}))
	assert.Equal(t, []uuid.UUID{a4, a3, a2, a1}, list(port.ListAlertsRequest{
		SiteFilter: port.SiteFilter{SiteIDs: []uuid.UUID{site}, IncludeUnassigned: true}}), "и нераспределённые")
	assert.Empty(t, list(port.ListAlertsRequest{Kinds: []port.AlertKind{port.KindThresholdBreach}}))
	assert.Len(t, list(port.ListAlertsRequest{Kinds: []port.AlertKind{port.KindDeviceOffline}}), 4)

	page, err := svc.ListAlerts(ctx, port.ListAlertsRequest{TenantID: tenant, States: open, Page: port.PageRequest{Limit: 2}})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{a4, a2}, ids(page))
	require.Equal(t, a2.String(), page.Page.NextCursor)
	page, err = svc.ListAlerts(ctx, port.ListAlertsRequest{TenantID: tenant, States: open,
		Page: port.PageRequest{Limit: 2, Cursor: page.Page.NextCursor}})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{a1}, ids(page))
	assert.Empty(t, page.Page.NextCursor)

	got, err := svc.GetAlert(ctx, port.GetAlertRequest{AlertID: a3, TenantID: tenant})
	require.NoError(t, err)
	assert.Equal(t, port.AlertStateResolved, got.Alert.State)
	assert.Equal(t, port.ResolutionDeviceOnline, got.Alert.Resolution)
	assert.Equal(t, base.Add(3*time.Hour), got.Alert.ResolvedAt)
	_, err = svc.GetAlert(ctx, port.GetAlertRequest{AlertID: foreignAlert, TenantID: tenant})
	assert.True(t, apperr.Is(err, apperr.NotFound), "тревога чужой организации")
	_, err = svc.GetAlert(ctx, port.GetAlertRequest{AlertID: uuid.New(), TenantID: tenant})
	assert.True(t, apperr.Is(err, apperr.NotFound), "несуществующая тревога")

	_, err = svc.ListAlerts(ctx, port.ListAlertsRequest{TenantID: tenant, Page: port.PageRequest{Cursor: "x"}})
	assert.True(t, apperr.Is(err, apperr.BadRequest), "неразбираемый курсор")
	_, err = svc.ListAlerts(ctx, port.ListAlertsRequest{TenantID: tenant, Page: port.PageRequest{Limit: 201}})
	assert.True(t, apperr.Is(err, apperr.Invalid), "страница больше 200")
	_, err = svc.ListAlerts(ctx, port.ListAlertsRequest{TenantID: tenant, Range: port.TimeRange{From: base, To: base}})
	assert.True(t, apperr.Is(err, apperr.Invalid), "пустой интервал")
	_, err = svc.ListAlerts(ctx, port.ListAlertsRequest{})
	assert.True(t, apperr.Is(err, apperr.Invalid), "без организации")
}
