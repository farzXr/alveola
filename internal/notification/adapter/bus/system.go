package bus

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"alveola/internal/notification/domain"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/msgbus"
)

// SystemConsumer — имя потребителя notifications.requested в шине:
// второй вход модуля, отдельный от тревог (10d/01, примечание к
// EventConsumer: приглашение не встаёт в очередь за оповещениями).
const SystemConsumer = "notification.system"

// SystemDispatcher — доставка системного уведомления
// (internal/notification/app/system.Service).
type SystemDispatcher interface {
	SendSystem(ctx context.Context, n domain.SystemNotification) error
}

// Opener — распечатывание секрета ключом платформы (*crypto.Cipher).
type Opener interface {
	Open(sealed, aad []byte) ([]byte, error)
}

// System — подписчик notifications.requested.
type System struct {
	dispatch SystemDispatcher
	opener   Opener
}

// NewSystem возвращает подписчика.
func NewSystem(dispatch SystemDispatcher, opener Opener) *System {
	return &System{dispatch: dispatch, opener: opener}
}

// Subscription — подписка для регистрации в шине до её запуска.
func (c *System) Subscription() msgbus.Subscription {
	return msgbus.Subscription{
		Topic:    notificationport.TopicNotificationRequested,
		Consumer: SystemConsumer,
		Handler:  c.HandleNotificationRequested,
	}
}

// Дефекты запроса: повтор не поможет.
var (
	errNoRequestID      = errors.New("запрос уведомления без request_id")
	errRecipient        = errors.New("адресат приглашения — не адрес электронной почты")
	errSealedToken      = errors.New("токен приглашения не распечатан")
	errInvitationParams = errors.New("неполные подстановки шаблона приглашения")
)

// HandleNotificationRequested обрабатывает запрос системного
// уведомления. Объём R0.4.7 — шаблон INVITATION с адресатом-адресом
// электронной почты; запрос с шаблоном, неизвестным этой версии, —
// пропускается (схема новее потребителя). Секрет из подстановок
// распечатывается здесь, на границе модуля: дальше идёт уже открытое
// значение, и только в память и письмо.
func (c *System) HandleNotificationRequested(ctx context.Context, e msgbus.Event) error {
	if e.Type != notificationport.EventTypeNotificationRequested {
		return nil
	}
	v, err := msgbus.Decode[notificationport.NotificationRequested](e)
	if err != nil {
		return err
	}
	if v.TenantID != e.TenantID {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errTenantMismatch)
	}
	if v.RequestID == uuid.Nil {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errNoRequestID)
	}
	switch v.Template {
	case notificationport.TemplateInvitation:
		n, err := c.invitation(v)
		if err != nil {
			return msgbus.Defect(msgbus.FailureSchemaInvalid, err)
		}
		return c.dispatch.SendSystem(ctx, n)
	case notificationport.TemplateQuotaWarning:
		// Письмо о пороге отправляет подписчик usage.threshold.reached
		// (Quota, R1.6.5): адресаты — владельцы, которых производитель
		// события не знает; запросом notifications.requested оно не
		// приходит.
		return nil
	default:
		return nil
	}
}

// invitation — уведомление-приглашение из запроса v.
func (c *System) invitation(v notificationport.NotificationRequested) (domain.SystemNotification, error) {
	r := v.Recipient
	if r.Channel == nil || *r.Channel != notificationport.ChannelEmail || r.Address == nil || *r.Address == "" {
		return domain.SystemNotification{}, errRecipient
	}
	org, role := v.Params[notificationport.ParamOrganizationName], v.Params[notificationport.ParamRole]
	expires, err := time.Parse(time.RFC3339, v.Params[notificationport.ParamExpiresAt])
	if err != nil || org == "" || role == "" {
		return domain.SystemNotification{}, errInvitationParams
	}
	sealed, err := base64.RawURLEncoding.DecodeString(v.Params[notificationport.ParamSealedInvitationToken])
	if err != nil {
		return domain.SystemNotification{}, fmt.Errorf("%w: %w", errSealedToken, err)
	}
	token, err := c.opener.Open(sealed, []byte(v.RequestID.String()))
	if err != nil {
		return domain.SystemNotification{}, fmt.Errorf("%w: %w", errSealedToken, err)
	}
	return domain.SystemNotification{
		RequestID:        v.RequestID,
		TenantID:         v.TenantID,
		Template:         domain.TemplateInvitation,
		Channel:          domain.ChannelEmail,
		Address:          *r.Address,
		OrganizationName: org,
		Role:             role,
		ExpiresAt:        expires.UTC(),
		Secret:           string(token),
	}, nil
}
