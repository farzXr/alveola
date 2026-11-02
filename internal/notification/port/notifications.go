package port

import (
	"context"
	"time"

	"github.com/google/uuid"

	"alveola/internal/notification/domain"
)

// Notifications — входящий порт модуля:
// alveola.notifications.v1.NotificationsService (00-conventions.md,
// раздел 2.2). Объявлены только реализованные методы; остальные RPC
// (журнал доставки, предпочтения, системное уведомление вызовом)
// добавляют задачи, которые их реализуют.
//
// Полный адрес канала порт не возвращает ни одним методом: он хранится
// зашифрованным ключом организации и расшифровывается только адаптером
// канала в момент отправки (ContactChannel.masked_address).
type Notifications interface {
	// AddContactChannel добавляет пользователю контактный канал (FR-28a)
	// в состоянии PENDING и отправляет по нему код подтверждения. Адрес
	// учётной записи (EMAIL) так не добавляется — он заводится модулем
	// сам; канал без подключённого провайдера (SMS до R3, push без ключей
	// VAPID) — apperr.Invalid с пояснением; push без принятого
	// предупреждения о трансграничной передаче — apperr.Invalid с
	// указателем /consentVersion; push в организации не разрешён
	// владельцем (GetPushPolicy, R2.7.3) — apperr.Conflict с пояснением;
	// неверный адрес — apperr.Invalid с указателем /address. Тот же адрес
	// уже есть у пользователя — ответ с этим каналом (повтор безопасен), у
	// неподтверждённого код отправляется заново.
	AddContactChannel(ctx context.Context, req AddContactChannelRequest) (AddContactChannelResponse, error)
	// VerifyContactChannel подтверждает канал кодом из сообщения (FR-28a).
	// Канала нет у пользователя — apperr.NotFound; код неверен или
	// просрочен — apperr.Invalid; попытки исчерпаны (5 за 15 минут) —
	// apperr.RateLimited. Подтверждённый канал — ответ как есть.
	VerifyContactChannel(ctx context.Context, req VerifyContactChannelRequest) (VerifyContactChannelResponse, error)
	// ListContactChannels — действующие каналы пользователя (FR-28a):
	// адрес учётной записи (заводится при первом обращении, если его ещё
	// нет) и добавленные им самим; отозванные не перечисляются.
	ListContactChannels(ctx context.Context, req ListContactChannelsRequest) (ListContactChannelsResponse, error)
	// RemoveContactChannel отзывает канал пользователя (FR-28a):
	// доставка по нему прекращается, шифротекст адреса стирается. Канала
	// нет — apperr.NotFound; адрес учётной записи и последний
	// подтверждённый канал доставки критических оповещений —
	// apperr.Conflict (гарантированный канал: решение Р-6, BR-12, FR-28b).
	RemoveContactChannel(ctx context.Context, req RemoveContactChannelRequest) (RemoveContactChannelResponse, error)
	// GetNotificationLog — журнал доставки организации (FR-31, US-608):
	// записи об оповещениях о тревогах и системных уведомлениях, новые
	// первыми; адрес — только по маске. Фильтры — тревога, адресат,
	// площадки (снимок площадки тревоги).
	GetNotificationLog(ctx context.Context, req GetNotificationLogRequest) (GetNotificationLogResponse, error)
	// PurgeTenantData — удаление данных организации (FR-47; R1.5.3):
	// журнал доставки, контактные каналы, порядок событий тревог.
	// Идемпотентно. Вызывает планировщик (шаг саги).
	PurgeTenantData(ctx context.Context, req PurgeTenantDataRequest) (PurgeTenantDataResponse, error)
	// PurgeUserData — уничтожение данных субъекта (FR-48a; R1.5.5):
	// контактные каналы пользователя отзываются, шифротексты адресов
	// стираются. Идемпотентно. Вызывает планировщик.
	PurgeUserData(ctx context.Context, req PurgeUserDataRequest) (PurgeUserDataResponse, error)
	// GetChannelPreferences — предпочтения оповещений пользователя (FR-28,
	// FR-30; R1.6.4): включённые каналы, окно «Не беспокоить», канал
	// критических в окне тишины и версия ETag. Не настраивал — значения
	// по умолчанию (все каналы, окна нет, критические — почтой).
	GetChannelPreferences(ctx context.Context, req GetChannelPreferencesRequest) (GetChannelPreferencesResponse, error)
	// GetPushPolicy — настройка push организации (EN-R2.7c, R2.7.3; 08,
	// раздел 5.7, мера 3): разрешено ли участникам подключать push,
	// решал ли это владелец, и действующий текст предупреждения
	// владельцу. Владелец не решал — push разрешён, только если в
	// организации уже есть действующие push-каналы (подписки до
	// появления выключателя).
	GetPushPolicy(ctx context.Context, req GetPushPolicyRequest) (GetPushPolicyResponse, error)
	// GetPushConfig — параметры подписки на push (R0.8.6, R2.7.3; с R2.5.2
	// — RPC модуля, Gateway их не хранит): подключённые провайдеры,
	// публичный ключ VAPID, действующий текст предупреждения о
	// трансграничной передаче и разрешение владельца организации.
	GetPushConfig(ctx context.Context, req GetPushConfigRequest) (GetPushConfigResponse, error)
	// SetPushPolicy включает либо выключает push в организации (только
	// владелец — право проверяет Gateway). Включение — только с версией
	// предупреждения владельцу OwnerPushNoticeVersion, иначе
	// apperr.Invalid с указателем /ownerNoticeVersion. Выключение
	// отзывает все push-каналы организации в той же транзакции
	// (удаление подписок, мера 3) и возвращает их число. Повтор того же
	// значения безопасен.
	SetPushPolicy(ctx context.Context, req SetPushPolicyRequest) (SetPushPolicyResponse, error)
	// SetChannelPreferences изменяет поля предпочтений из UpdateMask.
	// Версия не совпала с IfMatch — apperr.PreconditionFailed; канал вне
	// перечня, время окна не «ЧЧ:ММ», неизвестный часовой пояс, окно
	// нулевой длины — apperr.Invalid с полем; канал без подтверждённого
	// контакта пользователя — apperr.BadRequest (контракт: 400).
	SetChannelPreferences(ctx context.Context, req SetChannelPreferencesRequest) (SetChannelPreferencesResponse, error)
}

