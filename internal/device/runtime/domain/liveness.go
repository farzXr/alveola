package domain

import (
	"hash/crc32"
	"time"

	"github.com/google/uuid"
)

// Порог и обход (NFR-PERF-3; C4 L4 10h/04-timeout-sweeper.puml):
// обнаружение потери связи — не позднее 90 с от последнего признака
// живости, а точность обнаружения равна сумме порога и периода обхода.
// Порог 85 с — три пропущенных признака живости по 30 с (FR-18a) минус
// запас на обход; 85 + 5 = 90 ровно. Прежние 90 + 10 давали в худшем
// случае 100 с.
const (
	HeartbeatTimeout = 85 * time.Second
	SweepInterval    = 5 * time.Second
	// DetectionBudget — обязательство NFR-PERF-3.
	DetectionBudget = 90 * time.Second
)

// ShardCount — число шардов индекса обхода. Фиксировано и не зависит от
// числа реплик: реплика берёт шарды, а не диапазон устройств, а
// шардирование по устройству, а не по организации, не даёт крупной
// организации перегрузить один шард (10h/03, Shard).
const ShardCount = 16

// ShardOf — шард устройства: crc32(device_id) mod ShardCount.
func ShardOf(id uuid.UUID) int {
	return int(crc32.ChecksumIEEE(id[:]) % ShardCount)
}

// Status — состояние связи устройства; значения — перечень DeviceStatus
// события device.status.changed (06-data-contracts.md, раздел 3.4).
// SENSOR_SILENT (молчание датчика при живой связи) — с отслеживанием по
// показаниям, после R0.
type Status string

// Состояния связи.
const (
	// StatusUnknown — сведений нет: устройство привязано, признака живости
	// ещё не было, либо хранилище состояний утрачено и засеяно заново.
	// Не то же, что OFFLINE: «нет данных» и «не отвечает» требуют
	// противоположных действий (10h/06).
	StatusUnknown Status = "UNKNOWN"
	StatusOnline  Status = "ONLINE"
	StatusOffline Status = "OFFLINE"
)

// Reason — причина смены состояния (StatusReason события). Остальные
// значения перечня — TENANT_SUSPENDED, SENSOR_TIMEOUT — появятся с
// источниками, которые их дают.
type Reason string

// Причины смены состояния.
const (
	ReasonUnknown Reason = "UNKNOWN"
	// ReasonHeartbeatTimeout — признака живости не было дольше порога:
	// владелец тревог создаёт тревогу о потере связи (FR-23).
	ReasonHeartbeatTimeout Reason = "HEARTBEAT_TIMEOUT"
	// ReasonReconnect — признак живости после «нет связи» или «нет
	// сведений»: открытая тревога о потере связи закрывается.
	ReasonReconnect Reason = "RECONNECT"
	// ReasonDeviceUnbound — устройство отвязано: оно снимается с
	// наблюдения, открытые тревоги закрываются, новых не будет (10h/02,
	// bindingChangeRule).
	ReasonDeviceUnbound Reason = "DEVICE_UNBOUND"
	// ReasonCleanDisconnect — устройство отключилось штатно (DISCONNECT:
	// перезагрузка, обновление прошивки; вебхук присутствия брокера,
	// R1.2.5): OFFLINE без тревоги, но не вне наблюдения — срок возврата
	// MaintenanceWindow (10h/04, cleanDisconnectRule).
	ReasonCleanDisconnect Reason = "CLEAN_DISCONNECT"
	// ReasonNotReturnedAfterMaintenance — штатно отключившееся устройство
	// не вернулось к сроку: тревога о потере связи с этой причиной.
	ReasonNotReturnedAfterMaintenance Reason = "NOT_RETURNED_AFTER_MAINTENANCE"
	// ReasonCertificateRevoked — организация отозвала сертификат
	// устройства, не отвязывая его (device.certificate.revoked, R1.6.2):
	// тревоги о потере связи нет, открытые тревоги устройства закрываются
	// (10c/06, reasonPolicy; FR-22e).
	ReasonCertificateRevoked Reason = "CERTIFICATE_REVOKED"
)

// MaintenanceWindow — срок возврата после штатного отключения (10h/04,
// cleanDisconnectRule: «плановое отключение и срок возврата (10 минут)»):
// перезагрузка и обновление прошивки (загрузка образа, самопроверка)
// укладываются в него с запасом.
const MaintenanceWindow = 10 * time.Minute

// PresenceKind — событие присутствия в брокере (PresenceEvent
// 06-data-contracts.md, раздел 3.3; 10h/01, PresenceKind).
type PresenceKind string

// События присутствия.
const (
	PresenceConnected            PresenceKind = "CONNECTED"
	PresenceDisconnectedClean    PresenceKind = "DISCONNECTED_CLEAN"
	PresenceDisconnectedAbnormal PresenceKind = "DISCONNECTED_ABNORMAL"
)

// DeviceRef — устройство и его принадлежность. Организация хранится в
// записи состояния: в признаке живости её нет (брокер знает только
// идентификатор клиента), а событие смены состояния обязано её
// содержать (10h/02, DeviceRef).
type DeviceRef struct {
	DeviceID uuid.UUID
	TenantID uuid.UUID
	// SiteID — площадка; uuid.Nil — нераспределено.
	SiteID uuid.UUID
}

// Liveness — запись состояния устройства.
type Liveness struct {
	Ref    DeviceRef
	Status Status
	Reason Reason
	// LastSeenAt — последний признак живости (по времени приёма);
	// нулевое — не было.
	LastSeenAt time.Time
	// ChangedAt — момент последней смены состояния; нулевое — не было.
	ChangedAt time.Time
}

// Transition — фактическая смена состояния, о которой публикуется
// device.status.changed. Публикуется ТОЛЬКО переход: признак живости
// каждые 30 с обновляет состояние, но не порождает события (10h/02,
// transitionOnly).
type Transition struct {
	Ref        DeviceRef
	From       Status
	To         Status
	Reason     Reason
	LastSeenAt time.Time
	ChangedAt  time.Time
}
