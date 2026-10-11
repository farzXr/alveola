package domain

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// CertificateState — состояние операционного сертификата;
// alveola.deviceidentity.v1.CertificateState без префикса
// (10f/00-certificate-lifecycle). «Заменён при ротации» — REVOKED с
// причиной SUPERSEDED: отдельного состояния у контракта нет.
type CertificateState string

// Состояния сертификата.
const (
	// StateIssued — выпущен, устройство ещё не подключалось с ним.
	StateIssued CertificateState = "ISSUED"
	// StateActive — устройство опубликовало с ним сообщение через брокер
	// (подтверждение сессии авторизационным hook, R1.1.6).
	StateActive CertificateState = "ACTIVE"
	// StatePendingSupersede — при ротации выпущен следующий, этот
	// действует до подтверждения применения нового либо до конца окна
	// перекрытия (R1.1.6).
	StatePendingSupersede CertificateState = "PENDING_SUPERSEDE"
	StateRevoked          CertificateState = "REVOKED"
	StateExpired          CertificateState = "EXPIRED"
)

// RevocationReason — причина отзыва; alveola.deviceidentity.v1.
// RevocationReason без префикса.
type RevocationReason string

// Причины отзыва.
const (
	ReasonUnbound        RevocationReason = "UNBOUND"
	ReasonRebound        RevocationReason = "REBOUND"
	ReasonCompromised    RevocationReason = "COMPROMISED"
	ReasonSuperseded     RevocationReason = "SUPERSEDED"
	ReasonTenantDeleted  RevocationReason = "TENANT_DELETED"
	ReasonLost           RevocationReason = "LOST"
	ReasonDecommissioned RevocationReason = "DECOMMISSIONED"
)

// CRLReasonCode — код причины в списке отзыва (RFC 5280, раздел 5.3.1):
// компрометация — keyCompromise (1), замена — superseded (4), смена
// привязки — affiliationChanged (3), вывод из работы —
// cessationOfOperation (5).
func (r RevocationReason) CRLReasonCode() int {
	switch r {
	case ReasonCompromised:
		return 1
	case ReasonUnbound, ReasonRebound, ReasonTenantDeleted:
		return 3
	case ReasonSuperseded:
		return 4
	case ReasonLost, ReasonDecommissioned:
		return 5
	default:
		return 0
	}
}

// MaxCertificateTTL — верхняя граница срока операционного сертификата
// (FR-17c): 90 суток.
const MaxCertificateTTL = 90 * 24 * time.Hour

// Certificate — выпущенный операционный сертификат (10f/02, Certificate).
// Закрытого ключа нет ни в типе, ни в базе: он существует только на
// устройстве.
type Certificate struct {
	ID       uuid.UUID
	DeviceID uuid.UUID
	// SerialHex — серийный номер в шестнадцатеричном виде (нижний
	// регистр): по нему сертификат отзывается и ищется в списке отзыва.
	SerialHex string
	// FactoryFingerprint — отпечаток SHA-256 заводского сертификата, по
	// которому выпущен (колонка fingerprint_sha256: по ней проверяется
	// перечень запрещённых заводских сертификатов, 06, раздел 4.1.1).
	FactoryFingerprint string
	// PublicKeyHash — SHA-256 открытого ключа (SubjectPublicKeyInfo):
	// повтор запроса с тем же ключом получает тот же сертификат.
	PublicKeyHash string
	// PEM — сертификат с цепочкой: его получает устройство.
	PEM              string
	State            CertificateState
	RevocationReason RevocationReason
	IssuedAt         time.Time
	ExpiresAt        time.Time
	RevokedAt        time.Time
	// SupersededBy — сертификат, выпущенный взамен этого при ротации
	// (R1.1.6); uuid.Nil — замены нет.
	SupersededBy uuid.UUID
	// SupersedeDeadline — конец окна перекрытия прежнего сертификата.
	SupersedeDeadline time.Time
	// MD5 — MD5 сертификата (DER), шестнадцатеричный: так его называет
	// брокер (mqtt.peer_cert_as_username = md5); пусто — выпущен до R1.1.6.
	MD5 string
}

