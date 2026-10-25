// Package siteroles — роли пользователей на площадках (C4 L4
// 10e/03-site-role-manager.puml; BR-28, FR-55, FR-56, FR-60; US-207,
// US-208; alveola.tenant.v1.TenantService: GrantSiteRole,
// RevokeSiteRole, ListSiteRoles; R1.3.6).
//
// Роль на площадке — строка tenants.user_site_roles (источник истины) и
// отношение site:S#<роль>@user:U движка авторизации, записываемое через
// tenants.outbox в той же транзакции (authorization-model.md, раздел 4).
// Ключ упорядочивания отношения — пара «площадка, пользователь»
// (relation.SiteRoleKey): выдача, замена и отзыв одной роли применяются
// строго по порядку, и повтор выдачи после отзыва не восстанавливает
// отозванное. Удаление ролей при исключении участника и при удалении
// площадки пишется тем же ключом, а не общим удалением «всех отношений»:
// иначе ожидающая публикации выдача прошла бы после удаления (у записей
// разных ключей порядок задаёт только приоритет).
//
// Объединение прав организации и площадки (FR-56) вычисляет движок: здесь
// только свод ролей; источник ролей встроенной реализации порта
// авторизации (authz.RoleSource) читает их через ForUser.
package siteroles

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	adminport "alveola/internal/admin/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

// Repository — роли на площадках (исходящий порт; реализация —
// internal/tenant/adapter/repo.SiteRoleRepo). Методы работают в
// транзакции вызывающего с контекстом организации.
type Repository interface {
	// Upsert выдаёт либо заменяет роль; возвращает строку и прежнюю роль.
	Upsert(ctx context.Context, tx pgx.Tx, g domain.SiteRoleGrant) (domain.SiteRoleGrant, domain.SiteRole, error)
	Get(ctx context.Context, tx pgx.Tx, userID, siteID uuid.UUID) (domain.SiteRoleGrant, error)
	Delete(ctx context.Context, tx pgx.Tx, userID, siteID uuid.UUID) error
	ForUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID) ([]domain.SiteRoleGrant, error)
	BySite(ctx context.Context, tx pgx.Tx, siteID uuid.UUID, after Cursor, limit int32) ([]domain.SiteRoleGrant, error)
	DeleteForUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID) ([]domain.SiteRoleGrant, error)
	DeleteForSite(ctx context.Context, tx pgx.Tx, siteID uuid.UUID) ([]domain.SiteRoleGrant, error)
	// All — роли активных участников организации контекста.
	All(ctx context.Context, tx pgx.Tx) ([]domain.SiteRoleGrant, error)
}

