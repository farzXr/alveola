package port

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// DeviceProvisioning — входящий порт модуля:
// alveola.deviceidentity.v1.DeviceProvisioningService (00-conventions.md,
// раздел 2.2). На R0–R1 его реализует internal/device/provisioning/app.
// Service внутри процесса, на R2 — gRPC-клиент того же сервиса.
//
// Объявлены только реализованные методы: ротацию (RotateCertificate)
// добавит R1.1.6.
type DeviceProvisioning interface {
	// IssueCertificate — первичный выпуск операционного сертификата по
	// запросу устройства, предъявившего заводской сертификат (FR-13).
	// Отказы — виды apperr: запрос на сертификат неверен — Invalid (поле
	// /csr); устройства нет в реестре — Unauthenticated; устройство
	// заблокировано либо заводской сертификат запрещён — Forbidden;
	// повторный выпуск для привязанного устройства — Conflict;
	// удостоверяющий центр недоступен — Unavailable.
	IssueCertificate(ctx context.Context, req IssueCertificateRequest) (IssueCertificateResponse, error)
	// RevokeCertificate — отзыв (FR-17a, NFR-SEC-5; 10f/04): запись в
	// список отзыва, публикация списка брокеру, запрет идентификатора
	// клиента и разрыв сессии — для всех причин, кроме SUPERSEDED. Повтор
	// безопасен: уже отозванные сертификаты не меняются, а шаги брокера
	// идемпотентны. Отказы: причина неизвестна либо устройство не указано —
	// Invalid; сертификата с этим серийным номером у устройства нет —
	// NotFound; центр или брокер недоступны — Unavailable (повторить).
	RevokeCertificate(ctx context.Context, req RevokeCertificateRequest) (RevokeCertificateResponse, error)
}

// RevokeCertificateRequest — alveola.deviceidentity.v1.RevokeCertificateRequest.
// Инициатор (requested_by) пока не передаётся: на R1.1.5 отзыв вызывает
// только отвязка (событие device.binding.changed несёт организацию, а
// журнал аудита отвязки ведёт Gateway); поле добавит консоль поддержки
// (R1.4.5).
type RevokeCertificateRequest struct {
	DeviceID uuid.UUID
	// CertificateSerialHex — один сертификат; пусто — все действующие.
	CertificateSerialHex string
	// Reason — RevocationReason без префикса (UNBOUND, REBOUND, …).
	Reason string
}

// RevokeCertificateResponse — alveola.deviceidentity.v1.RevokeCertificateResponse.
type RevokeCertificateResponse struct {
	RevokedSerialsHex       []string
	RevokedAt               time.Time
	ActiveSessionTerminated bool
	ClientIDBanned          bool
	// EffectiveAt — с какого момента повторное подключение отклоняется
	// (целевое окно — 60 с, NFR-SEC-5).
	EffectiveAt time.Time
	// FactoryCertDenylisted — отпечаток заводского сертификата в перечне
	// запрещённых (reason = COMPROMISED): перечень — это сами строки
	// реестра, отозванные как COMPROMISED (06, раздел 4.1.1).
	FactoryCertDenylisted bool
}

// IssueCertificateRequest — alveola.deviceidentity.v1.IssueCertificateRequest.
//
// DeviceID и SerialNumber в сообщении .proto отсутствуют: оно несёт только
// запрос и отпечаток заводского сертификата. Отпечаток в устройство без
// реестра заводских сертификатов не разрешается (в 06-data-contracts.md
// его нет), поэтому точка входа передаёт и идентичность, извлечённую тем
// же путём — из ПРОВЕРЕННОГО заводского сертификата (10f/01,
// DeviceIdentity; M-16), а не из тела запроса устройства. Расхождение с
// .proto — для сверки документации (R1.1).
type IssueCertificateRequest struct {
	// CSR — запрос на сертификат устройства (PKCS#10, PEM).
	CSR []byte
	// FactoryCertFingerprintSHA256 — отпечаток заводского сертификата.
	FactoryCertFingerprintSHA256 [32]byte
	// DeviceID, SerialNumber — идентичность из заводского сертификата.
	DeviceID     uuid.UUID
	SerialNumber string
}

// IssueCertificateResponse — alveola.deviceidentity.v1.IssueCertificateResponse.
type IssueCertificateResponse struct {
	DeviceID uuid.UUID
	// OperationalCertificatePEM — сертификат с цепочкой до корня (без
	// корня).
	OperationalCertificatePEM string
	// MQTTEndpoint — слушатель устройств брокера (mqtts://…:8883).
	MQTTEndpoint string
	// ExpiresAt — не позже 90 суток после выпуска (FR-17c).
	ExpiresAt time.Time
	// Топики устройства; идентификатора организации в них нет.
	TelemetryTopic  string
	HeartbeatTopic  string
	CommandTopic    string
	CommandAckTopic string
	// HeartbeatIntervalSec — период признака живости (FR-18a: 30 с).
	HeartbeatIntervalSec int32
	// CertificateSerialHex — серийный номер выпущенного сертификата.
	CertificateSerialHex string
}
