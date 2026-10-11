// Package alertmanager — приём уведомлений Alertmanager (webhook_config,
// формат версии 4) на служебном слушателе: оповещения с меткой status_page
// становятся инцидентами сводки состояния платформы (FR-36, US-803;
// admin.proto, RecordPlatformAlert; C4 L4 10j/09,
// HandleAlertmanagerWebhook; R1.7.2).
//
// Источник — Alertmanager кластерного стека наблюдаемости (пространство
// имён observability): у вызова нет ни организации, ни оператора
// (admin.proto). Доступ к служебному порту ограничен NetworkPolicy чарта
// (networkPolicy.metricsFrom — пространство имён observability), запрос
// дополнительно несёт заранее выданный ключ (status.webhook_token,
// http_config.authorization Alertmanager): служебный порт открыт и подам
// брокера, и сводку, которую видят все клиенты, не должен менять никто,
// кроме Alertmanager.
package alertmanager

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
)

// Path — путь вебхука на служебном слушателе.
const Path = "/alertmanager/webhook"

// maxBody — предел тела уведомления: группа оповещений Alertmanager —
// килобайты; больше — не уведомление.
const maxBody = 1 << 20

// Message — уведомление Alertmanager (формат версии 4, нужные поля).
type Message struct {
	Version string  `json:"version"`
	Status  string  `json:"status"`
	Alerts  []Alert `json:"alerts"`
}

// Alert — оповещение уведомления.
type Alert struct {
	// Status — firing либо resolved.
	Status      string            `json:"status"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    time.Time         `json:"startsAt"`
	EndsAt      time.Time         `json:"endsAt"`
}

// Handler — обработчик вебхука над портом сводки; token — ожидаемый ключ
// в заголовке Authorization: Bearer.
func Handler(health port.PlatformHealth, token string, logger *slog.Logger) http.Handler {
	expected := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := []byte(r.Header.Get("Authorization"))
		if token == "" || subtle.ConstantTimeCompare(got, expected) != 1 {
			http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
			return
		}
		var msg Message
		dec := json.NewDecoder(io.LimitReader(r.Body, maxBody))
		if err := dec.Decode(&msg); err != nil || msg.Version != "4" {
			http.Error(w, "ожидается уведомление Alertmanager версии 4", http.StatusBadRequest)
			return
		}
		recorded := 0
		for _, a := range msg.Alerts {
			req := port.RecordPlatformAlertRequest{
				AlertName: a.Labels["alertname"],
				Severity:  a.Labels["severity"],
				Summary:   strings.TrimSpace(a.Annotations[port.PublicSummaryAnnotation]),
				Labels:    a.Labels,
				StartedAt: a.StartsAt,
			}
			if a.Status == "resolved" {
				at := a.EndsAt
				req.ResolvedAt = &at
			}
			resp, err := health.RecordPlatformAlert(r.Context(), req)
			if apperr.KindOf(err) == apperr.Invalid {
				// Ошибка в правиле (неверное значение метки) повтором не
				// исправится: оповещение пропускается, остальные пишутся.
				logger.WarnContext(r.Context(), "оповещение Alertmanager с неверными метками сводки пропущено",
					"alert", req.AlertName, "err", err)
				continue
			}
			if err != nil {
				// Ответ не 2xx — Alertmanager повторит уведомление целиком;
				// уже записанные оповещения повтор не дублирует.
				logger.ErrorContext(r.Context(), "оповещение Alertmanager не записано в сводку состояния",
					"alert", req.AlertName, "err", err)
				http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
				return
			}
			if resp.IncidentID != uuid.Nil {
				recorded++
			}
		}
		logger.InfoContext(r.Context(), "уведомление Alertmanager", "alerts", len(msg.Alerts), "incidents", recorded)
		w.WriteHeader(http.StatusNoContent)
	})
}
