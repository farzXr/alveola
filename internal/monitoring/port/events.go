package port

import (
	"github.com/google/uuid"

	"alveola/internal/platform/msgbus"
)

// События модуля (00-conventions.md, раздел 11.1): топик и состав полей —
// 06-data-contracts.md, раздел 3.5, JSON-теги — имена полей Avro-схемы
// AlertEvent.
//
// Топик один для всех событий тревоги (union-схема): порядок событий
// одной тревоги гарантирует ключ партиционирования alert_id, а вариант
// тела определяется заголовком event_type (msgbus.Event.Type) без разбора
// тела.
const TopicAlertEvents = "alerts.events.v1"

// Типы событий topic alerts.events — варианты union-схемы AlertEvent
// (06-data-contracts.md, раздел 3.5): срабатывание и напоминание
// (AlertTriggered, repeat_index > 0 — напоминание) и смена состояния
// (AlertStateChanged: подтверждение и закрытие, R0.7.3).
const (
	EventTypeAlertTriggered    = "alveola.alert.v1.AlertTriggered"
	EventTypeAlertStateChanged = "alveola.alert.v1.AlertStateChanged"
)

// Значения перечислений тела (Avro-перечисления AlertKind, AlertSeverity,
// AlertMetric).
const (
	AlertKindThresholdBreach = "THRESHOLD_BREACH"
	AlertKindDeviceOffline   = "DEVICE_OFFLINE"

	SeverityInfo     = "INFO"
	SeverityWarning  = "WARNING"
	SeverityCritical = "CRITICAL"

	MetricCO2PPM       = "CO2_PPM"
	MetricTemperatureC = "TEMPERATURE_C"
	MetricHumidityPct  = "HUMIDITY_PCT"
	MetricAQI          = "AQI"
)

// AlertTriggeredEvent — тело события alerts.events с вариантом
// AlertTriggered (AlertEvent.avsc). Потребитель — Notifications (R0.3.6).
//
// Ключ идемпотентности доставки — пара (alert_id, payload.repeat_index), а
// не dedup_key (06, раздел 3.5); событие с seq меньше уже обработанного
// для той же тревоги потребитель отбрасывает.
type AlertTriggeredEvent struct {
	AlertID    uuid.UUID      `json:"alert_id"`
	TenantID   uuid.UUID      `json:"tenant_id"`
	Seq        int64          `json:"seq"`
	OccurredAt msgbus.Millis  `json:"occurred_at"`
	Payload    AlertTriggered `json:"payload"`
}

// AlertTriggered — вариант тела: срабатывание или напоминание.
type AlertTriggered struct {
	DeviceID uuid.UUID `json:"device_id"`
	// SiteID — площадка на момент срабатывания (снимок); nil —
	// устройство нераспределено. Отбор получателей — по ТЕКУЩЕЙ площадке
	// (authorization-model.md, раздел 1.1).
	SiteID *uuid.UUID `json:"site_id"`
	// RuleID — правило; nil — системная тревога (потеря связи).
	RuleID   *uuid.UUID `json:"rule_id"`
	Kind     string     `json:"kind"`
	Severity string     `json:"severity"`
	// Metric, Value, Threshold — снимки на момент срабатывания; nil у
	// тревоги без правила.
	Metric    *string  `json:"metric"`
	Value     *float64 `json:"value"`
	Threshold *float64 `json:"threshold"`
	// DedupKey — tenant_id:device_id:rule_id:kind.
	DedupKey string `json:"dedup_key"`
	// RepeatIndex — 0 — первичное оповещение, >0 — напоминание (R0.7.4).
	RepeatIndex int32 `json:"repeat_index"`
	// OfflineReason — причина тревоги о потере связи (R1.2.5):
	// HEARTBEAT_TIMEOUT или NOT_RETURNED_AFTER_MAINTENANCE; nil у тревоги
	// по правилу. Поле добавлено в конец с умолчанием null — совместимо
	// (06-data-contracts.md, раздел 6.1).
	OfflineReason *string `json:"offline_reason"`
}

// AlertStateChangedEvent — тело события alerts.events с вариантом
// AlertStateChanged (AlertEvent.avsc): тревога подтверждена или закрыта.
// Потребитель — Notifications: отмена незавершённых доставок по
// подтверждению, уведомление о закрытии (R0.8.4). Номер seq больше
// номеров всех прежних событий той же тревоги: переигранное
// AlertTriggered с меньшим seq потребитель отбрасывает (SeqGuard).
type AlertStateChangedEvent struct {
	AlertID    uuid.UUID         `json:"alert_id"`
	TenantID   uuid.UUID         `json:"tenant_id"`
	Seq        int64             `json:"seq"`
	OccurredAt msgbus.Millis     `json:"occurred_at"`
	Payload    AlertStateChanged `json:"payload"`
}

// AlertStateChanged — вариант тела: новое состояние, основание закрытия
// и актор перехода. Значения — строками перечислений порта:
// string(AlertStateResolved), string(ResolutionRuleDeleted),
// string(ActorSystem).
type AlertStateChanged struct {
	// State — ACKNOWLEDGED или RESOLVED.
	State string `json:"state"`
	// Resolution — основание закрытия; nil, если State не RESOLVED.
	Resolution *string `json:"resolution"`
	// ActorType — SYSTEM, USER или PLATFORM_OPERATOR.
	ActorType string `json:"actor_type"`
	// ActorID — пользователь; nil при ActorType = SYSTEM.
	ActorID *uuid.UUID `json:"actor_id"`
}

// TopicRulesChanged — топик изменений правил (06-data-contracts.md,
// раздел 3.7f; R2.5.4): проекция правил Tenant Management.
const TopicRulesChanged = "rules.changed.v1"

// EventTypeRulesChanged — тип события (заголовок конверта).
const EventTypeRulesChanged = "alveola.rules.v1.RulesChanged"

// Виды изменения правила (RuleChange).
const (
	RuleCreated = "CREATED"
	RuleUpdated = "UPDATED"
	RuleDeleted = "DELETED"
)

// RulesChanged — тело события rules.changed (RulesChanged.avsc).
type RulesChanged struct {
	RuleID   uuid.UUID `json:"rule_id"`
	TenantID uuid.UUID `json:"tenant_id"`
	Change   string    `json:"change"`
	// DeviceID — устройство правила устройства; nil у правила площадки и
	// в событии удаления (удаление правило не читает).
	DeviceID *uuid.UUID `json:"device_id"`
	// SiteID — площадка правила площадки.
	SiteID    *uuid.UUID    `json:"site_id"`
	Enabled   bool          `json:"enabled"`
	ChangedAt msgbus.Millis `json:"changed_at"`
}
