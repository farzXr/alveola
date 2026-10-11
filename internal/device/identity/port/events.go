package port

import (
	"github.com/google/uuid"

	"alveola/internal/platform/msgbus"
)

// События модуля (00-conventions.md, раздел 11.1): топик и состав полей —
// 06-data-contracts.md, раздел 3, JSON-теги — имена полей Avro-схемы.

// Топик и тип события смены привязки (06-data-contracts.md, раздел 3.6).
// Ключ партиционирования — device_id, а не «организация + устройство»:
// порядок смен привязки одного устройства должен сохраняться и при
// переходе между организациями (06, раздел 3, таблица топиков).
const (
	TopicDeviceBindingChanged     = "device.binding.changed.v1"
	EventTypeDeviceBindingChanged = "alveola.device.v1.DeviceBindingChanged"
)

// BindingChangeKind — вид смены привязки (Avro-перечисление
// BindingChangeKind).
type BindingChangeKind string

// Виды смены привязки.
const (
	BindingUnknown      BindingChangeKind = "UNKNOWN"
	BindingBound        BindingChangeKind = "BOUND"
	BindingUnbound      BindingChangeKind = "UNBOUND"
	BindingForceRebound BindingChangeKind = "FORCE_REBOUND"
	BindingSiteAssigned BindingChangeKind = "SITE_ASSIGNED"
	BindingSiteDetached BindingChangeKind = "SITE_DETACHED"
	BindingSiteChanged  BindingChangeKind = "SITE_CHANGED"
)

// DeviceBindingChanged — тело события device.binding.changed
// (DeviceBindingChanged.avsc). Потребители: Telemetry Ingestion
// (инвалидация кэша разрешения), Device Runtime, Monitoring & Rules.
type DeviceBindingChanged struct {
	DeviceID   uuid.UUID         `json:"device_id"`
	ChangeKind BindingChangeKind `json:"change_kind"`
	// PreviousTenantID, CurrentTenantID — организации до и после;
	// nil — не привязано.
	PreviousTenantID *uuid.UUID `json:"previous_tenant_id"`
	CurrentTenantID  *uuid.UUID `json:"current_tenant_id"`
	PreviousSiteID   *uuid.UUID `json:"previous_site_id"`
	CurrentSiteID    *uuid.UUID `json:"current_site_id"`
	// BindingGeneration — номер привязки после смены.
	BindingGeneration  int64         `json:"binding_generation"`
	CertificateRevoked bool          `json:"certificate_revoked"`
	ChangedAt          msgbus.Millis `json:"changed_at"`
}
