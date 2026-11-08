package port

import (
	"context"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"alveola/internal/device/identity/domain"
)

// DeviceRegistry — входящий порт модуля: alveola.deviceidentity.v1.
// DeviceRegistryService (00-conventions.md, раздел 2.2). На R0–R1 его
// реализует internal/device/identity/app.Service внутри процесса, на R2 —
// gRPC-клиент того же сервиса.
//
// Объявлены только реализованные методы. Изменение метаданных и прочие
// добавляются задачами, которые их реализуют (R1).
type DeviceRegistry interface {
	// BindDevice привязывает непривязанное устройство к организации по
	// серийному номеру и коду привязки с корпуса (FR-14; R0.5.2). Предел
	// устройств тарифа проверяется здесь, в транзакции привязки (FR-15):
	// исчерпан — apperr.QuotaExceeded с пределом (apperr.QuotaOf). Нет
	// устройства, оно уже привязано, код неверен или попытки привязки
	// временно заблокированы (FR-14a, R0.5.3) — ОДНА ошибка
	// apperr.NotFound (FR-51), с одинаковым временем ответа. Организация,
	// не принимающая устройств, — apperr.Conflict с пояснением.
	BindDevice(ctx context.Context, req BindDeviceRequest) (BindDeviceResponse, error)
	// UnbindDevice отвязывает устройство организации и перевыпускает код
	// привязки (FR-14b; R0.5.4): прежний код недействителен, новый
	// возвращается в ответе — иначе устройство с кодом на корпусе нельзя
	// привязать заново. Чужое, несуществующее и непривязанное — один
	// apperr.NotFound (FR-51). Сертификат на R0 не отзывается: его нет
	// (R1.1.5).
	UnbindDevice(ctx context.Context, req UnbindDeviceRequest) (UnbindDeviceResponse, error)
	// GetDevice — карточка устройства организации; чужое и несуществующее
	// — apperr.NotFound (FR-51).
	GetDevice(ctx context.Context, req GetDeviceRequest) (GetDeviceResponse, error)
	// ListDevices — устройства организации постранично в порядке
	// идентификаторов.
	ListDevices(ctx context.Context, req ListDevicesRequest) (ListDevicesResponse, error)
	// ResolveDevice разрешает устройство в организацию — на каждое
	// сообщение телеметрии при промахе кэша (06-data-contracts.md,
	// раздел 2.2). Вызывается БЕЗ контекста организации: её здесь как раз
	// и определяют (строка И-4 реестра служебных доступов). Отказ в
	// разрешении — не ошибка, а Valid = false с причиной Failure; ошибка
	// означает недоступность реестра (apperr.Unavailable либо Internal).
	ResolveDevice(ctx context.Context, req ResolveDeviceRequest) (ResolveDeviceResponse, error)
	// ResolveDevices — ResolveDevice для нескольких устройств одним вызовом
	// (R2.5.3, G2-5): не больше MaxResolveDevices, ответы в порядке
	// запроса. Ошибка — недоступность реестра или неверный запрос целиком.
	ResolveDevices(ctx context.Context, req ResolveDevicesRequest) (ResolveDevicesResponse, error)
	// CountDevices — число устройств, привязанных к организации (FR-11,
	// R0.4.12): занятое для отчёта об использовании, который собирает
	// Tenant Management (решение Р-11: занятое считает владелец
	// устройств). Чужая и несуществующая организация — ноль. С SiteIDs —
	// ещё и число закреплённых устройств по площадкам (Site.device_count,
	// R1.3.5).
	CountDevices(ctx context.Context, req CountDevicesRequest) (CountDevicesResponse, error)
	// AssignDeviceToSite закрепляет привязанное устройство организации за
	// площадкой (FR-54; R1.3.5) — не более чем за одной: прежняя площадка
	// заменяется. Площадка проверяется вызовом Tenant Management (GetSite
	// — замена внешнему ключу между схемами); её нет, она чужая или
	// удаляется — apperr.Invalid с полем /siteId. Устройства нет —
	// apperr.NotFound (FR-51). В той же транзакции — отношение
	// device:D#site вместо прежнего и device.binding.changed
	// (SITE_ASSIGNED либо SITE_CHANGED).
	AssignDeviceToSite(ctx context.Context, req AssignDeviceToSiteRequest) (AssignDeviceToSiteResponse, error)
	// DetachDeviceFromSite открепляет устройство (FR-54): нераспределённое
	// доступно только ролям уровня организации (FR-10a). Уже
	// нераспределённое — без изменений и без события.
	DetachDeviceFromSite(ctx context.Context, req DetachDeviceFromSiteRequest) (DetachDeviceFromSiteResponse, error)
	// FindDeviceBySerial — диагностический поиск по серийному номеру с
	// корпуса для консоли поддержки (FR-34a, US-704; R1.4.4) поперёк
	// организаций (строка И-2): состояние устройства, организация,
	// сертификат, блокировка попыток привязки, отказы обработки. Кода
	// привязки в ответе нет (T-77). Нет устройства — apperr.NotFound.
	FindDeviceBySerial(ctx context.Context, req FindDeviceBySerialRequest) (FindDeviceBySerialResponse, error)
	// ResetClaimCode — снятие блокировки попыток привязки и перевыпуск
	// кода непривязанного устройства (FR-14a, FR-14b; R1.4.4): прежний код
	// недействителен, новый возвращается один раз. С TenantID снимается и
	// блокировка попыток этой организации. Привязанное и несуществующее —
	// apperr.NotFound. В .proto метод — у DeviceProvisioningService, а
	// реализует его модуль identity: коды привязки принадлежат ему
	// (00-conventions.md, раздел 2.1).
	ResetClaimCode(ctx context.Context, req ResetClaimCodeRequest) (ResetClaimCodeResponse, error)
	// ForceRebindDevice — принудительная перепривязка устройства к другой
	// организации консолью поддержки (FR-34, US-702; R1.4.5) со сверкой
	// ОЖИДАЕМОЙ текущей организации: устройство не привязано к ней либо
	// его нет — apperr.NotFound. Отзывает сертификаты прежней привязки
	// (событие FORCE_REBOUND с certificate_revoked = true, FR-17a) и
	// перевыпускает код (FR-14b); новый сертификат устройство получает
	// само первичным выпуском. Целевая организация не принимает устройств
	// — apperr.Conflict, её предел исчерпан — apperr.QuotaExceeded.
	ForceRebindDevice(ctx context.Context, req ForceRebindDeviceRequest) (ForceRebindDeviceResponse, error)
	// PurgeTenantData — удаление данных организации (FR-47; R1.5.3):
	// устройства не удаляются, а отвязываются — с отзывом операционных
	// сертификатов (событие UNBOUND с certificate_revoked = true) и
	// перевыпуском кода привязки (новый код никому не выдаётся: повторная
	// привязка — сбросом кода поддержкой, FR-14b). Идемпотентно:
	// отвязанные устройства в организации не числятся. Вызывает
	// планировщик (шаг саги).
	PurgeTenantData(ctx context.Context, req PurgeTenantDataRequest) (PurgeTenantDataResponse, error)
}

