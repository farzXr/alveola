// Package bus — входящие события Gateway: tenant.member.changed —
// завершение сессий BFF участника при смене роли и исключении (C4 L4
// 10a/03-bff-session-manager.puml, invalidationRule; R0.4.8) и сброс
// кэша решений о доступе по субъекту (R1.3.3); device.binding.changed —
// сброс кэша решений по устройству (bindings.go); tenant.status.changed —
// сброс процессного кэша состояния организации на каждой реплике
// (tenantstatus.go, R2.2.2).
package bus

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"alveola/internal/platform/authz"
	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
)

// MembersConsumer — имя потребителя tenant.member.changed в шине.
const MembersConsumer = "gateway.members"

// Sessions — сессии BFF (*session.Manager).
type Sessions interface {
	EndUser(ctx context.Context, userID uuid.UUID) (int, error)
}

// Decisions — сброс кэша положительных решений о доступе
// (scope.DecisionCache, R1.3.3).
type Decisions interface {
	InvalidateSubject(ctx context.Context, tenantID, userID uuid.UUID) error
	InvalidateResource(ctx context.Context, tenantID uuid.UUID, r authz.Resource) error
}

// Revocations — метки отзыва прав для измерения окна отзыва
// (cache.RedisCache.MarkRevoked, R1.3.11).
type Revocations interface {
	MarkRevoked(ctx context.Context, tenantID, userID uuid.UUID, at time.Time) error
}

// Members — подписчик tenant.member.changed.
type Members struct {
	sessions    Sessions
	decisions   Decisions
	revocations Revocations
	logger      *slog.Logger
}

// NewMembers возвращает подписчика; sessions nil — вход через BFF
// выключен, завершать нечего; decisions nil — кэша решений нет.
func NewMembers(sessions Sessions, decisions Decisions, logger *slog.Logger) *Members {
	return &Members{sessions: sessions, decisions: decisions, logger: logger}
}

// TrackRevocations — событие с признаком revoked ставит метку отзыва
// (R1.3.11): первый отказ субъекту после неё — наблюдение окна отзыва.
func (c *Members) TrackRevocations(r Revocations) { c.revocations = r }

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
// С движком авторизации (R1.3.3) положительные решения кэшируются на 25 с:
// по тем же событиям сбрасываются решения участника (10a/03,
// invalidationRule; TC-NFR-SEC7-03) — до сессий, чтобы и запрос по
// токену в заголовке не получил прежнее «разрешено». Сброс — ускорение:
// окно отзыва ограничено сроком жизни решения и без него.
//
// Повтор события безопасен: решений и сессий уже нет, удалять нечего;
// кэш состояния организации (tenantctx) участников не касается.
func (c *Members) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[tenantport.TenantMemberChanged](e)
	if err != nil {
		return err
	}
	if ev.TenantID != e.TenantID {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errTenantMismatch)
	}
	if ev.Revoked && c.revocations != nil {
		// Метка — до сброса кэша: отказ, вызванный сбросом, уже её найдёт.
		if err := c.revocations.MarkRevoked(ctx, ev.TenantID, ev.UserID, ev.ChangedAt.Time); err != nil {
			return err
		}
	}
	switch ev.ChangeKind {
	case tenantport.MemberRoleChanged, tenantport.MemberRemoved:
		if c.decisions != nil {
			if err := c.decisions.InvalidateSubject(ctx, ev.TenantID, ev.UserID); err != nil {
				return err
			}
		}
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
	case tenantport.MemberSiteRolesChanged:
		// Роли на площадках изменились (R1.3.6): прежние положительные
		// решения участника сбрасываются; сессии не завершаются — роли
		// площадок в токен не входят и читаются на каждый запрос.
		if c.decisions == nil {
			return nil
		}
		return c.decisions.InvalidateSubject(ctx, ev.TenantID, ev.UserID)
	case tenantport.MemberAdded:
		return nil
	default:
		// Вид из более новой схемы — не дефект: пропускается.
		return nil
	}
}
