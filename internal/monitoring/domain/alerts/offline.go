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
// (DEVICE_ONLINE) или его отвязкой (DEVICE_UNBOUND).

// OfflineSeverity — критичность тревоги о потере связи. Правила за ней
// нет, а контракт критичности не задаёт; «предупреждение» — как у
// правила по умолчанию (R0.7.1): потеря связи — повод проверить
// устройство, а не признак опасного воздуха.
const OfflineSeverity = domain.SeverityWarning

// OfflineRepeatInterval — период напоминания по тревоге о потере связи.
// У неё нет правила, откуда берётся период; 10c/06 и 10c/11 задают
// «настройку организации, по умолчанию 60 минут». Настройки в модели
// организации ещё нет — действует умолчание.
const OfflineRepeatInterval = 60 * time.Minute

// NewOfflineAlert — тревога о потере связи устройства deviceID
// организации tenantID (площадка siteID на момент события), обнаруженной
// в момент at, с идентификатором id и номером события seq. Ключ
// подавления — с пустым сегментом правила: одна открытая тревога о
// потере связи на устройство.
func NewOfflineAlert(id, tenantID, deviceID, siteID uuid.UUID, seq int64, at time.Time) Alert {
	return Alert{
		ID:          id,
		TenantID:    tenantID,
		DeviceID:    deviceID,
		SiteID:      siteID,
		Kind:        KindDeviceOffline,
		State:       StateFiring,
		DedupKey:    DedupKey(tenantID, deviceID, uuid.Nil, KindDeviceOffline),
		Severity:    OfflineSeverity,
		Seq:         seq,
		TriggeredAt: at.UTC(),
	}
}
