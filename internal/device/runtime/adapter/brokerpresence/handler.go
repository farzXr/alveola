// Package brokerpresence — вебхук присутствия устройства в брокере
// (R1.2.5; C4 L4 10h/01, Presence Consumer; 06-data-contracts.md, раздел
// 3.3): EMQX вызывает POST /broker/presence служебного слушателя на
// каждое подключение и отключение клиента (правило device_presence в
// deploy/emqx/emqx.conf). На R0–R1 Kafka нет, и вебхук заменяет поток
// device.presence: тело — поля события правила, а не DevicePresence.avsc.
package brokerpresence

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"alveola/internal/device/runtime/domain"
)

// Path — маршрут вебхука на служебном слушателе.
const Path = "/broker/presence"

// maxBody — тело события: пять коротких полей.
const maxBody = 4 << 10

// Tracker — обработка присутствия (liveness.Tracker).
type Tracker interface {
	OnPresence(ctx context.Context, id uuid.UUID, kind domain.PresenceKind, at time.Time) error
}

// Event — тело вызова: поля, выбранные правилом device_presence
// (event, clientid, reason, timestamp, node).
type Event struct {
	// Event — client.connected либо client.disconnected.
	Event    string `json:"event"`
	ClientID string `json:"clientid"`
	// Reason — причина отключения EMQX: normal — устройство отправило
	// DISCONNECT и дождалось закрытия брокером; ssl_closed, tcp_closed —
	// устройство закрыло соединение само; keepalive_timeout, kicked,
	// takenover, discarded, ошибки сокета — потеря связи либо вытеснение.
	Reason string `json:"reason"`
	// Timestamp — момент события, мс UTC (часы брокера).
	Timestamp int64  `json:"timestamp"`
	Node      string `json:"node"`
}

// cleanReasons — причины отключения EMQX, при которых соединение закрыло
// само устройство. Не только normal: после DISCONNECT брокер 5.8.6
// закрывает соединение лишь через ~1 с, а ESP-MQTT (esp_mqtt_client_stop)
// закрывает его раньше, и брокер называет такое отключение ssl_closed.
// Потеря связи (питание, Wi-Fi) соединение со стороны устройства не
// закрывает — её брокер обнаруживает по keepalive_timeout или ошибке
// сокета. Цена ошибки — тревога через 10 минут вместо 85 секунд у
// устройства, закрывшего соединение и не вернувшегося.
var cleanReasons = map[string]bool{"normal": true, "ssl_closed": true, "tcp_closed": true}

// Kind — вид события присутствия; false — событие не о присутствии.
func (e Event) Kind() (domain.PresenceKind, bool) {
	switch e.Event {
	case "client.connected":
		return domain.PresenceConnected, true
	case "client.disconnected":
		if cleanReasons[e.Reason] {
			return domain.PresenceDisconnectedClean, true
		}
		return domain.PresenceDisconnectedAbnormal, true
	}
	return "", false
}

// Handler — вебхук. Подключения сервисов (идентификатор клиента не UUID)
// и непривязанных устройств пропускаются: 204, повторять нечего. Отказ
// хранилища или базы — 503: действие брокера повторит вызов из своего
// буфера, а обработка идемпотентна (повтор события ничего не меняет).
func Handler(tr Tracker, logger *slog.Logger) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		var e Event
		if err != nil || len(raw) > maxBody || json.Unmarshal(raw, &e) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		kind, ok := e.Kind()
		id, idErr := uuid.Parse(e.ClientID)
		if !ok || idErr != nil || e.Timestamp <= 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		at := time.UnixMilli(e.Timestamp).UTC()
		if err := tr.OnPresence(r.Context(), id, kind, at); err != nil {
			logger.WarnContext(r.Context(), "присутствие: событие не учтено", "device_id", id, "kind", string(kind), "err", err)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		logger.DebugContext(r.Context(), "присутствие", "device_id", id, "kind", string(kind), "reason", e.Reason, "node", e.Node)
		w.WriteHeader(http.StatusNoContent)
	})
}
