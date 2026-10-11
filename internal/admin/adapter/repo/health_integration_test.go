//go:build integration

package repo

import (
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/admin/app/health"
	"alveola/internal/admin/domain"
	"alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
)

// healthFixture — сводка состояния над базой теста с поддельными часами.
func healthFixture(t *testing.T) (*health.Service, *Health, *clock.Fake) {
	t.Helper()
	f := newFixture(t)
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Second))
	repo := NewHealth(f.pool)
	return health.New(repo, clk, "https://grafana.example/d/alveola-modules"), repo, clk
}

func alert(name, impact string) port.RecordPlatformAlertRequest {
	return port.RecordPlatformAlertRequest{
		AlertName: name, Severity: "critical",
		Summary: "Часть запросов завершается ошибкой.",
		Labels:  map[string]string{"alertname": name, "severity": "critical", port.StatusPageLabel: impact},
	}
}

// US-803: срабатывание оповещения со status_page открывает инцидент —
// повтор уведомления и вторая реплика не создают второго; завершение
// закрывает его; простой — длительность недоступности.
func TestHealth_US803_AlertLifecycle(t *testing.T) {
	t.Parallel()
	svc, _, clk := healthFixture(t)
	ctx := t.Context()
	started := clk.Now().Add(-30 * time.Minute)
	req := alert("AL-GW-AVAIL", "outage")
	req.StartedAt = started

	ids := make([]uuid.UUID, 4)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := svc.RecordPlatformAlert(ctx, req)
			assert.NoError(t, err)
			ids[i] = resp.IncidentID
		}()
	}
	wg.Wait()
	require.NotEqual(t, uuid.Nil, ids[0])
	for _, id := range ids {
		assert.Equal(t, ids[0], id, "одно оповещение — один инцидент")
	}

	st, err := svc.GetPlatformStatus(ctx, port.GetPlatformStatusRequest{})
	require.NoError(t, err)
	assert.Equal(t, port.StateMajorOutage, st.State)
	require.Len(t, st.Incidents, 1)
	assert.Equal(t, port.SeveritySev1, st.Incidents[0].Severity, "недоступность — Sev-1")
	assert.Nil(t, st.Incidents[0].ResolvedAt)
	assert.Equal(t, "https://grafana.example/d/alveola-modules", st.DashboardURL)

	resolved := clk.Now().Add(-10 * time.Minute)
	req.ResolvedAt = &resolved
	resp, err := svc.RecordPlatformAlert(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, ids[0], resp.IncidentID)

	st, err = svc.GetPlatformStatus(ctx, port.GetPlatformStatusRequest{})
	require.NoError(t, err)
	assert.Equal(t, port.StateOperational, st.State)
	require.Len(t, st.Incidents, 1, "завершённый за 7 суток остаётся в перечне")
	require.NotNil(t, st.Incidents[0].ResolvedAt)
	assert.WithinDuration(t, resolved, *st.Incidents[0].ResolvedAt, time.Second)
	assert.InDelta(t, 1-float64(20*time.Minute)/float64(domain.AvailabilityWindow), st.Availability30d, 1e-6)

	// Повтор уведомления о завершении — тот же инцидент, без второго.
	resp, err = svc.RecordPlatformAlert(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, ids[0], resp.IncidentID)

	// Новое срабатывание после завершения — новый инцидент.
	again := alert("AL-GW-AVAIL", "outage")
	again.StartedAt = clk.Now()
	resp, err = svc.RecordPlatformAlert(ctx, again)
	require.NoError(t, err)
	assert.NotEqual(t, ids[0], resp.IncidentID)
}

// Уведомление о завершении без уведомления о срабатывании (приложение
// было недоступно) — завершённый инцидент, один на оповещение и начало.
func TestHealth_ResolvedWithoutFiring(t *testing.T) {
	t.Parallel()
	svc, repo, clk := healthFixture(t)
	ctx := t.Context()
	req := alert("AL-ALERT-E2E", "degraded")
	req.StartedAt = clk.Now().Add(-2 * time.Hour)
	end := clk.Now().Add(-time.Hour)
	req.ResolvedAt = &end
	first, err := svc.RecordPlatformAlert(ctx, req)
	require.NoError(t, err)
	second, err := svc.RecordPlatformAlert(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, first.IncidentID, second.IncidentID)

	all, err := repo.Incidents(ctx, clk.Now().Add(-24*time.Hour))
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, domain.ImpactDegraded, all[0].Impact)
	assert.Equal(t, domain.SeveritySev2, all[0].Severity, "деградация — Sev-2 по умолчанию")
}