// ForceRebindDeviceRequest — alveola.deviceidentity.v1.ForceRebindDeviceRequest.
// reason_code пишет в журнал консоль; idempotency_key не перенесён (повтор
// отсекает Gateway).
type ForceRebindDeviceRequest struct {
	DeviceID uuid.UUID
	// FromTenantID — ожидаемая текущая организация (FR-34).
	FromTenantID uuid.UUID
	ToTenantID   uuid.UUID
	// SupportOperator — сотрудник платформы (обязателен).
	SupportOperator string
}

// ForceRebindDeviceResponse — alveola.deviceidentity.v1.ForceRebindDeviceResponse.
// revoked_serials_hex не заполняется: отзыв выполняется по событию после
// фиксации (outbox), к моменту ответа его ещё нет.
type ForceRebindDeviceResponse struct {
	Device Device
	// NewClaimCode — новый код в виде для показа человеку; один раз.
	NewClaimCode string
}

// FindDeviceBySerialRequest — alveola.deviceidentity.v1.FindDeviceBySerialRequest.
type FindDeviceBySerialRequest struct {
	SerialNumber string
	// SupportOperator — сотрудник платформы (Actor support_operator):
	// обязателен — поиск поперёк организаций только для поддержки.
	SupportOperator string
}

// CertificateStatus — alveola.deviceidentity.v1.GetCertificateStatusResponse.
type CertificateStatus struct {
	CertificateSerialHex string
	// State — CertificateState без префикса.
	State            string
	RevocationReason string
	IssuedAt         time.Time
	ExpiresAt        time.Time
	RevokedAt        time.Time
}

