package domain

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// ErrDeliveryNotFound — записи журнала доставки нет в организации
// контекста.
var ErrDeliveryNotFound = errors.New("notification: запись журнала доставки не найдена")

// SystemTemplate — шаблон системного уведомления (06-data-contracts.md,
// раздел 3.7; notifications.proto, SystemTemplate без префикса).
type SystemTemplate string

// Шаблоны системных уведомлений, которые отправляет служба доставки.
// Остальные (неудачное списание, код подтверждения канала, готовность
// выгрузки) добавляют задачи, которые их отправляют.
const (
	// TemplateInvitation — приглашение в организацию (FR-7, R0.4.7).
	TemplateInvitation SystemTemplate = "INVITATION"
	// TemplateQuotaWarning — занятое ресурса достигло 80 % предела тарифа
	// (FR-12; 14-pricing-model.md, раздел 4; R1.6.5).
	TemplateQuotaWarning SystemTemplate = "QUOTA_WARNING"
)

// SystemNotification — системное уведомление адресату, заданному
// адресом: уведомление, не связанное с тревогой (06, раздел 3.7).
// Системные уведомления обходят настройки «Не беспокоить» и предпочтения
// каналов: адресат и канал заданы в самом запросе.
type SystemNotification struct {
	// RequestID — ключ идемпотентности: он же delivery_id записи журнала.
	RequestID uuid.UUID
	TenantID  uuid.UUID
	Template  SystemTemplate
	Channel   Channel
	// Address — адрес получателя в открытом виде; в журнал — по маске.
	Address string
	// OrganizationName, Role, ExpiresAt — подстановки шаблона
	// INVITATION.
	OrganizationName string
	Role             string
	ExpiresAt        time.Time
	// Secret — секрет для адресата (токен приглашения), уже распечатанный.
	// Только в памяти и в письме: ни в журнал доставки, ни в журнал
	// процесса не попадает.
	Secret string
	// Resource, Current, Limit, DeviceID — подстановки шаблона
	// QUOTA_WARNING: ресурс (devices, rules, users), занятое, предел и
	// устройство предела правил (uuid.Nil у остальных ресурсов).
	Resource string
	Current  int32
	Limit    int32
	DeviceID uuid.UUID
}

// NewSystemDelivery — новая запись журнала: системное уведомление n на
// адрес с маской masked, ещё не отправленное. Идентификатор записи —
// ключ идемпотентности запроса: повтор события находит её, а не
// создаёт вторую.
func NewSystemDelivery(n SystemNotification, masked string) Delivery {
	return Delivery{
		ID:            n.RequestID,
		TenantID:      n.TenantID,
		Channel:       n.Channel,
		Status:        StatusQueued,
		AddressMasked: masked,
	}
}