// Оповещение без status_page в сводку не попадает; неверное значение —
// apperr.Invalid; уровень и текст — из меток и аннотации.
func TestHealth_AlertFiltering(t *testing.T) {
	t.Parallel()
	svc, repo, clk := healthFixture(t)
	ctx := t.Context()

	internal := alert("AL-BACKUP-AGE", "")
	delete(internal.Labels, port.StatusPageLabel)
	resp, err := svc.RecordPlatformAlert(ctx, internal)
	require.NoError(t, err)
	assert.Equal(t, uuid.Nil, resp.IncidentID)

	bad := alert("AL-ALERT-E2E", "down")
	_, err = svc.RecordPlatformAlert(ctx, bad)
	assert.Equal(t, apperr.Invalid, apperr.KindOf(err))

	loss := alert("AL-INGEST-LOSS", "degraded")
	loss.Labels[port.IncidentSeverityLabel] = "sev1"
	loss.Summary = ""
	_, err = svc.RecordPlatformAlert(ctx, loss)
	require.NoError(t, err)
	all, err := repo.Incidents(ctx, clk.Now().Add(-time.Hour))
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, domain.SeveritySev1, all[0].Severity)
	assert.Equal(t, domain.DefaultSummary(domain.ImpactDegraded), all[0].Summary, "без public_summary — общий текст")
}

// Инцидент дежурного и окно обслуживания: объявление, отображение,
// завершение и отмена; повторное завершение — NotFound.
func TestHealth_ManualIncidentAndMaintenance(t *testing.T) {
	t.Parallel()
	svc, _, clk := healthFixture(t)
	ctx := t.Context()

	id, err := svc.OpenIncident(ctx, domain.SeveritySev2, domain.ImpactDegraded, "Задерживается доставка писем внешним провайдером.", time.Time{})
	require.NoError(t, err)
	st, err := svc.GetPlatformStatus(ctx, port.GetPlatformStatusRequest{})
	require.NoError(t, err)
	assert.Equal(t, port.StateDegraded, st.State)
	require.Len(t, st.Incidents, 1)
	assert.Equal(t, id, st.Incidents[0].IncidentID)

	require.NoError(t, svc.ResolveIncident(ctx, id, time.Time{}))
	assert.Equal(t, apperr.NotFound, apperr.KindOf(svc.ResolveIncident(ctx, id, time.Time{})))

	from := clk.Now().Add(-time.Minute)
	w, err := svc.AnnounceMaintenance(ctx, from, from.Add(time.Hour), "Обновление хранилища", true)
	require.NoError(t, err)
	assert.False(t, w.Exempt(), "объявлено задним числом — засчитывается")
	st, err = svc.GetPlatformStatus(ctx, port.GetPlatformStatusRequest{})
	require.NoError(t, err)
	assert.Equal(t, port.StateMaintenance, st.State)
	require.NotNil(t, st.Maintenance)
	assert.Equal(t, "Обновление хранилища", st.Maintenance.Description)
	assert.True(t, st.Maintenance.CriticalDeliveryPreserved)

	require.NoError(t, svc.CancelMaintenance(ctx, w.ID))
	assert.Equal(t, apperr.NotFound, apperr.KindOf(svc.CancelMaintenance(ctx, w.ID)))
	st, err = svc.GetPlatformStatus(ctx, port.GetPlatformStatusRequest{})
	require.NoError(t, err)
	assert.Equal(t, port.StateOperational, st.State)
	assert.Nil(t, st.Maintenance)

	_, err = svc.OpenIncident(ctx, domain.SeveritySev1, domain.ImpactOutage, "  ", time.Time{})
	assert.Equal(t, apperr.Invalid, apperr.KindOf(err))
}

// Рабочая роль удалять инциденты не может: история — основа доступности.
func TestHealth_AppRoleCannotDelete(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	conn := connect(t, f.db.AppDSN)
	_, err := conn.Exec(t.Context(), `DELETE FROM audit.platform_incidents`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "42501")
}
