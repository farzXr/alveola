package alerts

import (
	"time"

	"github.com/google/uuid"

	"alveola/internal/monitoring/domain"
)

// Тревога о потере связи (FR-23; 10c/00, offlineNote; 00-domain-model,
// offlineAlertRule) — отдельная ветвь жизненного цикла: у неё нет ни
// правила, ни выдержки, ни гистерезиса. Создаётся сразу по таймауту
// признака живости, закрывается возвратом устройства в сеть
// (DEVICE_ONLINE), его отвязкой или отзывом его сертификата
// (DEVICE_UNBOUND; FR-22e, R1.6.2).

// OfflineSeverity — критичность тревоги о потере связи. Правила за ней
// нет, а контракт критичности не задаёт; «предупреждение» — как у
// правила по умолчанию (R0.7.1): потеря связи — повод проверить
// устройство, а не признак опасного воздуха.
const OfflineSeverity = domain.SeverityWarning

// OfflineRepeatInterval — период напоминания по тревоге о потере связи.
// У неё нет правила, откуда берётся период; 10c/06 и 10c/11 задают
// «настройку организации, по умолчанию 60 минут». Настройки в модели
// организации нет, и R1.6.2 закрепил постоянную: поле организации и
// операция его изменения в контракт R1 не входят (10c/06,
// offlineRepeatRule).
const OfflineRepeatInterval = 60 * time.Minute

// OfflineReason — причина тревоги о потере связи (StatusReason события
// device.status.changed, на котором она создана; R1.2.5): без неё
// оповещение «потеря связи» не отличало бы отказ после обновления
// прошивки от обрыва.
type OfflineReason string

// Причины тревоги о потере связи.
const (
	// OfflineHeartbeatTimeout — признака живости не было дольше порога.
	OfflineHeartbeatTimeout OfflineReason = "HEARTBEAT_TIMEOUT"
	// OfflineNotReturned — устройство отключилось штатно (перезагрузка,
	// обновление прошивки) и не вернулось к сроку.
	OfflineNotReturned OfflineReason = "NOT_RETURNED_AFTER_MAINTENANCE"
)

// NewOfflineAlert — тревога о потере связи устройства deviceID
// организации tenantID (площадка siteID на момент события), обнаруженной
// в момент at, с идентификатором id и номером события seq. Ключ
// подавления — с пустым сегментом правила: одна открытая тревога о
// потере связи на устройство.
func NewOfflineAlert(id, tenantID, deviceID, siteID uuid.UUID, seq int64, at time.Time, reason OfflineReason) Alert {
	return Alert{
		ID:            id,
		TenantID:      tenantID,
		DeviceID:      deviceID,
		SiteID:        siteID,
		Kind:          KindDeviceOffline,
		State:         StateFiring,
		DedupKey:      DedupKey(tenantID, deviceID, uuid.Nil, KindDeviceOffline),
		Severity:      OfflineSeverity,
		Seq:           seq,
		TriggeredAt:   at.UTC(),
		OfflineReason: reason,
	}
}
