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

// Топик и тип события смены состояния команды (R1.2.3). Потребитель —
// Device Identity: реестр хранит запрошенное и подтверждённое значения
// интервала как метаданные устройства и изменяет их по событию этого
// модуля (device_runtime.proto, комментарий сервиса;
// 06-data-contracts.md, раздел 3.4b). Ключ — «организация + устройство»:
// порядок команд одного устройства сохраняется.
const (
	TopicDeviceCommandChanged     = "device.command.changed.v1"
	EventTypeDeviceCommandChanged = "alveola.device.v1.DeviceCommandChanged"
)

// DeviceCommandChanged — тело события device.command.changed: команда
// принята (ACCEPTED), передана, применена, отклонена или истекла.
type DeviceCommandChanged struct {
	TenantID  uuid.UUID    `json:"tenant_id"`
	DeviceID  uuid.UUID    `json:"device_id"`
	CommandID uuid.UUID    `json:"command_id"`
	Kind      CommandKind  `json:"kind"`
	State     CommandState `json:"state"`
	// TelemetryIntervalSec — запрошенное значение (ACCEPTED) либо
	// применённое устройством (APPLIED).
	TelemetryIntervalSec int32 `json:"telemetry_interval_sec"`
	// FailureReason — причина отказа или истечения; nil — нет.
	FailureReason *string       `json:"failure_reason"`
	ChangedAt     msgbus.Millis `json:"changed_at"`
}