// Members — участник организации контекста (MemberRepo.Get).
type Members interface {
	Get(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (domain.Member, error)
}

// Sites — действующая площадка организации контекста (SiteRepo.Get).
type Sites interface {
	Get(ctx context.Context, tx pgx.Tx, id uuid.UUID, forUpdate bool) (domain.Site, error)
}

// Relations — отношения ролей площадок в движке (relation.Writer над
// tenants.outbox).
type Relations interface {
	SetSiteRole(ctx context.Context, tx pgx.Tx, tenantID, siteID, userID uuid.UUID, role authz.SiteRole) error
	RemoveSiteRole(ctx context.Context, tx pgx.Tx, tenantID, siteID, userID uuid.UUID) error
}

// Emails — расшифровка адреса участника (members.Emails, FR-28c).
type Emails interface {
	Open(ctx context.Context, tenantID, rowID uuid.UUID, sealed []byte) (string, error)
}

// Deps — зависимости сервиса.
type Deps struct {
	Pool      *pg.Pool
	Repo      Repository
	Members   Members
	Sites     Sites
	Relations Relations
	// Events — публикатор tenants.outbox (tenant.member.changed).
	Events msgbus.Publisher
	// Emails — nil: адреса в перечне ролей площадки не заполняются
	// (служебные подкоманды без ключей).
	Emails Emails
	Clock  clock.Clock
}

// Service — роли на площадках.
type Service struct {
	pool      *pg.Pool
	repo      Repository
	members   Members
	sites     Sites
	relations Relations
	events    msgbus.Publisher
	emails    Emails
	clock     clock.Clock
}

// New возвращает сервис.
func New(d Deps) *Service {
	return &Service{pool: d.Pool, repo: d.Repo, members: d.Members, sites: d.Sites, relations: d.Relations,
		events: d.Events, emails: d.Emails, clock: d.Clock}
}

// GrantSiteRole — port.Tenant (10e/03, grantFlow). В одной транзакции:
// участник активен, площадка действующая, роль сохраняется (замена
// прежней — той же строкой), отношение и событие — в исходящую таблицу.
// Та же роль повторно — без изменений, событий и записей outbox:
// повторный запрос идемпотентен.
func (s *Service) GrantSiteRole(ctx context.Context, req port.GrantSiteRoleRequest) (port.GrantSiteRoleResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.GrantSiteRoleResponse{}, errNoTenant
	}
	id, err := uuid.NewV7()
	if err != nil {
		return port.GrantSiteRoleResponse{}, fmt.Errorf("tenant: идентификатор роли площадки: %w", err)
	}
	now := s.clock.Now()
	grant, err := domain.NewSiteRoleGrant(id, req.TenantID, req.UserID, req.SiteID, req.Role, req.GrantedByUserID, now)
	if err != nil {
		return port.GrantSiteRoleResponse{}, invalid(err)
	}
	var saved domain.SiteRoleGrant
	err = s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		member, err := s.active(ctx, tx, req.UserID)
		if err != nil {
			return err
		}
		if _, err := s.sites.Get(ctx, tx, req.SiteID, false); err != nil {
			return err
		}
		if existing, err := s.repo.Get(ctx, tx, req.UserID, req.SiteID); err == nil && existing.Role == req.Role {
			saved = existing
			return nil
		} else if err != nil && !errors.Is(err, domain.ErrSiteRoleNotFound) {
			return err
		}
		var previous domain.SiteRole
		if saved, previous, err = s.repo.Upsert(ctx, tx, grant); err != nil {
			return err
		}
		if err := s.relations.SetSiteRole(ctx, tx, req.TenantID, req.SiteID, req.UserID, authz.SiteRole(req.Role)); err != nil {
			return err
		}
		// Замена роли младшей — отзыв прав (R1.3.11).
		if err := s.changed(ctx, tx, member, req.Role.Rank() < previous.Rank(), now); err != nil {
			return err
		}
		// Журнал действий организации (FR-35a, R2.7.1).
		return adminport.PublishActivity(ctx, tx, s.events, adminport.UserActivity(req.TenantID, req.GrantedByUserID,
			adminport.ActivitySiteRoleGranted, adminport.TargetMember, req.UserID.String(), req.SiteID, now))
	})
	if err != nil {
		return port.GrantSiteRoleResponse{}, roleError(err, "выдача роли на площадке")
	}
	return port.GrantSiteRoleResponse{Grant: info(saved, "")}, nil
}

// RevokeSiteRole — port.Tenant: строка удаляется, удаление отношения
// пишется с приоритетом отзыва (10e/03, revokePriority: задержка отзыва
// — показатель безопасности).
func (s *Service) RevokeSiteRole(ctx context.Context, req port.RevokeSiteRoleRequest) (port.RevokeSiteRoleResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.RevokeSiteRoleResponse{}, errNoTenant
	}
	now := s.clock.Now()
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		if err := s.repo.Delete(ctx, tx, req.UserID, req.SiteID); err != nil {
			return err
		}
		if err := s.relations.RemoveSiteRole(ctx, tx, req.TenantID, req.SiteID, req.UserID); err != nil {
			return err
		}
		member, err := s.members.Get(ctx, tx, req.UserID)
		if err != nil {
			return err
		}
		if err := s.changed(ctx, tx, member, true, now); err != nil {
			return err
		}
		// Журнал действий организации (FR-35a, R2.7.1).
		return adminport.PublishActivity(ctx, tx, s.events, adminport.UserActivity(req.TenantID, req.RevokedByUserID,
			adminport.ActivitySiteRoleRevoked, adminport.TargetMember, req.UserID.String(), req.SiteID, now))
	})
	if err != nil {
		return port.RevokeSiteRoleResponse{}, roleError(err, "отзыв роли на площадке")
	}
	return port.RevokeSiteRoleResponse{Revoked: true}, nil
}

// Пределы страницы перечня (контракт: limit 1…200).
const (
	defaultPageLimit int32 = 50
	maxPageLimit     int32 = 200
)

// Cursor — ключ страницы перечня ролей площадки: момент выдачи и
// идентификатор последней роли предыдущей страницы. Нулевое — начало.
type Cursor struct {
	GrantedAt time.Time `json:"t"`
	GrantID   uuid.UUID `json:"i"`
}

var errListTarget = apperr.InvalidInput(apperr.Violation{
	Pointer: "/site_id", Detail: "задаётся ровно одно из site_id и user_id", Code: "required",
})

