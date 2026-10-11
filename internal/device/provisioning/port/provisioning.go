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
// Объявлены только реализованные методы. Для брокера GetCertificateStatus
// .proto заменён CertificateInUse (R1.1.6): брокер знает сертификат
// сессии по MD5, а не по серийному номеру; GetCertificateStatus —
// состояние сертификата устройства для консоли поддержки (R1.4.4).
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
	// идемпотентны. Отзыв по запросу организации (TenantID) с причиной
	// COMPROMISED, LOST или DECOMMISSIONED публикует
	// device.certificate.revoked (R1.6.2). Отказы: причина неизвестна либо
	// устройство не указано — Invalid; сертификата с этим серийным номером
	// у устройства нет или устройство не принадлежит организации TenantID —
	// NotFound; центр или брокер недоступны — Unavailable (повторить).
	RevokeCertificate(ctx context.Context, req RevokeCertificateRequest) (RevokeCertificateResponse, error)
	// RotateCertificate — плановая ротация (FR-17c, US-304; 10f/03) по
	// действующему операционному сертификату на новый ключ. Отказы:
	// сертификат неизвестен, отозван или истёк — Unauthenticated
	// (FR-17b); устройство заблокировано — Forbidden; до истечения больше
	// 14 суток — Conflict; запрос неверен либо ключ уже использовался —
	// Invalid (/csr); центр недоступен — Unavailable.
	RotateCertificate(ctx context.Context, req RotateCertificateRequest) (RotateCertificateResponse, error)
	// CertificateInUse — устройство публикует через брокер с сертификатом,
	// MD5 которого CertificateMD5 (авторизационный hook, R1.1.6):
	// подтверждает выпущенный (ISSUED → ACTIVE, конец окна перекрытия
	// прежнего) и сообщает, допустим ли он. Сертификат отозван, истёк или
	// принадлежит другому устройству — Allowed = false.
	CertificateInUse(ctx context.Context, req CertificateInUseRequest) (CertificateInUseResponse, error)
	// GetCertificateStatus — состояние сертификата устройства для консоли
	// поддержки (FR-34a, US-704; R1.4.4): последний выпущенный либо
	// сертификат с серийным номером CertificateSerialHex. Сертификатов нет
	// (устройство не обращалось за выпуском) — apperr.NotFound.
	GetCertificateStatus(ctx context.Context, req GetCertificateStatusRequest) (GetCertificateStatusResponse, error)
}

// GetCertificateStatusRequest — alveola.deviceidentity.v1.GetCertificateStatusRequest.
// DeviceID добавлен (расхождение с .proto — для сверки документации):
// консоль поддержки ищет сертификат устройства, а не по серийному номеру
// сертификата, которого оператор не знает.
type GetCertificateStatusRequest struct {
	DeviceID uuid.UUID
	// CertificateSerialHex — серийный номер; пусто — последний выпущенный.
	CertificateSerialHex string
}

// GetCertificateStatusResponse — alveola.deviceidentity.v1.GetCertificateStatusResponse.
type GetCertificateStatusResponse struct {
	CertificateSerialHex string
	DeviceID             uuid.UUID
	// State — CertificateState без префикса: ISSUED, ACTIVE,
	// PENDING_SUPERSEDE, REVOKED, EXPIRED. Действующий по реестру, но с
	// истёкшим сроком — EXPIRED.
	State string
	// RevocationReason — причина отзыва; пусто — не отозван.
	RevocationReason string
	IssuedAt         time.Time
	ExpiresAt        time.Time
	RevokedAt        time.Time
}

// RotateCertificateRequest — alveola.deviceidentity.v1.RotateCertificateRequest.
// DeviceID добавлен по той же причине, что в IssueCertificateRequest:
// точка входа извлекает его из проверенного операционного сертификата
// (CN), а не из тела. Ключ идемпотентности не передаётся: повтор
// распознаётся по ключу запроса на сертификат (domain.DecideRotation).
type RotateCertificateRequest struct {
	CSR                         []byte
	CurrentCertificateSerialHex string
	DeviceID                    uuid.UUID
}

// RotateCertificateResponse — alveola.deviceidentity.v1.RotateCertificateResponse.
type RotateCertificateResponse struct {
	Certificate IssueCertificateResponse
	// SupersededCertificateSerialHex, SupersededState — прежний
	// сертификат: PENDING_SUPERSEDE до подтверждения нового или конца
	// окна перекрытия.
	SupersededCertificateSerialHex string
	SupersededState                string
	// SupersedeDeadline — конец окна перекрытия прежнего сертификата.
	SupersedeDeadline time.Time
}

// CertificateInUseRequest — сертификат сессии брокера.
type CertificateInUseRequest struct {
	// DeviceID — идентификатор клиента MQTT (CN сертификата).
	DeviceID uuid.UUID
	// CertificateMD5 — имя пользователя MQTT (mqtt.peer_cert_as_username
	// = md5): MD5 сертификата в шестнадцатеричном виде.
	CertificateMD5 string
}

// CertificateInUseResponse — решение о сертификате сессии.
type CertificateInUseResponse struct {
	// Known — сертификат есть в реестре; false — выпущен до R1.1.6 (MD5
	// не записан) либо вне реестра: решение — за остальными проверками.
	Known bool
	// Allowed — сертификат действует и принадлежит устройству.
	Allowed bool
	// State — CertificateState без префикса после подтверждения.
	State string
}

// RevokeCertificateRequest — alveola.deviceidentity.v1.RevokeCertificateRequest.
type RevokeCertificateRequest struct {
	DeviceID uuid.UUID
	// CertificateSerialHex — один сертификат; пусто — все действующие.
	CertificateSerialHex string
	// Reason — RevocationReason без префикса (UNBOUND, REBOUND, …).
	Reason string
	// TenantID — организация, от имени которой запрошен отзыв
	// (revokeDeviceCertificateByReason, R1.6.2; поле tenant_id .proto):
	// устройство обязано ей принадлежать (иначе NotFound), а отзыв с
	// причиной COMPROMISED, LOST или DECOMMISSIONED публикует в той же
	// транзакции device.certificate.revoked. uuid.Nil — отзыв по смене
	// привязки или ротации: без проверки организации и без события.
	TenantID uuid.UUID
	// RequestedByUserID — пользователь организации, запросивший отзыв
	// (requested_by .proto, актор USER); uuid.Nil — автоматика.
	RequestedByUserID uuid.UUID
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