// Usable — сертификат действует в момент now: не отозван и не истёк.
func (c Certificate) Usable(now time.Time) bool {
	return c.State != StateRevoked && c.State != StateExpired && now.Before(c.ExpiresAt)
}

// DeviceRecord — устройство в реестре глазами выпуска (строка И-10:
// идентификатор, серийный номер, статус, организация).
type DeviceRecord struct {
	ID           uuid.UUID
	SerialNumber string
	Status       string
	// Bound — у устройства есть организация.
	Bound bool
	// TenantID — организация устройства; uuid.Nil — не привязано (R1.6.2:
	// отзыв по запросу организации сверяет её с текущей).
	TenantID uuid.UUID
}

// Статус устройства, при котором выпуск невозможен
// (alveola.deviceidentity.v1.DeviceStatus).
const DeviceStatusBlocked = "BLOCKED"

// Отказы выпуска (10f/01, rebootstrapRule; контракт bootstrapDevice).
var (
	// ErrDeviceUnknown — заводской сертификат проверен, но устройства с
	// таким идентификатором и серийным номером в реестре нет (401).
	ErrDeviceUnknown = errors.New("устройство не найдено в реестре")
	// ErrDeviceBlocked — устройство заблокировано платформой (403).
	ErrDeviceBlocked = errors.New("устройство заблокировано")
	// ErrFactoryDenied — заводской сертификат в перечне запрещённых:
	// по нему отозван сертификат с причиной COMPROMISED (403, T-18c).
	ErrFactoryDenied = errors.New("заводской сертификат запрещён")
	// ErrRebootstrapBound — повторный выпуск для привязанного устройства:
	// только после сброса поддержкой (409, T-18c, TC-FR13-03).
	ErrRebootstrapBound = errors.New("повторный выпуск для привязанного устройства")
)

// Decision — решение о выпуске по состоянию устройства и его прежних
// сертификатов (10f/01, rebootstrapRule).
type Decision int

// Решения.
const (
	// DecisionIssue — выпустить новый сертификат.
	DecisionIssue Decision = iota + 1
	// DecisionReturnExisting — вернуть действующий сертификат на тот же
	// ключ: повтор запроса после потери ответа.
	DecisionReturnExisting
)

// Decide применяет правила выпуска:
//
//   - BLOCKED — отказ ErrDeviceBlocked;
//   - отпечаток заводского сертификата запрещён — ErrFactoryDenied;
//   - есть действующий сертификат на тот же ключ — вернуть его
//     (идемпотентность: устройство, не получившее ответ, повторяет
//     запрос с тем же ключом);
//   - у привязанного устройства уже были сертификаты — ErrRebootstrapBound:
//     у похищенного устройства есть и заводской ключ, и повторный выпуск
//     вернул бы его к публикации в организацию жертвы. Исключение —
//     последний сертификат отозван принудительной перепривязкой (REBOUND,
//     R1.4.5): перепривязка — решение поддержки («сброс через поддержку»
//     10f/01), после неё устройство обязано пройти первичный выпуск заново
//     (10f/12, reissueRule), иначе оно не подключилось бы никогда. Выпуск
//     после перепривязки — однократный: следующий сертификат становится
//     последним, и правило снова действует;
//   - иначе — выпустить: первый выпуск (в том числе устройства,
//     привязанного по коду до первого включения) либо повторный для
//     непривязанного.
func Decide(d DeviceRecord, denied bool, previous []Certificate, publicKeyHash string, now time.Time) (Decision, *Certificate, error) {
	if d.Status == DeviceStatusBlocked {
		return 0, nil, ErrDeviceBlocked
	}
	if denied {
		return 0, nil, ErrFactoryDenied
	}
	for i := range previous {
		if previous[i].PublicKeyHash == publicKeyHash && previous[i].Usable(now) {
			return DecisionReturnExisting, &previous[i], nil
		}
	}
	if d.Bound && len(previous) > 0 && !reboundLast(previous) {
		return 0, nil, ErrRebootstrapBound
	}
	return DecisionIssue, nil, nil
}

// reboundLast — последний (самый новый) сертификат отозван
// принудительной перепривязкой. previous — новые первыми.
func reboundLast(previous []Certificate) bool {
	return previous[0].State == StateRevoked && previous[0].RevocationReason == ReasonRebound
}