// ListSiteRoles — port.Tenant. По площадке — страница ролей активных
// участников в порядке выдачи с адресами; площадки нет — apperr.NotFound.
// По пользователю — все его роли (не более числа площадок тарифа), одной
// страницей. Нераспознанный курсор — пустая последняя страница.
func (s *Service) ListSiteRoles(ctx context.Context, req port.ListSiteRolesRequest) (port.ListSiteRolesResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.ListSiteRolesResponse{}, errNoTenant
	}
	if (req.SiteID == uuid.Nil) == (req.UserID == uuid.Nil) {
		return port.ListSiteRolesResponse{}, errListTarget
	}
	if req.UserID != uuid.Nil {
		var list []domain.SiteRoleGrant
		err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
			list, err = s.repo.ForUser(ctx, tx, req.UserID)
			return err
		})
		if err != nil {
			return port.ListSiteRolesResponse{}, fmt.Errorf("tenant: роли пользователя на площадках: %w", err)
		}
		out := port.ListSiteRolesResponse{Grants: make([]port.SiteRoleGrantInfo, 0, len(list))}
		for _, g := range list {
			out.Grants = append(out.Grants, info(g, ""))
		}
		return out, nil
	}
	after, ok := decodeCursor(req.Page.Cursor)
	if !ok {
		return port.ListSiteRolesResponse{Grants: []port.SiteRoleGrantInfo{}}, nil
	}
	limit := req.Page.Limit
	if limit <= 0 {
		limit = defaultPageLimit
	}
	limit = min(limit, maxPageLimit)
	var list []domain.SiteRoleGrant
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		if _, err := s.sites.Get(ctx, tx, req.SiteID, false); err != nil {
			return err
		}
		list, err = s.repo.BySite(ctx, tx, req.SiteID, after, limit+1)
		return err
	})
	if err != nil {
		return port.ListSiteRolesResponse{}, roleError(err, "перечень ролей площадки")
	}
	out := port.ListSiteRolesResponse{Grants: make([]port.SiteRoleGrantInfo, 0, min(len(list), int(limit)))}
	if len(list) > int(limit) {
		last := list[limit-1]
		out.Page.NextCursor = encodeCursor(Cursor{GrantedAt: last.GrantedAt, GrantID: last.ID})
		list = list[:limit]
	}
	for _, g := range list {
		email, err := s.openEmail(ctx, g)
		if err != nil {
			return port.ListSiteRolesResponse{}, err
		}
		out.Grants = append(out.Grants, info(g, email))
	}
	return out, nil
}

// ForUser — роли пользователя userID на площадках в транзакции tx
// вызывающего (источник ролей встроенной реализации порта авторизации и
// область действия для отображения: members.Service).
func (s *Service) ForUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID) ([]domain.SiteRoleGrant, error) {
	return s.repo.ForUser(ctx, tx, userID)
}

// All — роли на площадках всех активных участников организации
// контекста в транзакции tx вызывающего (перечень ролей для обратного
// запроса встроенной реализации порта авторизации, R1.3.9).
func (s *Service) All(ctx context.Context, tx pgx.Tx) ([]domain.SiteRoleGrant, error) {
	return s.repo.All(ctx, tx)
}

// RemoveUser — все роли исключаемого участника m (10e/08, removeFlow,
// шаг 4: иначе при повторном приглашении он вернулся бы со старыми
// правами на площадки) в транзакции исключения: строки и отношения —
// по ключу каждой роли, в порядке площадок.
func (s *Service) RemoveUser(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID) error {
	removed, err := s.repo.DeleteForUser(ctx, tx, userID)
	if err != nil {
		return err
	}
	for _, g := range removed {
		if err := s.relations.RemoveSiteRole(ctx, tx, tenantID, g.SiteID, userID); err != nil {
			return err
		}
	}
	return nil
}

// RemoveSite — все роли удаляемой площадки siteID (FR-59: «выданные на
// площадку роли при успешном удалении отзываются») в транзакции удаления:
// строки, отношения по ключу каждой роли и событие каждому участнику —
// его решения о доступе в кэше Gateway сбрасываются.
func (s *Service) RemoveSite(ctx context.Context, tx pgx.Tx, tenantID, siteID uuid.UUID) error {
	removed, err := s.repo.DeleteForSite(ctx, tx, siteID)
	if err != nil {
		return err
	}
	now := s.clock.Now()
	for _, g := range removed {
		if err := s.relations.RemoveSiteRole(ctx, tx, tenantID, siteID, g.UserID); err != nil {
			return err
		}
		member, err := s.members.Get(ctx, tx, g.UserID)
		if err != nil {
			return err
		}
		if err := s.changed(ctx, tx, member, true, now); err != nil {
			return err
		}
	}
	return nil
}

