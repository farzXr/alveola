// Package bus — входящие события модуля identity: tenant.member.changed
// (действия у провайдера идентификации при изменении участника).
package bus

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"alveola/internal/identity/domain"
	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
)

// MembersConsumer — имя потребителя tenant.member.changed в шине.
const MembersConsumer = "identity.members"

// MemberAdder — действия у провайдера при добавлении участника
// (internal/identity/app/onboarding.Service).
type MemberAdder interface {
	MemberAdded(ctx context.Context, tenantID, userID uuid.UUID) error
}

// Members — подписчик tenant.member.changed.
type Members struct {
	onboarding MemberAdder
}

// NewMembers возвращает подписчика.
func NewMembers(onboarding MemberAdder) *Members { return &Members{onboarding: onboarding} }

// Subscription — подписка для регистрации в шине до её запуска.
func (c *Members) Subscription() msgbus.Subscription {
	return msgbus.Subscription{
		Topic:    tenantport.TopicTenantMemberChanged,
		Consumer: MembersConsumer,
		Handler:  c.Handle,
	}
}

var errTenantMismatch = errors.New("организация в теле события не совпадает с заголовком tenant_id")

// Handle обрабатывает событие изменения участника. Объём R0.4.3 —
// добавление (ADDED): привязка учётной записи к организации и письмо
// подтверждения адреса. Смена роли и исключение (отключение учётной
// записи, 10e/08, idpInTxRule) — R0.4.8; до неё такие события
// пропускаются.
func (c *Members) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[tenantport.TenantMemberChanged](e)
	if err != nil {
		return err
	}
	if ev.TenantID != e.TenantID {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errTenantMismatch)
	}
	switch ev.ChangeKind {
	case tenantport.MemberAdded:
		err := c.onboarding.MemberAdded(ctx, ev.TenantID, ev.UserID)
		if errors.Is(err, domain.ErrAccountNotFound) {
			// Учётной записи нет у провайдера — повтор не поможет.
			return msgbus.Defect(msgbus.FailureOther, err)
		}
		return err
	case tenantport.MemberRoleChanged, tenantport.MemberRemoved:
		return nil
	default:
		// Вид из более новой схемы — не дефект: пропускается.
		return nil
	}
}
