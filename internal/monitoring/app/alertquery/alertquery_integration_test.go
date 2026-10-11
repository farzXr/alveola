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

// ListAlerts (R0.6.7, в объёме текущих показаний): тревоги своей
// организации по возрастанию идентификатора с фильтрами состояния и
// устройства и постраничным курсором; тревоги другой организации не
// видны (RLS схемы rules).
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

	tenant, foreign, d1, d2 := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	seq := int64(0)
	insert := func(tenant, device uuid.UUID, state string) uuid.UUID {
		t.Helper()
		id := uuid.Must(uuid.NewV7())
		seq++
		resolvedAt, resolution := any(nil), any(nil)
		if state == "RESOLVED" {
			resolvedAt, resolution = time.Now().UTC(), "MANUAL"
		}
		_, err := admin.Exec(ctx, `
			INSERT INTO rules.alerts (alert_id, tenant_id, device_id, kind, state, resolution, dedup_key, severity,
			                          seq, triggered_at, resolved_at)
			VALUES ($1, $2, $3, 'DEVICE_OFFLINE', $4, $5, $6, 'WARNING', $7, now(), $8)`,
			id, tenant, device, state, resolution, tenant.String()+":"+device.String()+"::"+id.String(), seq, resolvedAt)
		require.NoError(t, err)
		return id
	}
	a1 := insert(tenant, d1, "FIRING")
	a2 := insert(tenant, d1, "ACKNOWLEDGED")
	insert(tenant, d1, "RESOLVED")
	a4 := insert(tenant, d2, "FIRING")
	insert(foreign, d1, "FIRING")

	svc := alertquery.New(pool, repo.New())
	open := []port.AlertState{port.AlertStateFiring, port.AlertStateAcknowledged}
	resp, err := svc.ListAlerts(ctx, port.ListAlertsRequest{TenantID: tenant, States: open})
	require.NoError(t, err)
	ids := func(r port.ListAlertsResponse) []uuid.UUID {
		var out []uuid.UUID
		for _, a := range r.Alerts {
			out = append(out, a.ID)
		}
		return out
	}
	assert.Equal(t, []uuid.UUID{a1, a2, a4}, ids(resp), "открытые тревоги своей организации")
	assert.Empty(t, resp.Page.NextCursor)
	assert.Equal(t, d1, resp.Alerts[0].DeviceID)
	assert.Equal(t, port.AlertStateFiring, resp.Alerts[0].State)
	assert.Equal(t, tenant, resp.Alerts[0].TenantID)

	resp, err = svc.ListAlerts(ctx, port.ListAlertsRequest{TenantID: tenant, DeviceID: d1})
	require.NoError(t, err)
	assert.Len(t, resp.Alerts, 3, "фильтр устройства, все состояния")

	page, err := svc.ListAlerts(ctx, port.ListAlertsRequest{TenantID: tenant, States: open, Page: port.PageRequest{Limit: 2}})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{a1, a2}, ids(page))
	require.Equal(t, a2.String(), page.Page.NextCursor)
	page, err = svc.ListAlerts(ctx, port.ListAlertsRequest{TenantID: tenant, States: open,
		Page: port.PageRequest{Limit: 2, Cursor: page.Page.NextCursor}})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{a4}, ids(page))
	assert.Empty(t, page.Page.NextCursor)

	_, err = svc.ListAlerts(ctx, port.ListAlertsRequest{TenantID: tenant, Page: port.PageRequest{Cursor: "x"}})
	assert.True(t, apperr.Is(err, apperr.BadRequest), "неразбираемый курсор")
	_, err = svc.ListAlerts(ctx, port.ListAlertsRequest{TenantID: tenant, Page: port.PageRequest{Limit: 201}})
	assert.True(t, apperr.Is(err, apperr.Invalid), "страница больше 200")
	_, err = svc.ListAlerts(ctx, port.ListAlertsRequest{})
	assert.True(t, apperr.Is(err, apperr.Invalid), "без организации")
}
