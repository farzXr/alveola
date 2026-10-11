package httpin

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"alveola/api"
	adminport "alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/httpx"
)

// PlatformStatus — сводка состояния платформы (getPlatformStatus,
// GET /status; FR-36, US-803; R1.7.2). Операция без аутентификации
// (security: [] контракта): страницу состояния открывают и до входа —
// клиент, у которого не работает вход, должен узнать, что проблема на
// стороне платформы. Поэтому обработчик — вне строгого сервера, как
// восстановление доступа (Options.Public); ограничение частоты —
// общее ведро анонимных путей (rateClasses, R1.3.11).
type PlatformStatus struct {
	health adminport.PlatformHealth
	pw     httpx.ProblemWriter
	logger *slog.Logger
}

// NewPlatformStatus возвращает обработчик над портом сводки модуля admin.
func NewPlatformStatus(health adminport.PlatformHealth, pw httpx.ProblemWriter, logger *slog.Logger) *PlatformStatus {
	if logger == nil {
		logger = slog.Default()
	}
	return &PlatformStatus{health: health, pw: pw, logger: logger}
}

// Public — маршрут операции для Options.Public.
func (h *PlatformStatus) Public() map[string]http.Handler {
	return map[string]http.Handler{
		http.MethodGet + " " + BaseURL + "/status": http.HandlerFunc(h.getPlatformStatus),
	}
}

// statusCacheAge — сколько секунд ответ можно держать в кэше браузера и
// промежуточных прокси: страница опрашивается всеми клиентами, а сводка
// меняется с инцидентом, то есть редко.
const statusCacheAge = "30"

// platformIncident — элемент PlatformStatus.incidents (тип элемента
// порождённой структуры безымянный, поэтому — тот же набор полей).
type platformIncident = struct {
	Id         string                              `json:"id"`
	ResolvedAt *time.Time                          `json:"resolvedAt,omitempty"`
	Severity   api.PlatformStatusIncidentsSeverity `json:"severity"`
	StartedAt  time.Time                           `json:"startedAt"`
	Summary    string                              `json:"summary"`
}

// stateNames — alveola.admin.v1.PlatformState → значение перечня
// PlatformStatus.state контракта.
var stateNames = map[adminport.PlatformState]api.PlatformStatusState{
	adminport.StateOperational: "operational",
	adminport.StateDegraded:    "degraded",
	adminport.StateMajorOutage: "majorOutage",
	adminport.StateMaintenance: "maintenance",
}

func (h *PlatformStatus) getPlatformStatus(w http.ResponseWriter, r *http.Request) {
	resp, err := h.health.GetPlatformStatus(r.Context(), adminport.GetPlatformStatusRequest{})
	if err != nil {
		// Сводка недоступна только при недоступной базе — 503 с
		// Retry-After, а не 500: контракт объявляет для операции 503.
		h.logger.ErrorContext(r.Context(), "сводка состояния платформы недоступна", "err", err)
		h.pw.Write(w, r, apperr.Wrap(apperr.Unavailable, err))
		return
	}
	body := api.PlatformStatus{
		State:           stateNames[resp.State],
		Availability30d: float32(resp.Availability30d),
		Incidents:       make([]platformIncident, 0, len(resp.Incidents)),
	}
	if resp.DashboardURL != "" {
		u := resp.DashboardURL
		body.DashboardUrl = &u
	}
	if m := resp.Maintenance; m != nil {
		body.MaintenanceWindow = &struct {
			CriticalDeliveryPreserved bool      `json:"criticalDeliveryPreserved"`
			Description               string    `json:"description"`
			From                      time.Time `json:"from"`
			To                        time.Time `json:"to"`
		}{CriticalDeliveryPreserved: m.CriticalDeliveryPreserved, Description: m.Description,
			From: m.From.UTC(), To: m.To.UTC()}
	}
	for _, i := range resp.Incidents {
		item := platformIncident{
			Id:        i.IncidentID.String(),
			Severity:  api.PlatformStatusIncidentsSeverity(strings.ToLower(string(i.Severity))),
			StartedAt: i.StartedAt.UTC(),
			Summary:   i.Summary,
		}
		if i.ResolvedAt != nil {
			at := i.ResolvedAt.UTC()
			item.ResolvedAt = &at
		}
		body.Incidents = append(body.Incidents, item)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age="+statusCacheAge)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		h.logger.WarnContext(r.Context(), "ответ сводки состояния не отправлен", "err", err)
	}
}
