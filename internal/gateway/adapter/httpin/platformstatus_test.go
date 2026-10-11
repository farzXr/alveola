package httpin_test

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	adminport "alveola/internal/admin/port"
	adminmocks "alveola/internal/admin/port/mocks"
	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
)

func statusRequest(t *testing.T, health adminport.PlatformHealth) *httptest.ResponseRecorder {
	t.Helper()
	discard := slog.New(slog.DiscardHandler)
	h := httpin.NewPlatformStatus(health, problem.New(discard), discard).Public()["GET /api/v1/status"]
	require.NotNil(t, h, "маршрут GET /api/v1/status")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/status", http.NoBody))
	return rec
}

// GET /status (US-803): состояние, доступность за 30 суток, окно
// обслуживания и инциденты в форме PlatformStatus контракта.
func TestGetPlatformStatus(t *testing.T) {
	t.Parallel()
	health := adminmocks.NewPlatformHealth(t)
	msk := time.FixedZone("MSK", 3*3600)
	started := time.Date(2026, 10, 11, 13, 0, 0, 0, msk)
	resolved := started.Add(40 * time.Minute)
	open, closed := uuid.New(), uuid.New()
	health.EXPECT().GetPlatformStatus(mock.Anything, adminport.GetPlatformStatusRequest{}).Return(adminport.GetPlatformStatusResponse{
		State:           adminport.StateMajorOutage,
		Availability30d: 0.99875,
		Maintenance: &adminport.MaintenanceWindow{From: started.Add(72 * time.Hour), To: started.Add(73 * time.Hour),
			Description: "Обновление СУБД", CriticalDeliveryPreserved: true},
		Incidents: []adminport.PlatformIncident{
			{IncidentID: open, Severity: adminport.SeveritySev1, Summary: "Платформа недоступна.", StartedAt: started.Add(time.Hour)},
			{IncidentID: closed, Severity: adminport.SeveritySev2, Summary: "Задержка оповещений.", StartedAt: started, ResolvedAt: &resolved},
		},
		DashboardURL: "https://grafana.example/d/alveola-modules",
	}, nil).Once()

	rec := statusRequest(t, health)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.Equal(t, "public, max-age=30", rec.Header().Get("Cache-Control"))
	var got map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, "majorOutage", got["state"])
	assert.InDelta(t, 0.99875, got["availability30d"], 1e-6)
	assert.Equal(t, "https://grafana.example/d/alveola-modules", got["dashboardUrl"])
	assert.Equal(t, map[string]any{"from": "2026-10-14T10:00:00Z", "to": "2026-10-14T11:00:00Z",
		"description": "Обновление СУБД", "criticalDeliveryPreserved": true}, got["maintenanceWindow"], "время — в UTC")
	incidents, ok := got["incidents"].([]any)
	require.True(t, ok)
	require.Len(t, incidents, 2)
	assert.Equal(t, map[string]any{"id": open.String(), "severity": "sev1", "summary": "Платформа недоступна.",
		"startedAt": "2026-10-11T11:00:00Z"}, incidents[0], "открытый — без resolvedAt")
	second, ok := incidents[1].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "2026-10-11T10:40:00Z", second["resolvedAt"])
}

// Без инцидентов, окна и ссылки: incidents — пустой массив (обязательное
// поле), maintenanceWindow и dashboardUrl отсутствуют.
func TestGetPlatformStatus_Operational(t *testing.T) {
	t.Parallel()
	health := adminmocks.NewPlatformHealth(t)
	health.EXPECT().GetPlatformStatus(mock.Anything, mock.Anything).
		Return(adminport.GetPlatformStatusResponse{State: adminport.StateOperational, Availability30d: 1}, nil).Once()
	rec := statusRequest(t, health)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"state":"operational","availability30d":1,"incidents":[]}`, rec.Body.String())
}

// База недоступна — 503 (контракт объявляет его для операции), а не 500.
func TestGetPlatformStatus_Unavailable(t *testing.T) {
	t.Parallel()
	health := adminmocks.NewPlatformHealth(t)
	health.EXPECT().GetPlatformStatus(mock.Anything, mock.Anything).
		Return(adminport.GetPlatformStatusResponse{}, errors.New("соединение с базой разорвано")).Once()
	rec := statusRequest(t, health)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
}
