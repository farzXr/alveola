package domain

import (
	"time"

	"github.com/google/uuid"
)

// FailureClass — причина отказа в разрешении устройства; значения — общий
// перечень alveola.common.v1.FailureClass без префикса (06-data-contracts.md,
// раздел 3.8). Здесь — только те, что даёт разрешение устройства
// (10b/03-device-validator.puml, failureMapping).
type FailureClass string

// Причины отказа разрешения.
const (
	// FailureNone — устройство разрешено.
	FailureNone FailureClass = ""
	// FailureDeviceUnknown — устройства нет в реестре.
	FailureDeviceUnknown FailureClass = "DEVICE_UNKNOWN"
	// FailureDeviceUnbound — устройство не привязано к организации.
	FailureDeviceUnbound FailureClass = "DEVICE_UNBOUND"
	// FailureDeviceBlocked — устройство заблокировано платформой. На R1 сюда
	// же сводятся отозванный и истёкший сертификат (10b/03).
	FailureDeviceBlocked FailureClass = "DEVICE_BLOCKED"
	// FailureTenantSuspended — организация приостановлена.
	FailureTenantSuspended FailureClass = "TENANT_SUSPENDED"
	// FailureTenantBlocked — организация заблокирована администратором.
	FailureTenantBlocked FailureClass = "TENANT_BLOCKED"
)

// ResolutionCacheTTL — срок, на который потребитель может кэшировать
// разрешение (06-data-contracts.md, раздел 2.2: 60 с). Политику
// кэширования задаёт владелец данных (10f/10, Resolution.CacheTTLSeconds).
const ResolutionCacheTTL = 60 * time.Second

// Head — минимум сведений об устройстве для разрешения организации: ровно
// колонки строки И-4 реестра служебных доступов.
type Head struct {
	DeviceID          uuid.UUID
	TenantID          uuid.UUID // uuid.Nil — не привязано
	SiteID            uuid.UUID // uuid.Nil — нераспределено
	Status            Status
	BindingGeneration int64
	TenantStatus      TenantStatus
	RetentionDays     int32
}

// Resolution — результат разрешения (ResolveDeviceResponse без
// транспортных деталей).
type Resolution struct {
	Valid             bool
	TenantID          uuid.UUID
	SiteID            uuid.UUID
	RetentionDays     int32
	BindingGeneration int64
	Failure           FailureClass
	CacheTTL          time.Duration
}

// Resolve решает, принимаются ли показания устройства (10b/03,
// failureMapping). h == nil — устройства нет в реестре. Чистая функция:
// чтение строки и транзакция — в прикладном слое.
//
// При отказе по организации (приостановка, блокировка) организация в
// результате сохраняется: она известна, и очередь неразобранных и
// журналы получают её вместо пустого значения.
func Resolve(h *Head) Resolution {
	r := Resolution{CacheTTL: ResolutionCacheTTL}
	switch {
	case h == nil:
		r.Failure = FailureDeviceUnknown
		return r
	case h.Status == StatusBlocked:
		r.Failure = FailureDeviceBlocked
	case h.Status != StatusBound || h.TenantID == uuid.Nil:
		r.Failure = FailureDeviceUnbound
	case h.TenantStatus == TenantStatusBlockedAdmin:
		r.Failure = FailureTenantBlocked
	case !h.TenantStatus.AcceptsTelemetry():
		r.Failure = FailureTenantSuspended
	default:
		r.Valid = true
	}
	r.BindingGeneration = h.BindingGeneration
	if r.Failure == FailureDeviceBlocked || r.Failure == FailureDeviceUnbound {
		return r
	}
	r.TenantID = h.TenantID
	if r.Valid {
		r.SiteID = h.SiteID
		r.RetentionDays = h.RetentionDays
	}
	return r
}