// Перечисления, участвующие в запросах и ответах порта.
type (
	Channel            = domain.Channel
	PushProvider       = domain.PushProvider
	VerificationStatus = domain.VerificationStatus
	DeliveryStatus     = domain.Status
	SuppressionReason  = domain.SuppressionReason
)

// Значения перечислений (каналы — ChannelEmail, ChannelSMS, ChannelPush в
// events.go).
const (
	PushAPNS    = domain.PushAPNS
	PushFCM     = domain.PushFCM
	PushRuStore = domain.PushRuStore
	PushHMS     = domain.PushHMS
	PushWebPush = domain.PushWebPush

	VerificationPending  = domain.StatusPending
	VerificationVerified = domain.StatusVerified
	VerificationRevoked  = domain.StatusRevoked
)

// PageRequest — alveola.common.v1.PageRequest.
type PageRequest struct {
	Cursor string
	// Limit — 0 — по умолчанию 50, не более 200.
	Limit int32
}

// PageResponse — alveola.common.v1.PageResponse.
type PageResponse struct {
	// NextCursor — пусто — страница последняя.
	NextCursor string
}

// ContactChannel — alveola.notifications.v1.ContactChannel.
type ContactChannel struct {
	ChannelID uuid.UUID
	TenantID  uuid.UUID
	UserID    uuid.UUID
	Channel   Channel
	// MaskedAddress — адрес по маске; полного адреса в ответах нет.
	MaskedAddress      string
	VerificationStatus VerificationStatus
	// VerifiedAt — нулевое — не подтверждён.
	VerifiedAt time.Time
	// PushProvider — только у Channel = PUSH.
	PushProvider PushProvider
	// ConsentVersion, ConsentAt — версия и момент принятого согласия;
	// пусто — не требовалось.
	ConsentVersion string
	ConsentAt      time.Time
}

// AddContactChannelRequest — alveola.notifications.v1.AddContactChannelRequest.
// idempotency_key не перенесён — повтор отсекает идемпотентность Gateway,
// повтор после неё — поиск дубликата по имитовставке адреса.
type AddContactChannelRequest struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
	Channel  Channel
	// Address — адрес в открытом виде: только на входе, дальше —
	// шифротекст, имитовставка и маска.
	Address string
	// PushProvider — обязателен при Channel = PUSH и запрещён иначе
	// (FR-27a).
	PushProvider PushProvider
	// ConsentVersion — версия предупреждения о трансграничной передаче,
	// принятого пользователем (CrossBorderNoticeVersion); у push
	// обязательна (NFR-COMPL-3, R0.8.6).
	ConsentVersion string
}

// AddContactChannelResponse — alveola.notifications.v1.AddContactChannelResponse.
type AddContactChannelResponse struct {
	Channel ContactChannel
}

// VerifyContactChannelRequest — alveola.notifications.v1.VerifyContactChannelRequest.
// UserID — расширение относительно .proto: подтверждать можно только
// свой канал (x-required-permission self), а сообщение пользователя не
// несёт (у RemoveContactChannelRequest он есть) — расхождение передаётся
// в R0.10.6.
type VerifyContactChannelRequest struct {
	ChannelID        uuid.UUID
	TenantID         uuid.UUID
	UserID           uuid.UUID
	VerificationCode string
}

