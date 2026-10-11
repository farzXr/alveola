// Package alerts — тревога и ключ подавления повторов (C4 L4
// 10c/10-deduplicator.puml, 10c/00-alert-lifecycle.puml).
package alerts

import (
	"time"

	"github.com/google/uuid"

	"alveola/internal/monitoring/domain"
)

// Kind — вид тревоги; значения — alveola.common.v1.AlertKind без
// префикса.
type Kind string

// Виды тревог.
const (
	KindThresholdBreach Kind = "THRESHOLD_BREACH"
	KindDeviceOffline   Kind = "DEVICE_OFFLINE"
)

// State — состояние тревоги; значения — alveola.common.v1.AlertState без
// префикса.
type State string

// Состояния тревоги (жизненный цикл — R0.7.3).
const (
	StateFiring       State = "FIRING"
	StateAcknowledged State = "ACKNOWLEDGED"
	StateResolved     State = "RESOLVED"
)

// Resolution — основание закрытия тревоги; значения —
// alveola.common.v1.AlertResolution без префикса (00-domain-model.puml,
// Resolution).
type Resolution string

// Основания закрытия.
const (
	ResolutionRecoveryConfirmed Resolution = "RECOVERY_CONFIRMED"
	ResolutionManual            Resolution = "MANUAL"
	ResolutionDeviceOnline      Resolution = "DEVICE_ONLINE"
	ResolutionDeviceUnbound     Resolution = "DEVICE_UNBOUND"
	ResolutionRuleDeleted       Resolution = "RULE_DELETED"
)

// NewID — идентификатор новой тревоги (UUIDv7). Единственное место во
// всей системе, где он порождается (FR-22c; 10c/09, IDGenerator):
// Notifications, Gateway и клиент получают его готовым и своего не
// создают — иначе одна тревога существовала бы под двумя
// идентификаторами (US-508).
func NewID() (uuid.UUID, error) { return uuid.NewV7() }

// Alert — тревога (строка rules.alerts; сообщение Alert).
type Alert struct {
	// ID присваивает Monitoring & Rules и не переприсваивает (FR-22c).
	ID       uuid.UUID
	TenantID uuid.UUID
	DeviceID uuid.UUID
	// SiteID — площадка устройства на момент срабатывания (снимок,
	// FR-57); uuid.Nil — нераспределено.
	SiteID uuid.UUID
	// RuleID — правило; uuid.Nil — системная тревога (DEVICE_OFFLINE).
	RuleID   uuid.UUID
	Kind     Kind
	State    State
	DedupKey string
	Severity domain.Severity
	// Metric, Value, Threshold — снимки на момент срабатывания: правило
	// может быть изменено или удалено позже.
	Metric    domain.Metric
	Value     float64
	Threshold float64
	// Seq — номер события тревоги в alerts.events.
	Seq int64
	// RepeatIndex — 0 — первичное оповещение, >0 — напоминание.
	RepeatIndex int32
	TriggeredAt time.Time
	// AcknowledgedAt, AcknowledgedBy — подтверждение (FR-29); нулевые —
	// не подтверждена.
	AcknowledgedAt time.Time
	AcknowledgedBy uuid.UUID
	// ResolvedAt, Resolution — закрытие и его основание; нулевые —
	// открыта.
	ResolvedAt time.Time
	Resolution Resolution
	// ResolvedBy, ResolutionComment — закрывший вручную и его комментарий
	// (FR-22d, R1.6.1); нулевые у открытой и у закрытой автоматикой.
	ResolvedBy        uuid.UUID
	ResolutionComment string
	// OfflineReason — причина тревоги о потере связи (R1.2.5); пусто у
	// тревоги по правилу и у тревог, созданных до R1.2.5.
	OfflineReason OfflineReason
}

// DedupKey — ключ подавления повторной тревоги в формате контракта
// «tenant_id:device_id:rule_id:kind» (monitoring_rules.proto, Alert;
// 06-data-contracts.md, раздел 3.5). rule_id пуст для тревоги без
// правила. Ключ отвечает на вопрос «есть ли открытая тревога по этому
// правилу», а не «отправлено ли оповещение»: ключ идемпотентности
// доставки — (alert_id, repeat_index).
func DedupKey(tenantID, deviceID, ruleID uuid.UUID, kind Kind) string {
	rule := ""
	if ruleID != uuid.Nil {
		rule = ruleID.String()
	}
	return tenantID.String() + ":" + deviceID.String() + ":" + rule + ":" + string(kind)
}

// NewThresholdAlert — тревога нарушения порога правила rule значением
// value на устройстве deviceID (площадка siteID) в момент at, с
// идентификатором id и номером события seq.
func NewThresholdAlert(id uuid.UUID, rule domain.Rule, deviceID, siteID uuid.UUID, value float64, seq int64, at time.Time) Alert {
	return Alert{
		ID:          id,
		TenantID:    rule.TenantID,
		DeviceID:    deviceID,
		SiteID:      siteID,
		RuleID:      rule.ID,
		Kind:        KindThresholdBreach,
		State:       StateFiring,
		DedupKey:    DedupKey(rule.TenantID, deviceID, rule.ID, KindThresholdBreach),
		Severity:    rule.Severity,
		Metric:      rule.Metric,
		Value:       value,
		Threshold:   rule.Value,
		Seq:         seq,
		TriggeredAt: at.UTC(),
	}
}
