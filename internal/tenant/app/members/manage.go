package members

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	adminport "alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

// MemberCursor — ключ страницы перечня участников: пара (joined_at,
// user_id) последнего участника предыдущей страницы. Нулевое значение —
// начало перечня.
type MemberCursor struct {
	JoinedAt time.Time
	UserID   uuid.UUID
}

// ListMembers — port.Tenant (FR-49): активные участники в порядке
// вступления. Исключённые в перечень не входят: их почта и имя затёрты
// (10e/08, anonymizationRule), а участником организации они больше не
// являются. Нераспознанный курсор — пустая последняя страница
// (ListInvitations).
func (s *Service) ListMembers(ctx context.Context, req port.ListMembersRequest) (port.ListMembersResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.ListMembersResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "идентификатор организации не задан", Code: "required",
		})
	}
	after, ok := decodeMemberCursor(req.Cursor)
	if !ok {
		return port.ListMembersResponse{Members: []port.MembershipInfo{}}, nil
	}
	limit := pageLimit(req.Limit)
	var list []domain.Member
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		list, err = s.repo.List(ctx, tx, after, limit+1)
		return err
	})
	if err != nil {
		return port.ListMembersResponse{}, fmt.Errorf("tenant: перечень участников: %w", err)
	}
	out := port.ListMembersResponse{Members: make([]port.MembershipInfo, 0, min(len(list), int(limit)))}
	for i, m := range list {
		if i == int(limit) {
			last := list[i-1]
			out.NextCursor = encodeMemberCursor(MemberCursor{JoinedAt: last.JoinedAt, UserID: last.UserID})
			break
		}
		// Адрес — расшифровкой после транзакции (FR-28c, R0.10.8).
		if m.Email, err = s.openEmail(ctx, req.TenantID, m.UserID, m.SealedEmail); err != nil {
			return port.ListMembersResponse{}, err
		}
		out.Members = append(out.Members, membershipInfo(m))
	}
	return out, nil
}

// AssignRole — port.Tenant (FR-8, FR-49; US-211). В одной транзакции с
// контекстом организации: меняющий и участник — активные участники; роль
// OWNER назначает и отзывает только владелец (domain.CanGrant); та же
// роль — без изменений и без события; понижение последнего владельца —
// apperr.Conflict с пояснением (FR-50, R0.4.9); иначе роль сохраняется, и в
// исходящую таблицу — tenant.member.changed (ROLE_CHANGED) с прежней
// ролью: по нему Gateway завершает сессии участника (10a/03,
// invalidationRule).
//
// Правило последнего владельца (FR-50; 10e/08, lastOwnerRule, R0.4.9)
// проверяется в ТОЙ ЖЕ транзакции под блокировкой строк владельцев
// (LockOwners), взятой ДО чтения участников: два одновременных понижения
// двух последних владельцев иначе видели бы второго владельца и прошли
// бы оба. Блокировка берётся первой, чтобы участник читался уже после
// фиксации конкурента.
//
// Решения о доступе читают роль из tenants.users на каждый запрос
// (RoleSource без кэша), поэтому новая роль действует со следующего же
// запроса участника — и с токеном, выпущенным до смены.
func (s *Service) AssignRole(ctx context.Context, req port.AssignRoleRequest) (port.AssignRoleResponse, error) {
	if req.TenantID == uuid.Nil || req.ChangedByUserID == uuid.Nil {
		return port.AssignRoleResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "организация и меняющий роль обязательны", Code: "required",
		})
	}
	// Пустая роль — снять роль уровня организации (R1.3.6): область
	// действия участника — площадки с ролями.
	if req.Role != "" && !req.Role.Valid() {
		return port.AssignRoleResponse{}, &apperr.Error{Kind: apperr.Invalid, Err: domain.ErrInvalidRole,
			Violations: []apperr.Violation{{Pointer: "/role", Detail: "неизвестная роль", Code: "invalid-enum"}}}
	}
	now := s.clock.Now()
	var target domain.Member
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		owners, err := s.repo.LockOwners(ctx, tx)
		if err != nil {
			return err
		}
		actor, err := s.active(ctx, tx, req.ChangedByUserID)
		if err != nil {
			return err
		}
		if target, err = s.active(ctx, tx, req.UserID); err != nil {
			return err
		}
		if err := domain.CanGrant(actor.Role, target.Role, req.Role); err != nil {
			return err
		}
		if target.Role == req.Role {
			return nil
		}
		if err := domain.KeepsOwner(target.Role, req.Role, len(owners)); err != nil {
			return err
		}
		previous := target.Role
		target.Role = req.Role
		if err := s.repo.UpdateRole(ctx, tx, target.UserID, target.Role); err != nil {
			return err
		}
		if err := s.memberChanged(ctx, tx, target, port.MemberRoleChanged, &previous, now); err != nil {
			return err
		}
		// Журнал действий организации (FR-35a, R2.7.1): назначение роли —
		// выдача, снятие роли уровня организации — отзыв.
		action := adminport.ActivityRoleGranted
		if target.Role == "" {
			action = adminport.ActivityRoleRevoked
		}
		return adminport.PublishActivity(ctx, tx, s.events, adminport.UserActivity(req.TenantID, req.ChangedByUserID,
			action, adminport.TargetMember, target.UserID.String(), uuid.Nil, now))
	})
	if err != nil {
		return port.AssignRoleResponse{}, manageError(err, "смена роли")
	}
	if target.Email, err = s.openEmail(ctx, req.TenantID, target.UserID, target.SealedEmail); err != nil {
		return port.AssignRoleResponse{}, err
	}
	return port.AssignRoleResponse{Membership: membershipInfo(target)}, nil
}

