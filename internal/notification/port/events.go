package port

import (
	"github.com/google/uuid"

	"alveola/internal/notification/domain"
	"alveola/internal/platform/msgbus"
)

// Топик и тип запроса системного уведомления (06-data-contracts.md,
// раздел 3.7: notifications.requested.v1, NotificationRequested.avsc):
// уведомления, не связанные с тревогой, — письмо-приглашение (FR-7),
// сообщение о неудачном списании (FR-43), код подтверждения канала
// (FR-28).
//
// Тип объявлен здесь, у ПОТРЕБИТЕЛЯ, вопреки правилу «тип события — у
// производителя» (00-conventions.md, раздел 11.1): производителей у
// топика несколько (Tenant Management — приглашения, биллинг — R3), а
// схема одна — вход службы доставки. Производитель импортирует этот
// пакет, как импортировал бы порт производителя потребитель.
const (
	TopicNotificationRequested     = "notifications.requested.v1"
	EventTypeNotificationRequested = "alveola.notification.v1.NotificationRequested"
)

// SystemTemplate — шаблон системного уведомления; значения — символы
// перечисления SystemTemplate схемы (06, раздел 3.7).
type SystemTemplate string

// Шаблоны системных уведомлений. Обрабатываются те, которые отправляют
// реализованные задачи; запрос с неизвестным потребителю шаблоном
// пропускается (схема новее потребителя).
const (
	// TemplateInvitation — приглашение в организацию (FR-7, R0.4.7).
	TemplateInvitation SystemTemplate = "INVITATION"
	// TemplateQuotaWarning — 80 % предела тарифа (R1.6.5): шаблон есть в
	// перечне SystemTemplate; письмо отправляет подписчик
	// usage.threshold.reached модуля, а не запрос notifications.requested.
	TemplateQuotaWarning SystemTemplate = "QUOTA_WARNING"
)

// ChannelKind — канал адресата, заданного адресом (RecipientAddress).
// Значения — те же, что у канала доставки (domain.Channel): с R0.8.1
// перечисление одно на порт (Channel, notifications.go).
type ChannelKind = domain.Channel

// Каналы адресата и контактных каналов.
const (
	ChannelEmail = domain.ChannelEmail
	ChannelSMS   = domain.ChannelSMS
	ChannelPush  = domain.ChannelPush
)

// Recipient — адресат: объединение RecipientUser | RecipientAddress
// схемы. Задано ровно одно: UserID — получатель — пользователь
// платформы; Channel и Address — получатель задан адресом (приглашённый,
// у которого учётной записи в организации ещё нет).
//
// Поля с omitempty — исключение из правила «необязательное поле — null
// явно» (00-conventions.md, раздел 11.1): это не необязательные поля, а
// поля разных вариантов объединения записей, и в JSON присутствуют только
// поля заданного варианта. Кодек Avro шины Kafka выбирает вариант по
// составу полей (R2.2.3); с явными null объект не подходил бы ни одному.
type Recipient struct {
	UserID  *uuid.UUID   `json:"user_id,omitempty"`
	Channel *ChannelKind `json:"channel,omitempty"`
	Address *string      `json:"address,omitempty"`
}

// NotificationRequested — тело события notifications.requested.
//
// Params — подстановки шаблона. Персональные данные сверх адреса сюда не
// помещаются (06, раздел 3.7). Секрет, который должен дойти до адресата
// (токен приглашения), передаётся ЗАПЕЧАТАННЫМ ключом платформы
// (platform/crypto, AAD — RequestID): тело события хранится в исходящей
// таблице производителя после доставки, а токен приглашения существует
// в открытом виде только в письме (10e/08, Invitation).
type NotificationRequested struct {
	// RequestID — ключ идемпотентности доставки: повтор события с тем же
	// ключом второго письма не даёт.
	RequestID   uuid.UUID         `json:"request_id"`
	TenantID    uuid.UUID         `json:"tenant_id"`
	Template    SystemTemplate    `json:"template"`
	Recipient   Recipient         `json:"recipient"`
	Params      map[string]string `json:"params"`
	RequestedAt msgbus.Millis     `json:"requested_at"`
}

// Подстановки шаблона INVITATION.
const (
	// ParamOrganizationName — название организации.
	ParamOrganizationName = "organization_name"
	// ParamRole — роль приглашённого (OrgRole без префикса).
	ParamRole = "role"
	// ParamExpiresAt — срок действия приглашения, RFC 3339 в UTC.
	ParamExpiresAt = "expires_at"
	// ParamSealedInvitationToken — токен приглашения, запечатанный
	// crypto.Cipher ключом платформы с AAD = RequestID в текстовом виде,
	// в base64url без дополнения.
	ParamSealedInvitationToken = "invitation_token_sealed"
)
