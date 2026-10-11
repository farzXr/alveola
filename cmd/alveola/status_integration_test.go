//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// statusJSON — ответ GET /api/v1/status.
type statusJSON struct {
	State             string  `json:"state"`
	Availability30d   float64 `json:"availability30d"`
	MaintenanceWindow *struct {
		Description               string `json:"description"`
		CriticalDeliveryPreserved bool   `json:"criticalDeliveryPreserved"`
	} `json:"maintenanceWindow"`
	Incidents []struct {
		ID         string     `json:"id"`
		Severity   string     `json:"severity"`
		Summary    string     `json:"summary"`
		ResolvedAt *time.Time `json:"resolvedAt"`
	} `json:"incidents"`
	DashboardURL *string `json:"dashboardUrl"`
}

func platformStatus(t *testing.T, base string) statusJSON {
	t.Helper()
	resp, err := http.Get(base + "/api/v1/status") //nolint:noctx // тест
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // тест
	require.Equal(t, http.StatusOK, resp.StatusCode, "сводка доступна без входа")
	var s statusJSON
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&s))
	return s
}

func alertmanagerNotify(t *testing.T, ops, token, body string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+ops+"/alertmanager/webhook", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // тест
	return resp.StatusCode
}

// US-803: клиент без входа видит состояние платформы, фактическую
// доступность за 30 суток и открытые инциденты. Инцидент открывает и
// закрывает уведомление Alertmanager на служебном слушателе (оповещение с
// status_page) либо дежурный подкомандой alveola status; окно
// обслуживания объявляет дежурный.
func TestServe_US803_PlatformStatus(t *testing.T) {
	a := setEnv(t)
	const token = "serve-test-alertmanager-webhook-token-0001"
	t.Setenv("ALVEOLA_STATUS__WEBHOOK_TOKEN", token)
	t.Setenv("ALVEOLA_STATUS__DASHBOARD_URL", "https://grafana.example/d/alveola-modules")
	done := startRun(t, a)
	t.Cleanup(func() {
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(20 * time.Second):
			t.Error("приложение не остановилось")
		}
	})
	base := "http://" + a.public

	s := platformStatus(t, base)
	assert.Equal(t, "operational", s.State)
	assert.InDelta(t, 1.0, s.Availability30d, 0)
	assert.Empty(t, s.Incidents)
	require.NotNil(t, s.DashboardURL)
	assert.Equal(t, "https://grafana.example/d/alveola-modules", *s.DashboardURL)

	// Недоступность из оповещения: срабатывание 20 минут назад.
	started := time.Now().UTC().Add(-20 * time.Minute).Format(time.RFC3339)
	firing := `{"version":"4","status":"firing","alerts":[{"status":"firing",
		"labels":{"alertname":"AL-AUTHZ-AVAIL","severity":"critical","status_page":"outage"},
		"annotations":{"public_summary":"Часть запросов к платформе завершается ошибкой."},
		"startsAt":"` + started + `","endsAt":"0001-01-01T00:00:00Z"},
		{"status":"firing","labels":{"alertname":"AL-BACKUP-AGE","severity":"critical"},
		"annotations":{},"startsAt":"` + started + `","endsAt":"0001-01-01T00:00:00Z"}]}`
	assert.Equal(t, http.StatusUnauthorized, alertmanagerNotify(t, a.ops, "чужой-ключ", firing))
	require.Equal(t, http.StatusNoContent, alertmanagerNotify(t, a.ops, token, firing))
	require.Equal(t, http.StatusNoContent, alertmanagerNotify(t, a.ops, token, firing), "повтор уведомления")

	s = platformStatus(t, base)
	assert.Equal(t, "majorOutage", s.State)
	require.Len(t, s.Incidents, 1, "оповещение без status_page клиенту не показывается; повтор — тот же инцидент")
	assert.Equal(t, "sev1", s.Incidents[0].Severity)
	assert.Equal(t, "Часть запросов к платформе завершается ошибкой.", s.Incidents[0].Summary)
	assert.Less(t, s.Availability30d, 1.0)

	resolved := `{"version":"4","status":"resolved","alerts":[{"status":"resolved",
		"labels":{"alertname":"AL-AUTHZ-AVAIL","severity":"critical","status_page":"outage"},
		"annotations":{"public_summary":"Часть запросов к платформе завершается ошибкой."},
		"startsAt":"` + started + `","endsAt":"` + time.Now().UTC().Format(time.RFC3339) + `"}]}`
	require.Equal(t, http.StatusNoContent, alertmanagerNotify(t, a.ops, token, resolved))
	s = platformStatus(t, base)
	assert.Equal(t, "operational", s.State)
	require.Len(t, s.Incidents, 1, "завершённый — в перечне 7 суток")
	assert.NotNil(t, s.Incidents[0].ResolvedAt)
	assert.InDelta(t, 1-float64(20*time.Minute)/float64(30*24*time.Hour), s.Availability30d, 1e-5)

	// Инцидент дежурного и окно обслуживания — подкомандой.
	var out bytes.Buffer
	require.NoError(t, run(context.Background(), []string{"status", "incident", "open", "--severity", "sev2",
		"--impact", "degraded", "--summary", "Задерживается доставка писем."}, &out))
	id := regexp.MustCompile(`incident_id: (\S+)`).FindStringSubmatch(out.String())
	require.NotNil(t, id, out.String())
	s = platformStatus(t, base)
	assert.Equal(t, "degraded", s.State)
	require.Len(t, s.Incidents, 2)
	assert.Equal(t, id[1], s.Incidents[0].ID, "новые первыми")

	out.Reset()
	from := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	to := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	require.NoError(t, run(context.Background(), []string{"status", "maintenance", "announce", "--from", from, "--to", to,
		"--description", "Обновление хранилища"}, &out))
	assert.Contains(t, out.String(), "counted_as_downtime: true", "объявлено не за 72 часа")
	s = platformStatus(t, base)
	assert.Equal(t, "maintenance", s.State)
	require.NotNil(t, s.MaintenanceWindow)
	assert.True(t, s.MaintenanceWindow.CriticalDeliveryPreserved)

	require.NoError(t, run(context.Background(), []string{"status", "incident", "resolve", "--id", id[1]}, io.Discard))
	err := run(context.Background(), []string{"status", "incident", "resolve", "--id", id[1]}, io.Discard)
	require.Error(t, err, "повторное завершение")
	out.Reset()
	require.NoError(t, run(context.Background(), []string{"status", "show"}, &out))
	assert.Contains(t, out.String(), "state: MAINTENANCE")
}
