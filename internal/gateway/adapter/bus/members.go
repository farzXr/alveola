// Package bus — входящие события Gateway: tenant.member.changed —
// завершение сессий BFF участника при смене роли и исключении (C4 L4
// 10a/03-bff-session-manager.puml, invalidationRule; R0.4.8).
package bus

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"

	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
)

// MembersConsumer — имя потребителя tenant.member.changed в шине.
const MembersConsumer = "gateway.members"

// Sessions — сессии BFF (*session.Manager).
type Sessions interface {
	EndUser(ctx context.Context, userID uuid.UUID) (int, error)
}

// Members — подписчик tenant.member.changed.
type Members struct {
	sessions Sessions
	logger   *slog.Logger
}

// NewMembers возвращает подписчика; sessions nil — вход через BFF
// выключен, завершать нечего.
func NewMembers(sessions Sessions, logger *slog.Logger) *Members {
	return &Members{sessions: sessions, logger: logger}
}

// Subscription — подписка для регистрации в шине до её запуска.
func (c *Members) Subscription() msgbus.Subscription {
	return msgbus.Subscription{
		Topic:    tenantport.TopicTenantMemberChanged,
		Consumer: MembersConsumer,
		Handler:  c.Handle,
	}
}

var errTenantMismatch = errors.New("организация в теле события не совпадает с заголовком tenant_id")

// Handle завершает все сессии BFF участника при смене роли (ROLE_CHANGED)
// и исключении (REMOVED): содержимое токена сессии фиксировано на часы,
// и сессия исключённого оставалась бы действительной до истечения —
// с доступом к профилю и перечню организаций, хотя прав в организации
// у него уже нет (10a/03, invalidationRule). Решения о доступе от этого
// не зависят: роль читается из tenants.users на каждый запрос, и
// исключённый получает отказ ещё до обработки события.
//
// Повтор события безопасен: сессий уже нет, удалять нечего. Кэша решений
// о доступе на R0 нет (10a/07 — с движком авторизации, R1), сбрасывать
// его не нужно; кэш состояния организации (tenantctx) участников не
// касается.
func (c *Members) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[tenantport.TenantMemberChanged](e)
	if err != nil {
		return err
	}
	if ev.TenantID != e.TenantID {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errTenantMismatch)
	}
	switch ev.ChangeKind {
	case tenantport.MemberRoleChanged, tenantport.MemberRemoved:
		if c.sessions == nil {
			return nil
		}
		n, err := c.sessions.EndUser(ctx, ev.UserID)
		if err != nil {
			return err
		}
		c.logger.InfoContext(ctx, "сессии участника завершены", "user_id", ev.UserID,
			"change_kind", string(ev.ChangeKind), "sessions", n)
		return nil
	case tenantport.MemberAdded:
		return nil
	default:
		// Вид из более новой схемы — не дефект: пропускается.
		return nil
	}
}
