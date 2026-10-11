//go:build integration

package bus_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/monitoring/adapter/repo"
	"alveola/internal/monitoring/app/rules"
	"alveola/internal/platform/msgbus"
)

// binding публикует device.binding.changed вида kind: устройство device
// организации tenant на площадке site (uuid.Nil — нераспределено) в
// момент at.
func (e *env) binding(t *testing.T, tenant, device uuid.UUID, kind deviceport.BindingChangeKind, site uuid.UUID, at time.Time) {
	t.Helper()
	ev := deviceport.DeviceBindingChanged{DeviceID: device, ChangeKind: kind, BindingGeneration: 1, ChangedAt: msgbus.At(at)}
	if kind == deviceport.BindingUnbound {
		ev.PreviousTenantID = &tenant
	} else {
		ev.CurrentTenantID = &tenant
	}
	if site != uuid.Nil {
		ev.CurrentSiteID = &site
	}
	e.publish(t, tenant, deviceport.TopicDeviceBindingChanged, deviceport.EventTypeDeviceBindingChanged,
		msgbus.PartitionKey(tenant, device), ev)
}

// waitBindings ждёт, пока потребитель monitoring.bindings обработает n
// событий.
func (e *env) waitBindings(t *testing.T, n int) {
	t.Helper()
	require.Eventually(t, func() bool {
		var done int
		require.NoError(t, e.admin.QueryRow(t.Context(), `
			SELECT count(*) FROM platform.bus_deliveries
			WHERE consumer = 'monitoring.bindings' AND status = 'PROCESSED'`).Scan(&done))
		return done >= n
	}, 20*time.Second, 100*time.Millisecond)
}

// siteOfAlerts — площадки тревог устройства по состоянию (NULL — пустая
// строка).
func (e *env) siteOfAlerts(t *testing.T, tenant, device uuid.UUID) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(t.Context(), `
			SELECT state, coalesce(site_id::text, '') FROM rules.alerts WHERE device_id = $1`, device)
		if err != nil {
			return err
		}
		var state, site string
		_, err = pgx.ForEachRow(rows, []any{&state, &site}, func() error {
			out[state] = site
			return nil
		})
		return err
	}))
	return out
}

// FR-57, R1.3.7 (сверка R0.10.6, G2-32): перенос устройства на площадку
// переносит его открытые тревоги (доступ следует за устройством), а
// закрытые сохраняют снимок; правило устройства получает площадку в
// области действия (effectiveSiteId) и попадает в отбор перечня по ней;
// событие старее записанного проекцию не откатывает; открепление —
// нераспределённое (правило в отбор по площадкам не попадает, FR-10a);
// отвязка удаляет проекцию.
func TestMonitoring_SiteChangeMovesOpenAlertsAndRules(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device, siteA, siteB := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	rule := e.rule(t, tenant, device)
	e.reading(t, tenant, device, 1200, false)
	require.Eventually(t, func() bool { return len(e.alertEvents()) == 1 }, 20*time.Second, 100*time.Millisecond)
	// Закрытая тревога — снимок прежней площадки (здесь — без площадки).
	_, err := e.admin.Exec(t.Context(), `
		INSERT INTO rules.alerts (alert_id, tenant_id, device_id, site_id, rule_id, kind, state, dedup_key, severity,
		                          metric, value, threshold, triggered_at, resolved_at, resolution, seq, repeat_index)
		SELECT gen_random_uuid(), tenant_id, device_id, NULL, rule_id, kind, 'RESOLVED', dedup_key || ':old', severity,
		       metric, value, threshold, triggered_at - interval '1 day', triggered_at - interval '23 hours', 'RECOVERY_CONFIRMED',
		       seq + 1000, 0
		FROM rules.alerts WHERE device_id = $1`, device)
	require.NoError(t, err)

	now := time.Now()
	e.binding(t, tenant, device, deviceport.BindingSiteAssigned, siteA, now)
	e.waitBindings(t, 1)
	sites := e.siteOfAlerts(t, tenant, device)
	assert.Equal(t, siteA.String(), sites["FIRING"], "открытая тревога следует за устройством")
	assert.Empty(t, sites["RESOLVED"], "закрытая сохраняет снимок")

	list := func(siteIDs ...uuid.UUID) []uuid.UUID {
		var out []uuid.UUID
		require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
			got, err := repo.New().ListRules(t.Context(), tx, rules.ListFilter{SiteIDs: siteIDs, Limit: 10})
			for _, r := range got {
				out = append(out, r.ID)
				assert.Equal(t, siteA, r.EffectiveSiteID)
			}
			return err
		}))
		return out
	}
	assert.Equal(t, []uuid.UUID{rule.ID}, list(siteA), "правило устройства — в отборе его площадки")
	assert.Empty(t, list(siteB))

	// Перенос на Б, затем запоздалое событие закрепления за А — не
	// откатывает.
	e.binding(t, tenant, device, deviceport.BindingSiteChanged, siteB, now.Add(time.Second))
	e.binding(t, tenant, device, deviceport.BindingSiteAssigned, siteA, now.Add(-time.Minute))
	e.waitBindings(t, 3)
	assert.Equal(t, siteB.String(), e.siteOfAlerts(t, tenant, device)["FIRING"])
	assert.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.device_sites WHERE device_id = $1 AND site_id = $2`,
		device, siteB))

	// Открепление — нераспределённое.
	e.binding(t, tenant, device, deviceport.BindingSiteDetached, uuid.Nil, now.Add(2*time.Second))
	e.waitBindings(t, 4)
	assert.Empty(t, e.siteOfAlerts(t, tenant, device)["FIRING"])
	assert.Empty(t, list(siteA, siteB), "правило нераспределённого устройства в отбор по площадкам не попадает")

	// Отвязка — проекции нет.
	e.binding(t, tenant, device, deviceport.BindingUnbound, uuid.Nil, now.Add(3*time.Second))
	e.waitBindings(t, 5)
	assert.Zero(t, e.count(t, tenant, `SELECT count(*) FROM rules.device_sites WHERE device_id = $1`, device))
}
