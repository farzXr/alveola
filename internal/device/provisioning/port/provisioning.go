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
// Объявлены только реализованные методы: ротацию (RotateCertificate) и
// отзыв (RevokeCertificate) добавят R1.1.6 и R1.1.5.
type DeviceProvisioning interface {
	// IssueCertificate — первичный выпуск операционного сертификата по
	// запросу устройства, предъявившего заводской сертификат (FR-13).
	// Отказы — виды apperr: запрос на сертификат неверен — Invalid (поле
	// /csr); устройства нет в реестре — Unauthenticated; устройство
	// заблокировано либо заводской сертификат запрещён — Forbidden;
	// повторный выпуск для привязанного устройства — Conflict;
	// удостоверяющий центр недоступен — Unavailable.
	IssueCertificate(ctx context.Context, req IssueCertificateRequest) (IssueCertificateResponse, error)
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