// VerifyContactChannelResponse — alveola.notifications.v1.VerifyContactChannelResponse.
type VerifyContactChannelResponse struct {
	Channel ContactChannel
}

// ListContactChannelsRequest — alveola.notifications.v1.ListContactChannelsRequest.
type ListContactChannelsRequest struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
	Page     PageRequest
}

// ListContactChannelsResponse — alveola.notifications.v1.ListContactChannelsResponse
// (ContactChannelList).
type ListContactChannelsResponse struct {
	Channels []ContactChannel
	Page     PageResponse
}

// RemoveContactChannelRequest — alveola.notifications.v1.RemoveContactChannelRequest.
type RemoveContactChannelRequest struct {
	ChannelID uuid.UUID
	TenantID  uuid.UUID
	UserID    uuid.UUID
}

// RemoveContactChannelResponse — alveola.notifications.v1.RemoveContactChannelResponse.
type RemoveContactChannelResponse struct {
	Removed bool
}

// DoNotDisturbWindow — alveola.notifications.v1.DoNotDisturbWindow:
// местное время «ЧЧ:ММ» начала и конца в часовом поясе Timezone (IANA).
type DoNotDisturbWindow struct {
	From     string
	To       string
	Timezone string
}

// ChannelPreferences — alveola.notifications.v1.ChannelPreferences.
type ChannelPreferences struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
	Channels []Channel
	// DoNotDisturb — окно «Не беспокоить»; nil — не задано.
	DoNotDisturb *DoNotDisturbWindow
	// CriticalChannelDuringDND — канал критического оповещения в окне
	// тишины; пусто — почта (CHANNEL_UNSPECIFIED .proto).
	CriticalChannelDuringDND Channel
	// ETag — версия предпочтений (поле etag .proto, заголовок ETag).
	ETag string
}

// Пути SetChannelPreferencesRequest.UpdateMask — имена полей
// ChannelPreferences в .proto.
const (
	PreferenceFieldChannels        = "channels"
	PreferenceFieldDoNotDisturb    = "do_not_disturb"
	PreferenceFieldCriticalChannel = "critical_channel_during_dnd"
)

// GetChannelPreferencesRequest — alveola.notifications.v1.GetChannelPreferencesRequest.
type GetChannelPreferencesRequest struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
}

// GetChannelPreferencesResponse — alveola.notifications.v1.GetChannelPreferencesResponse.
type GetChannelPreferencesResponse struct {
	Preferences ChannelPreferences
}

// SetChannelPreferencesRequest — alveola.notifications.v1.SetChannelPreferencesRequest.
// Поле idempotency_key не перенесено: повтор отсекает Gateway (R0.4.3).
type SetChannelPreferencesRequest struct {
	TenantID    uuid.UUID
	UserID      uuid.UUID
	Preferences ChannelPreferences
	// UpdateMask — изменяемые поля (обязательна: без неё отсутствие
	// перечня каналов неотличимо от «отключить все каналы»).
	UpdateMask []string
	// IfMatch — ожидаемая версия (ChannelPreferences.ETag); пусто — без
	// проверки (поле if_match .proto).
	IfMatch string
}

// SetChannelPreferencesResponse — alveola.notifications.v1.SetChannelPreferencesResponse.
type SetChannelPreferencesResponse struct {
	Preferences ChannelPreferences
}

// SiteFilter — alveola.common.v1.SiteFilter: пустой перечень — все
// площадки; иначе — записи тревог этих площадок (снимок site_id) и, если
// IncludeUnassigned, записи без площадки.
type SiteFilter struct {
	SiteIDs           []uuid.UUID
	IncludeUnassigned bool
}

// GetNotificationLogRequest — alveola.notifications.v1.GetNotificationLogRequest.
// Поле range не перенесено: фильтра по времени в REST нет, и задача,
// которой он понадобится, добавит его вместе с обработкой.
type GetNotificationLogRequest struct {
	TenantID uuid.UUID
	// AlertID — uuid.Nil — все записи.
	AlertID uuid.UUID
	// UserID — uuid.Nil — все адресаты.
	UserID     uuid.UUID
	SiteFilter SiteFilter
	Page       PageRequest
}