// RemoveMember — port.Tenant (FR-49; US-211). Одна транзакция (10e/08,
// removeFlow): исключающий и участник — активные участники; исключить
// владельца может только владелец, а последнего — никто (FR-50, R0.4.9:
// apperr.Conflict с пояснением); участник — REMOVED с затёртыми почтой
// и именем; в исходящую таблицу — tenant.member.changed (REMOVED) с ролью
// на момент исключения. По событию Identity & Access отключает учётную
// запись у провайдера и обезличивает профиль, Gateway завершает сессии
// (действия во внешних системах — через исходящую таблицу, а не вызовом
// после коммита: 10e/08, idpInTxRule). Отношения участника в движке
// авторизации удаляются записью RELATION в той же транзакции (шаг 5
// removeFlow, R1.3.2); роли на площадках (шаг 4) — строками и
// отношениями по ключу каждой роли (R1.3.6); запись журнала аудита —
// R1.4.2; запись журнала действий организации — событием activity.recorded
// в той же транзакции (R2.7.1).
func (s *Service) RemoveMember(ctx context.Context, req port.RemoveMemberRequest) (port.RemoveMemberResponse, error) {
	if req.TenantID == uuid.Nil || req.RemovedByUserID == uuid.Nil {
		return port.RemoveMemberResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "организация и исключающий обязательны", Code: "required",
		})
	}
	now := s.clock.Now()
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		owners, err := s.repo.LockOwners(ctx, tx)
		if err != nil {
			return err
		}
		actor, err := s.active(ctx, tx, req.RemovedByUserID)
		if err != nil {
			return err
		}
		target, err := s.active(ctx, tx, req.UserID)
		if err != nil {
			return err
		}
		if err := domain.CanGrant(actor.Role, target.Role, ""); err != nil {
			return err
		}
		if err := domain.KeepsOwner(target.Role, "", len(owners)); err != nil {
			return err
		}
		if err := s.repo.Remove(ctx, tx, target.UserID); err != nil {
			return err
		}
		// Шаг 4 removeFlow (сверка R0.10.6, G3-30): роли на площадках
		// удаляются в той же транзакции — иначе повторно приглашённый
		// вернулся бы со старыми правами на площадки.
		if s.siteRoles != nil {
			if err := s.siteRoles.RemoveUser(ctx, tx, req.TenantID, target.UserID); err != nil {
				return err
			}
		}
		role := target.Role
		target.Remove()
		if err := s.memberChanged(ctx, tx, target, port.MemberRemoved, &role, now); err != nil {
			return err
		}
		// Журнал действий организации (FR-35a, R2.7.1).
		return adminport.PublishActivity(ctx, tx, s.events, adminport.UserActivity(req.TenantID, req.RemovedByUserID,
			adminport.ActivityMemberRemoved, adminport.TargetMember, target.UserID.String(), uuid.Nil, now))
	})
	if err != nil {
		return port.RemoveMemberResponse{}, manageError(err, "исключение участника")
	}
	return port.RemoveMemberResponse{Removed: true}, nil
}

