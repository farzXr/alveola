package bus

import (
	"context"
	"log/slog"

	"github.com/google/uuid"

	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
)

// MembersConsumer — имя потребителя tenant.member.changed в шине
// (06-data-contracts.md, раздел 3.8: Notifications — потребитель топика).
const MembersConsumer = "notification.members"

// MemberChannels — контактные каналы участника (*channels.Manager).
type MemberChannels interface {
	SyncMember(ctx context.Context, tenantID, userID uuid.UUID) error
	RevokeUser(ctx context.Context, tenantID, userID uuid.UUID) (int, error)
}

// Members — подписчик tenant.member.changed: каналы участников
// организации (R0.8.1).
type Members struct {
	channels MemberChannels
	logger   *slog.Logger
}

// NewMembers возвращает подписчика.
func NewMembers(channels MemberChannels, logger *slog.Logger) *Members {
	return &Members{channels: channels, logger: logger}
}

// Subscription — подписка для регистрации в шине до её запуска.
func (c *Members) Subscription() msgbus.Subscription {
	return msgbus.Subscription{
		Topic:    tenantport.TopicTenantMemberChanged,
		Consumer: MembersConsumer,
		Handler:  c.HandleMemberChanged,
	}
}

// HandleMemberChanged:
//
//   - ADDED — заводит канал EMAIL нового участника по адресу его учётной
//     записи: гарантированный канал есть с первой минуты, а не с первой
//     тревоги;
//   - REMOVED — отзывает все каналы исключённого: доставка ему
//     прекращается, шифротексты адресов стираются (персональные данные
//     исключённого больше ни для чего не нужны; tenant.member.changed,
//     «удаление каналов исключённого»);
//   - ROLE_CHANGED и SITE_ROLES_CHANGED (R1.3.6) — ничего: каналы
//     принадлежат участнику, а не роли; кому из участников доставлять,
//     решается при отборе получателей.
//
// Повтор события безопасен: канал находится по имитовставке адреса,
// отозванные повторно не отзываются.
func (c *Members) HandleMemberChanged(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[tenantport.TenantMemberChanged](e)
	if err != nil {
		return err
	}
	if ev.TenantID != e.TenantID {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errTenantMismatch)
	}
	switch ev.ChangeKind {
	case tenantport.MemberAdded:
		return c.channels.SyncMember(ctx, ev.TenantID, ev.UserID)
	case tenantport.MemberRemoved:
		n, err := c.channels.RevokeUser(ctx, ev.TenantID, ev.UserID)
		if err != nil {
			return err
		}
		c.logger.InfoContext(ctx, "каналы исключённого участника отозваны", "user_id", ev.UserID, "channels", n)
		return nil
	case tenantport.MemberRoleChanged, tenantport.MemberSiteRolesChanged:
		return nil
	default:
		return nil
	}
}
