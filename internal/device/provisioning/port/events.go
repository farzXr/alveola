package port

import (
	"github.com/google/uuid"

	"alveola/internal/platform/msgbus"
)

// События модуля (00-conventions.md, раздел 11.1): топик и состав полей —
// 06-data-contracts.md, раздел 3, JSON-теги — имена полей Avro-схемы.

// Топик и тип события отзыва сертификата без смены привязки
// (06-data-contracts.md, раздел 3.6a; R1.6.2). Ключ партиционирования —
// «организация + устройство», как у device.status.changed: событие
// относится к устройству в организации.
const (
	TopicDeviceCertificateRevoked     = "device.certificate.revoked.v1"
	EventTypeDeviceCertificateRevoked = "alveola.device.v1.DeviceCertificateRevoked"
)

// DeviceCertificateRevoked — тело события device.certificate.revoked
// (DeviceCertificateRevoked.avsc): организация отозвала сертификаты
// своего устройства, не отвязывая его (revokeDeviceCertificateByReason —
// скомпрометирован, утерян, выведен из эксплуатации). Записывается в
// devices.outbox в одной транзакции с отметкой отзыва в реестре.
// Потребители: Device Runtime (OFFLINE с причиной CERTIFICATE_REVOKED —
// открытые тревоги устройства закрываются, FR-22e) и Device Identity
// (COMPROMISED — устройство заблокировано, T-18c). Отзыв при отвязке,
// перепривязке и удалении организации события не порождает — его
// порождает смена привязки; плановая ротация (SUPERSEDED) — тоже нет
// (TC-FR17c-02).
type DeviceCertificateRevoked struct {
	DeviceID uuid.UUID `json:"device_id"`
	TenantID uuid.UUID `json:"tenant_id"`
	// Reason — COMPROMISED, LOST или DECOMMISSIONED (RevocationReason без
	// префикса).
	Reason string `json:"reason"`
	// RevokedSerials — серийные номера отозванных сертификатов (hex).
	RevokedSerials []string `json:"revoked_serials"`
	// RequestedByUserID — пользователь организации, запросивший отзыв
	// (актор USER): по событию журнал действий организации (ACTIVITY_LOG,
	// R2.7.1) запишет действие; nil — автоматика.
	RequestedByUserID *uuid.UUID    `json:"requested_by_user_id"`
	RevokedAt         msgbus.Millis `json:"revoked_at"`
}