// LeaveTx — участник userID сам покидает организацию tenantID в
// транзакции tx: заявка субъекта на уничтожение его данных (FR-48a,
// R1.5.5). Те же следствия, что у исключения (RemoveMember): REMOVED с
// затёртыми почтой и именем, роли на площадках удалены, событие
// tenant.member.changed (REMOVED) — учётная запись отключается, профиль
// обезличивается, каналы отзываются, сессии завершаются. Право на
// исключение не проверяется — субъект распоряжается своими данными сам;
// последнего владельца не удалить (FR-50): отказ apperr.Conflict с тем же
// пояснением, что у исключения.
func (s *Service) LeaveTx(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, now time.Time) error {
	owners, err := s.repo.LockOwners(ctx, tx)
	if err != nil {
		return err
	}
	target, err := s.active(ctx, tx, userID)
	if err != nil {
		return manageError(err, "выход из организации")
	}
	if err := domain.KeepsOwner(target.Role, "", len(owners)); err != nil {
		return manageError(err, "выход из организации")
	}
	if err := s.repo.Remove(ctx, tx, target.UserID); err != nil {
		return err
	}
	if s.siteRoles != nil {
		if err := s.siteRoles.RemoveUser(ctx, tx, tenantID, target.UserID); err != nil {
			return err
		}
	}
	role := target.Role
	target.Remove()
	if err := s.memberChanged(ctx, tx, target, port.MemberRemoved, &role, now); err != nil {
		return err
	}
	// Журнал действий организации (FR-35a, R2.7.1): участник вышел сам —
	// он же субъект записи. Запись хранит только его идентификатор: имя
	// затирается вместе с профилем.
	return adminport.PublishActivity(ctx, tx, s.events, adminport.UserActivity(tenantID, userID,
		adminport.ActivityMemberRemoved, adminport.TargetMember, userID.String(), uuid.Nil, now))
}

// Пояснения отказов для клиента (apperr.Explained): причину показывает
// интерфейс (US-210: «операция отклоняется с указанием причины»).
const lastOwnerDetail = "В организации должен остаться хотя бы один владелец: " +
	"последнего владельца нельзя исключить или понизить. Сначала назначьте владельцем другого участника."

func manageError(err error, op string) error {
	switch {
	case errors.Is(err, domain.ErrLastOwner):
		return apperr.Explained(apperr.Conflict, err, lastOwnerDetail)
	case errors.Is(err, domain.ErrMemberNotFound):
		return apperr.Wrap(apperr.NotFound, err)
	case errors.Is(err, domain.ErrOwnerRoleRequiresOwner):
		return apperr.Wrap(apperr.Forbidden, err)
	default:
		return fmt.Errorf("tenant: %s: %w", op, err)
	}
}

// encodeMemberCursor и decodeMemberCursor — курсор перечня участников:
// base64url от 8 байт отметки вступления (наносекунды Unix) и 16 байт
// идентификатора. Пустой курсор — начало перечня.
func encodeMemberCursor(c MemberCursor) string {
	b := make([]byte, 8, 24)
	binary.BigEndian.PutUint64(b, uint64(c.JoinedAt.UnixNano())) // #nosec G115 -- отметка после 1970 года, знак не теряется
	return base64.RawURLEncoding.EncodeToString(append(b, c.UserID[:]...))
}

func decodeMemberCursor(s string) (MemberCursor, bool) {
	if s == "" {
		return MemberCursor{}, true
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(b) != 24 {
		return MemberCursor{}, false
	}
	ns := int64(binary.BigEndian.Uint64(b[:8])) // #nosec G115 -- обратное преобразование encodeMemberCursor
	return MemberCursor{JoinedAt: time.Unix(0, ns).UTC(), UserID: uuid.UUID(b[8:])}, true
}
