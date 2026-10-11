package alertmanager_test

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	"alveola/internal/admin/adapter/alertmanager"
	"alveola/internal/admin/port"
	"alveola/internal/admin/port/mocks"
	"alveola/internal/platform/apperr"
)

const token = "alertmanager-webhook-test-token-0123456789"

// Уведомление Alertmanager версии 4 (формат webhook_config): одно
// оповещение действует, другое завершено.
const message = `{
  "version": "4", "status": "firing", "receiver": "alveola-status",
  "alerts": [
    {"status": "firing",
     "labels": {"alertname": "AL-GW-AVAIL", "severity": "critical", "status_page": "outage"},
     "annotations": {"summary": "Клиентский API отвечает 5xx", "public_summary": " Платформа недоступна. "},
     "startsAt": "2026-10-11T10:00:00Z", "endsAt": "0001-01-01T00:00:00Z"},
    {"status": "resolved",
     "labels": {"alertname": "AL-ALERT-E2E", "severity": "critical", "status_page": "degraded"},
     "annotations": {"public_summary": "Тревоги регистрируются с задержкой."},
     "startsAt": "2026-10-11T09:00:00Z", "endsAt": "2026-10-11T09:30:00Z"}
  ]
}`

func post(t *testing.T, h http.Handler, auth, body string) int {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, alertmanager.Path, strings.NewReader(body))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func handler(t *testing.T, health port.PlatformHealth) http.Handler {
	t.Helper()
	return alertmanager.Handler(health, token, slog.New(slog.DiscardHandler))
}

// Каждое оповещение уведомления — RecordPlatformAlert: текст для клиентов —
// аннотация public_summary, завершённое — с ResolvedAt = endsAt.
func TestHandler_RecordsAlerts(t *testing.T) {
	t.Parallel()
	health := mocks.NewPlatformHealth(t)
	end := time.Date(2026, 10, 11, 9, 30, 0, 0, time.UTC)
	health.EXPECT().RecordPlatformAlert(mock.Anything, port.RecordPlatformAlertRequest{
		AlertName: "AL-GW-AVAIL", Severity: "critical", Summary: "Платформа недоступна.",
		Labels:    map[string]string{"alertname": "AL-GW-AVAIL", "severity": "critical", "status_page": "outage"},
		StartedAt: time.Date(2026, 10, 11, 10, 0, 0, 0, time.UTC),
	}).Return(port.RecordPlatformAlertResponse{IncidentID: uuid.New()}, nil).Once()
	health.EXPECT().RecordPlatformAlert(mock.Anything, port.RecordPlatformAlertRequest{
		AlertName: "AL-ALERT-E2E", Severity: "critical", Summary: "Тревоги регистрируются с задержкой.",
		Labels:    map[string]string{"alertname": "AL-ALERT-E2E", "severity": "critical", "status_page": "degraded"},
		StartedAt: time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC), ResolvedAt: &end,
	}).Return(port.RecordPlatformAlertResponse{IncidentID: uuid.New()}, nil).Once()

	assert.Equal(t, http.StatusNoContent, post(t, handler(t, health), "Bearer "+token, message))
}

// Без ключа или с чужим — 401, порт не вызывается; не уведомление — 400.
func TestHandler_RejectsForeignRequests(t *testing.T) {
	t.Parallel()
	health := mocks.NewPlatformHealth(t)
	h := handler(t, health)
	assert.Equal(t, http.StatusUnauthorized, post(t, h, "", message))
	assert.Equal(t, http.StatusUnauthorized, post(t, h, "Bearer чужой-ключ", message))
	assert.Equal(t, http.StatusUnauthorized, post(t, alertmanager.Handler(health, "", slog.New(slog.DiscardHandler)), "Bearer ", message),
		"пустой ключ конфигурации не открывает вебхук")
	assert.Equal(t, http.StatusBadRequest, post(t, h, "Bearer "+token, `{"version":"3","alerts":[]}`))
	assert.Equal(t, http.StatusBadRequest, post(t, h, "Bearer "+token, `не JSON`))
}

// Отказ хранилища — 503: Alertmanager повторит уведомление. Ошибка в
// метках правила повтором не исправится — оповещение пропускается.
func TestHandler_Failures(t *testing.T) {
	t.Parallel()
	health := mocks.NewPlatformHealth(t)
	health.EXPECT().RecordPlatformAlert(mock.Anything, mock.MatchedBy(func(r port.RecordPlatformAlertRequest) bool {
		return r.AlertName == "AL-GW-AVAIL"
	})).Return(port.RecordPlatformAlertResponse{}, apperr.Wrap(apperr.Invalid, errors.New("метка status_page"))).Once()
	health.EXPECT().RecordPlatformAlert(mock.Anything, mock.MatchedBy(func(r port.RecordPlatformAlertRequest) bool {
		return r.AlertName == "AL-ALERT-E2E"
	})).Return(port.RecordPlatformAlertResponse{}, errors.New("база недоступна")).Once()
	assert.Equal(t, http.StatusServiceUnavailable, post(t, handler(t, health), "Bearer "+token, message))
}
