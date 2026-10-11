package port

import (
	"github.com/google/uuid"

	"alveola/internal/platform/msgbus"
)

// События модуля (00-conventions.md, раздел 11.1): топик и состав полей —
// 06-data-contracts.md, раздел 3.4, JSON-теги — имена полей Avro-схемы.

// Топик и тип события смены состояния связи. Ключ партиционирования —
// «организация + устройство» (msgbus.PartitionKey): порядок OFFLINE и
// RECONNECT одного устройства сохраняется (10h/06, partitionKey).
const (
	TopicDeviceStatusChanged     = "device.status.changed.v1"
	EventTypeDeviceStatusChanged = "alveola.device.v1.DeviceStatusChanged"
)

// DeviceStatusChanged — тело события device.status.changed
// (DeviceStatusChanged.avsc). Потребитель — Monitoring & Rules: тревога
// о потере связи по HEARTBEAT_TIMEOUT, закрытие — по RECONNECT и
// DEVICE_UNBOUND (06, раздел 3.4; R0.7.7).
type DeviceStatusChanged struct {
	TenantID uuid.UUID `json:"tenant_id"`
	DeviceID uuid.UUID `json:"device_id"`
	// SiteID — площадка на момент смены; nil — нераспределено. Без неё
	// тревога создаётся без площадки, и оператор площадки её не получает
	// (FR-58).
	SiteID *uuid.UUID `json:"site_id"`
	// Status — ONLINE, OFFLINE (UNKNOWN и SENSOR_SILENT этим модулем на
	// R0 не публикуются).
	Status ConnectivityState `json:"status"`
	Reason StatusReason      `json:"reason"`
	// LastSeenAt — когда устройство замолчало (показывают пользователю);
	// ChangedAt — когда это обнаружено (от него считается бюджет доставки
	// оповещения, 10h/06).
	LastSeenAt msgbus.Millis `json:"last_seen_at"`
	ChangedAt  msgbus.Millis `json:"changed_at"`
}