// NotificationDelivery — alveola.notifications.v1.NotificationDelivery.
// SiteID, RepeatIndex и SuppressionReason — расширение относительно
// .proto (в сообщении их нет, а журнал REST их показывает: причина
// подавления — критерий US-608) — передано в R0.10.6.
type NotificationDelivery struct {
	DeliveryID uuid.UUID
	TenantID   uuid.UUID
	// AlertID — uuid.Nil — системное уведомление.
	AlertID uuid.UUID
	// SiteID — uuid.Nil — нераспределено либо системное уведомление.
	SiteID uuid.UUID
	// UserID — uuid.Nil — адресат не пользователь (приглашённый).
	UserID            uuid.UUID
	Channel           Channel
	MaskedAddress     string
	Status            DeliveryStatus
	SuppressionReason SuppressionReason
	// PushProvider — снимок провайдера push записи (R2.7.3); пусто — не
	// push либо запись до R2.7.3.
	PushProvider      PushProvider
	ProviderMessageID string
	FailureReason     string
	Attempt           int32
	RepeatIndex       int32
	SentAt            time.Time
	DeliveredAt       time.Time
}

// GetNotificationLogResponse — alveola.notifications.v1.GetNotificationLogResponse
// (NotificationLogPage).
type GetNotificationLogResponse struct {
	Deliveries []NotificationDelivery
	Page       PageResponse
}

// PushPolicy — alveola.notifications.v1.PushPolicy (R2.7.3, EN-R2.7c).
type PushPolicy struct {
	TenantID uuid.UUID
	// Enabled — участники могут подключать push (с учётом правила «не
	// решал»).
	Enabled bool
	// Decided — владелец включал либо выключал push; false — настройки
	// нет.
	Decided bool
	// AcceptedNoticeVersion — версия предупреждения владельцу, принятая
	// при последнем включении; пусто — не принималась.
	AcceptedNoticeVersion string
	// ChangedBy, ChangedAt — кто и когда изменил настройку; нулевые —
	// не менялась.
	ChangedBy uuid.UUID
	ChangedAt time.Time
	// OwnerNotice — действующий текст предупреждения владельцу.
	OwnerNotice PushNotice
}

// PushNotice — alveola.notifications.v1.PushNotice: текст предупреждения
// и его версия.
type PushNotice struct {
	Version string
	Text    string
}

// GetPushConfigRequest — alveola.notifications.v1.GetPushConfigRequest.
type GetPushConfigRequest struct {
	TenantID uuid.UUID
}

// GetPushConfigResponse — alveola.notifications.v1.GetPushConfigResponse.
type GetPushConfigResponse struct {
	// Providers — подключённые провайдеры; порядок не значим.
	Providers []PushProvider
	// VAPIDPublicKey — публичный ключ сервера приложения Web Push; пусто
	// — Web Push выключен.
	VAPIDPublicKey    string
	CrossBorderNotice PushNotice
	// OrganizationEnabled — владелец разрешил push (PushPolicy.Enabled).
	OrganizationEnabled bool
}

// GetPushPolicyRequest — alveola.notifications.v1.GetPushPolicyRequest.
type GetPushPolicyRequest struct {
	TenantID uuid.UUID
}

// GetPushPolicyResponse — alveola.notifications.v1.GetPushPolicyResponse.
type GetPushPolicyResponse struct {
	Policy PushPolicy
}

// SetPushPolicyRequest — alveola.notifications.v1.SetPushPolicyRequest.
// Поле idempotency_key не перенесено: повтор отсекает Gateway, а
// повторное значение ничего не меняет.
type SetPushPolicyRequest struct {
	TenantID uuid.UUID
	// UserID — владелец, меняющий настройку.
	UserID  uuid.UUID
	Enabled bool
	// OwnerNoticeVersion — версия принятого предупреждения владельцу;
	// обязательна при включении.
	OwnerNoticeVersion string
}

// SetPushPolicyResponse — alveola.notifications.v1.SetPushPolicyResponse.
type SetPushPolicyResponse struct {
	Policy PushPolicy
	// RevokedChannels — отозвано push-каналов при выключении.
	RevokedChannels int32
}

// PurgeTenantDataRequest — alveola.notifications.v1.PurgeTenantDataRequest (R1.5.3).
type PurgeTenantDataRequest struct {
	TenantID      uuid.UUID
	DataRequestID uuid.UUID
}

// PurgeTenantDataResponse — alveola.notifications.v1.PurgeTenantDataResponse (R1.5.3).
type PurgeTenantDataResponse struct {
	DeletedDeliveries int64
	DeletedChannels   int64
}

// PurgeUserDataRequest — alveola.notifications.v1.PurgeUserDataRequest (R1.5.5).
type PurgeUserDataRequest struct {
	TenantID      uuid.UUID
	UserID        uuid.UUID
	DataRequestID uuid.UUID
}

// PurgeUserDataResponse — alveola.notifications.v1.PurgeUserDataResponse (R1.5.5).
type PurgeUserDataResponse struct {
	RevokedChannels int32
}