// active — активный участник; иначе domain.ErrMemberNotFound (роль
// выдаётся только участнику организации).
func (s *Service) active(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (domain.Member, error) {
	m, err := s.members.Get(ctx, tx, userID)
	if err != nil {
		return domain.Member{}, err
	}
	if m.Status != domain.MemberActive {
		return domain.Member{}, domain.ErrMemberNotFound
	}
	return m, nil
}

// changed публикует tenant.member.changed (SITE_ROLES_CHANGED) об
// участнике m: роль уровня организации не меняется, и прежняя равна
// текущей; revoked — изменение сужает права (отзыв, понижение, удаление
// площадки; R1.3.11).
func (s *Service) changed(ctx context.Context, tx pgx.Tx, m domain.Member, revoked bool, now time.Time) error {
	role := m.Role
	payload, err := json.Marshal(port.TenantMemberChanged{
		TenantID: m.TenantID, UserID: m.UserID, ChangeKind: port.MemberSiteRolesChanged,
		OrgRole: role, PreviousOrgRole: &role, Revoked: revoked, ChangedAt: msgbus.At(now),
	})
	if err != nil {
		return fmt.Errorf("tenant: тело события: %w", err)
	}
	return s.events.Publish(ctx, tx, msgbus.Event{
		Topic: port.TopicTenantMemberChanged, Type: port.EventTypeTenantMemberChanged,
		TenantID: m.TenantID, Key: msgbus.PartitionKey(m.TenantID, uuid.Nil), Payload: payload, OccurredAt: now,
	})
}

// openEmail — адрес участника роли g (после транзакции: хранилище ключей
// открывает собственную); без поля адреса или шифротекста — пусто.
func (s *Service) openEmail(ctx context.Context, g domain.SiteRoleGrant) (string, error) {
	if s.emails == nil || len(g.SealedEmail.Ciphertext) == 0 {
		return "", nil
	}
	email, err := s.emails.Open(ctx, g.TenantID, g.UserID, g.SealedEmail.Ciphertext)
	if err != nil {
		return "", fmt.Errorf("tenant: расшифровка адреса: %w", err)
	}
	return email, nil
}

func info(g domain.SiteRoleGrant, email string) port.SiteRoleGrantInfo {
	return port.SiteRoleGrantInfo{
		GrantID: g.ID, TenantID: g.TenantID, UserID: g.UserID, SiteID: g.SiteID, Role: g.Role,
		GrantedByUserID: g.GrantedBy, GrantedAt: g.GrantedAt, Email: email,
	}
}

var errNoTenant = apperr.InvalidInput(apperr.Violation{
	Pointer: "/tenant_id", Detail: "идентификатор организации не задан", Code: "required",
})

// invalid — нарушение проверки полей запроса.
func invalid(err error) error {
	var v apperr.Violation
	switch {
	case errors.Is(err, domain.ErrOwnerOnSite):
		v = apperr.Violation{Pointer: "/role", Detail: "роль owner на площадку не назначается (FR-60)", Code: "owner-on-site"}
	case errors.Is(err, domain.ErrInvalidSiteRole):
		v = apperr.Violation{Pointer: "/role", Detail: "неизвестная роль площадки", Code: "invalid-enum"}
	default:
		v = apperr.Violation{Pointer: "/user_id", Detail: "пользователь, площадка и автор обязательны", Code: "required"}
	}
	return &apperr.Error{Kind: apperr.Invalid, Err: err, Violations: []apperr.Violation{v}}
}

// roleError — вид ошибки на границе модуля. Нет участника, площадки или
// роли — NotFound: чужие и несуществующие неразличимы (FR-51).
func roleError(err error, op string) error {
	switch {
	case apperr.KindOf(err) != apperr.Internal:
		return err
	case errors.Is(err, domain.ErrMemberNotFound), errors.Is(err, domain.ErrSiteNotFound),
		errors.Is(err, domain.ErrSiteRoleNotFound):
		return apperr.Wrap(apperr.NotFound, err)
	default:
		return fmt.Errorf("tenant: %s: %w", op, err)
	}
}

// encodeCursor и decodeCursor — курсор перечня: base64url от JSON
// Cursor. Пустой — начало перечня.
func encodeCursor(c Cursor) string {
	b, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s string) (Cursor, bool) {
	if s == "" {
		return Cursor{}, true
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Cursor{}, false
	}
	var c Cursor
	if err := json.Unmarshal(b, &c); err != nil || c.GrantID == uuid.Nil {
		return Cursor{}, false
	}
	return c, true
}