// RecentFailure — alveola.deviceidentity.v1.RecentFailure: класс отказа,
// последний момент и число — без содержимого сообщений.
type RecentFailure struct {
	FailureClass string
	OccurredAt   time.Time
	Count        int32
}

// FindDeviceBySerialResponse — alveola.deviceidentity.v1.FindDeviceBySerialResponse.
type FindDeviceBySerialResponse struct {
	// Device — устройство; помещения (Room) в ответе нет — данные объекта
	// клиента (10j/03).
	Device     Device
	TenantName string
	// Certificate — последний сертификат; nil — сертификатов нет.
	Certificate *CertificateStatus
	// ClaimLockedUntil — до какого момента заблокированы попытки
	// привязки по устройству; нулевое — не заблокированы.
	ClaimLockedUntil time.Time
	RecentFailures   []RecentFailure
}

// ResetClaimCodeRequest — alveola.deviceidentity.v1.ResetClaimCodeRequest.
// Поле idempotency_key не перенесено (повтор отсекает Gateway);
// reason_code пишет в журнал консоль. TenantID добавлен (расхождение с
// .proto — для сверки): организация обратившегося, чья блокировка попыток
// снимается вместе с кодом; uuid.Nil — только устройство.
type ResetClaimCodeRequest struct {
	DeviceID        uuid.UUID
	SupportOperator string
	TenantID        uuid.UUID
}

// ResetClaimCodeResponse — alveola.deviceidentity.v1.ResetClaimCodeResponse.
type ResetClaimCodeResponse struct {
	DeviceID uuid.UUID
	// NewClaimCode — новый код для показа человеку; один раз.
	NewClaimCode string
}

// PurgeTenantDataRequest — alveola.deviceidentity.v1.PurgeTenantDataRequest.
type PurgeTenantDataRequest struct {
	TenantID      uuid.UUID
	DataRequestID uuid.UUID
}

