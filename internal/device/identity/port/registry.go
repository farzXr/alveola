package port

import (
	"context"

	"github.com/google/uuid"

	"alveola/internal/device/identity/domain"
)

// DeviceRegistry — входящий порт модуля: alveola.deviceidentity.v1.
// DeviceRegistryService (00-conventions.md, раздел 2.2). На R0–R1 его
// реализует internal/device/identity/app.Service внутри процесса, на R2 —
// gRPC-клиент того же сервиса.
//
// Объявлен только реализованный метод. BindDevice, UnbindDevice,
// GetDevice и прочие добавляются задачами, которые их реализуют
// (R0.5.2, R0.5.4, R0.6.7, R1).
type DeviceRegistry interface {
	// ResolveDevice разрешает устройство в организацию — на каждое
	// сообщение телеметрии при промахе кэша (06-data-contracts.md,
	// раздел 2.2). Вызывается БЕЗ контекста организации: её здесь как раз
	// и определяют (строка И-4 реестра служебных доступов). Отказ в
	// разрешении — не ошибка, а Valid = false с причиной Failure; ошибка
	// означает недоступность реестра (apperr.Unavailable либо Internal).
	ResolveDevice(ctx context.Context, req ResolveDeviceRequest) (ResolveDeviceResponse, error)
}

// FailureClass — причина отказа разрешения; значения совпадают с
// alveola.common.v1.FailureClass без префикса и с msgbus.FailureClass.
type FailureClass = domain.FailureClass

// Причины отказа разрешения.
const (
	FailureNone            = domain.FailureNone
	FailureDeviceUnknown   = domain.FailureDeviceUnknown
	FailureDeviceUnbound   = domain.FailureDeviceUnbound
	FailureDeviceBlocked   = domain.FailureDeviceBlocked
	FailureTenantSuspended = domain.FailureTenantSuspended
	FailureTenantBlocked   = domain.FailureTenantBlocked
)

// ResolveDeviceRequest — alveola.deviceidentity.v1.ResolveDeviceRequest.
type ResolveDeviceRequest struct {
	DeviceID uuid.UUID
	// CertificateSerialHex — серийный номер сертификата сессии. На R0
	// пуст: устройство предъявляет токен, сертификатов ещё нет
	// (06-data-contracts.md, раздел 3.1); сверка — с R1.1.x.
	CertificateSerialHex string
}

// ResolveDeviceResponse — alveola.deviceidentity.v1.ResolveDeviceResponse.
type ResolveDeviceResponse struct {
	Valid bool
	// TenantID — организация, которой устройство принадлежит сейчас;
	// заполняется и при отказе по статусу организации.
	TenantID uuid.UUID
	// SiteID — площадка; uuid.Nil — устройство нераспределено.
	SiteID uuid.UUID
	// Room — подпись помещения. На R0 всегда пуста: строка И-4 реестра
	// служебных доступов не выдаёт роли разрешения колонку room
	// (TC-FR13-04), а поле контракта заполнить больше нечем.
	Room string
	// RetentionDays — срок хранения показаний по тарифу (Р-7).
	RetentionDays int32
	// BindingGeneration — номер привязки: кэш принимает запись только с
	// номером больше текущего (06, раздел 3.6).
	BindingGeneration int64
	// Failure — причина отказа при Valid = false.
	Failure FailureClass
	// CacheTTLSeconds — срок, на который результат разрешено кэшировать.
	CacheTTLSeconds int32
}