// PurgeTenantDataResponse — alveola.deviceidentity.v1.PurgeTenantDataResponse.
type PurgeTenantDataResponse struct {
	UnboundDevices int32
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

// MaxResolveDevices — предел устройств одного ResolveDevices.
const MaxResolveDevices = 1000

// ResolveDevicesRequest — alveola.deviceidentity.v1.ResolveDevicesRequest.
type ResolveDevicesRequest struct {
	Devices []ResolveDeviceRequest
}

// ResolveDevicesResponse — ответы в порядке запроса.
type ResolveDevicesResponse struct {
	Results []ResolveDeviceResponse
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

// CountDevicesRequest — alveola.deviceidentity.v1.CountDevicesRequest.
type CountDevicesRequest struct {
	TenantID uuid.UUID
	// SiteIDs — площадки, по которым нужно число закреплённых устройств
	// (SiteCounts); пусто — не нужно.
	SiteIDs []uuid.UUID
}

// CountDevicesResponse — alveola.deviceidentity.v1.CountDevicesResponse.
type CountDevicesResponse struct {
	// BoundCount — устройства в состоянии BOUND.
	BoundCount int32
	// SiteCounts — закреплённые устройства по площадкам запроса; площадки
	// без устройств — 0.
	SiteCounts map[uuid.UUID]int32
}

// AssignDeviceToSiteRequest — alveola.deviceidentity.v1.AssignDeviceToSiteRequest.
// Поле idempotency_key не перенесено: повтор отсекает Gateway (R0.4.3);
// changed_by — пользователь (Actor USER).
type AssignDeviceToSiteRequest struct {
	TenantID        uuid.UUID
	DeviceID        uuid.UUID
	SiteID          uuid.UUID
	ChangedByUserID uuid.UUID
}

// AssignDeviceToSiteResponse — alveola.deviceidentity.v1.AssignDeviceToSiteResponse.
type AssignDeviceToSiteResponse struct {
	Device Device
}

// DetachDeviceFromSiteRequest — alveola.deviceidentity.v1.DetachDeviceFromSiteRequest.
type DetachDeviceFromSiteRequest struct {
	TenantID        uuid.UUID
	DeviceID        uuid.UUID
	ChangedByUserID uuid.UUID
}

// DetachDeviceFromSiteResponse — alveola.deviceidentity.v1.DetachDeviceFromSiteResponse.
type DetachDeviceFromSiteResponse struct {
	Device Device
}

// DeviceStatus — состояние устройства; значения —
// alveola.deviceidentity.v1.DeviceStatus без префикса.
type DeviceStatus = domain.Status

// Состояния устройства.
const (
	DeviceStatusProvisioned = domain.StatusProvisioned
	DeviceStatusBound       = domain.StatusBound
	DeviceStatusUnbound     = domain.StatusUnbound
	DeviceStatusBlocked     = domain.StatusBlocked
)

// Device — сообщение alveola.deviceidentity.v1.Device. Нулевые значения
// времени — «не было», uuid.Nil — «нет». Версии прошивки (поле
// firmware_version) в реестре нет: её сообщает устройство признаком
// живости, и поле добавит задача, которая начнёт её хранить.
type Device struct {
	DeviceID uuid.UUID
	// TenantID — организация; uuid.Nil — не привязано.
	TenantID     uuid.UUID
	SerialNumber string
	Room         string
	Status       DeviceStatus
	// SiteID — площадка; uuid.Nil — нераспределено (FR-54).
	SiteID                        uuid.UUID
	BindingGeneration             int64
	RequestedTelemetryIntervalSec int32
	// ReportedTelemetryIntervalSec — подтверждённый устройством интервал;
	// 0 — не подтверждён.
	ReportedTelemetryIntervalSec int32
	ProvisionedAt                time.Time
	BoundAt                      time.Time
	UnboundAt                    time.Time
}

// BindDeviceRequest — alveola.deviceidentity.v1.BindDeviceRequest. Поле
// idempotency_key не перенесено: повтор изменяющей операции отсекает
// идемпотентность Gateway (R0.4.3).
type BindDeviceRequest struct {
	TenantID     uuid.UUID
	SerialNumber string
	// ClaimCode — код с корпуса в том виде, как его ввёл человек: регистр,
	// дефис и пробелы не важны.
	ClaimCode string
	Room      string
	// SiteID — площадка для закрепления сразу при привязке; uuid.Nil — не
	// задана. Площадок до R1.3.5 нет: заданная — 422.
	SiteID uuid.UUID
	// RequestedBy — пользователь, выполняющий привязку (Actor
	// requested_by): измерение «пользователь» ограничения попыток (FR-14a,
	// R0.5.3).
	RequestedBy uuid.UUID
	// ClientAddress — адрес обратившегося (client_address): измерение
	// «адрес» ограничения попыток (FR-14a); нулевой — неизвестен,
	// измерение не применяется.
	ClientAddress netip.Addr
}

// BindDeviceResponse — alveola.deviceidentity.v1.BindDeviceResponse.
type BindDeviceResponse struct {
	Device Device
}

// GetDeviceRequest — alveola.deviceidentity.v1.GetDeviceRequest.
type GetDeviceRequest struct {
	DeviceID uuid.UUID
	TenantID uuid.UUID
}

// GetDeviceResponse — alveola.deviceidentity.v1.GetDeviceResponse.
type GetDeviceResponse struct {
	Device Device
}

// SiteFilter — alveola.common.v1.SiteFilter: пустой перечень площадок —
// все устройства в области действия; иначе — устройства этих площадок
// и, если IncludeUnassigned, нераспределённые.
type SiteFilter struct {
	SiteIDs           []uuid.UUID
	IncludeUnassigned bool
}

// PageRequest — alveola.common.v1.PageRequest: Limit 0 — по умолчанию
// 50, не больше 200.
type PageRequest struct {
	Cursor string
	Limit  int32
}

// PageResponse — alveola.common.v1.PageResponse: пустой NextCursor —
// страница последняя.
type PageResponse struct {
	NextCursor string
}

// ListDevicesRequest — alveola.deviceidentity.v1.ListDevicesRequest. Поля
// statuses и search добавит задача, которая начнёт их обрабатывать.
type ListDevicesRequest struct {
	TenantID   uuid.UUID
	SiteFilter SiteFilter
	Page       PageRequest
}

// ListDevicesResponse — alveola.deviceidentity.v1.ListDevicesResponse.
type ListDevicesResponse struct {
	Devices []Device
	Page    PageResponse
}

// UnbindDeviceRequest — alveola.deviceidentity.v1.UnbindDeviceRequest.
// Поле idempotency_key не перенесено: повтор отсекает Gateway (R0.4.3).
type UnbindDeviceRequest struct {
	DeviceID uuid.UUID
	TenantID uuid.UUID
	// RequestedBy — пользователь, выполняющий отвязку (Actor
	// requested_by): в журнал.
	RequestedBy uuid.UUID
}

// UnbindDeviceResponse — alveola.deviceidentity.v1.UnbindDeviceResponse.
type UnbindDeviceResponse struct {
	// Device — устройство после отвязки.
	Device Device
	// NewClaimCode — новый код привязки в виде для показа человеку
	// («ABCDE-FGHJK»). Показывается один раз; в базе — только его
	// имитовставка.
	NewClaimCode string
}

// BoundDevices — привязанные устройства всех организаций постранично
// (alveola.deviceidentity.v1.DeviceRegistryService.ListBoundDevices,
// R2.5.5): засев индекса обхода Device Runtime после утраты хранилища
// живости (FR-23, строка И-8 реестра служебных доступов). Отдельно от
// DeviceRegistry: перечень поперёк организаций нужен только Device Runtime,
// и вызывается без контекста организации.
type BoundDevices interface {
	ListBoundDevices(ctx context.Context, req ListBoundDevicesRequest) (ListBoundDevicesResponse, error)
}

// ListBoundDevicesRequest — alveola.deviceidentity.v1.ListBoundDevicesRequest.
// Курсор — device_id последнего устройства предыдущей страницы.
type ListBoundDevicesRequest struct {
	Page PageRequest
}

// BoundDevice — alveola.deviceidentity.v1.BoundDevice: только
// идентификаторы; SiteID uuid.Nil — без площадки.
type BoundDevice struct {
	DeviceID uuid.UUID
	TenantID uuid.UUID
	SiteID   uuid.UUID
}

// ListBoundDevicesResponse — alveola.deviceidentity.v1.ListBoundDevicesResponse.
type ListBoundDevicesResponse struct {
	Devices []BoundDevice
	Page    PageResponse
}
