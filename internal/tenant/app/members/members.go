// Package members — участники организации и их роли (C4 L4
// 10e/08-membership-manager.puml): источник ролей движка авторизации
// (authz.RoleSource) и область действия для отображения
// (GetEffectiveScope, R0.4.3), приглашения с пределом пользователей
// тарифа (invitations.go, R0.4.7, R0.4.11), перечень, смена роли и исключение участника с защитой последнего
// владельца (manage.go, R0.4.8–R0.4.9).
package members

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

// Repository — участники организации (исходящий порт; реализация —
// internal/tenant/adapter/repo.MemberRepo).
type Repository interface {
	// Get — участник организации контекста; domain.ErrMemberNotFound.
	Get(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (domain.Member, error)
	// Insert добавляет участника; domain.ErrUserHasTenant — пользователь
	// уже состоит в организации (своей или чужой).
	Insert(ctx context.Context, tx pgx.Tx, m domain.Member) error
	// ActiveEmailExists — есть ли активный участник с адресом, заданным
	// имитовставкой (FR-28c).
	ActiveEmailExists(ctx context.Context, tx pgx.Tx, mac []byte) (bool, error)
	// UpdateRole сохраняет роль активного участника;
	// domain.ErrMemberNotFound.
	UpdateRole(ctx context.Context, tx pgx.Tx, userID uuid.UUID, role domain.OrgRole) error
	// Remove исключает активного участника с затиранием персональных
	// данных; domain.ErrMemberNotFound.
	Remove(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error
	// List — страница активных участников после курсора.
	List(ctx context.Context, tx pgx.Tx, after MemberCursor, limit int32) ([]domain.Member, error)
	// LockOwners блокирует строки действующих владельцев до конца
	// транзакции и возвращает их идентификаторы.
	LockOwners(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error)
	// ActiveRoles — роли уровня организации активных участников (без
	// участников без роли организации).
	ActiveRoles(ctx context.Context, tx pgx.Tx) (map[uuid.UUID]domain.OrgRole, error)
}

// TenantReader — организация контекста транзакции (название в письме
// приглашения).
type TenantReader interface {
	Current(ctx context.Context, tx pgx.Tx) (domain.Tenant, error)
}

// UserQuota — предел пользователей тарифа (quota.Service, R0.4.11):
// проверка в транзакции, где пользователь добавляется, под блокировкой
// предела организации. Отказ — apperr.QuotaExceeded.
type UserQuota interface {
	// CheckUser — место для нового приглашения: занятое — участники и
	// действующие приглашения.
	CheckUser(ctx context.Context, tx pgx.Tx) (domain.Usage, error)
	// CheckUserAccept — место для принимающего приглашение: занятое —
	// участники.
	CheckUserAccept(ctx context.Context, tx pgx.Tx) (domain.Usage, error)
}

// Sealer — запечатывание секрета ключом платформы (*crypto.Cipher):
// токен приглашения уходит в событие службы доставки запечатанным.
type Sealer interface {
	Seal(plaintext, aad []byte) ([]byte, error)
}

// Emails — поле адреса учётной записи (*crypto.Field с меткой
// domain.AccountEmailField; FR-28c, R0.10.8): адрес шифруется ключом
// организации до транзакции и расшифровывается после неё (хранилище
// ключей открывает собственную транзакцию), ищется — по имитовставке.
type Emails interface {
	Seal(ctx context.Context, tenantID, rowID uuid.UUID, value string) ([]byte, error)
	Open(ctx context.Context, tenantID, rowID uuid.UUID, sealed []byte) (string, error)
	Lookup(tenantID uuid.UUID, value string) ([]byte, error)
	Equal(a, b []byte) bool
}

// errNoEmails — сервис собран без поля адреса (служебная подкоманда без
// ключей), а операции нужен адрес.
var errNoEmails = errors.New("tenant: поле адреса учётной записи не настроено (crypto.master_key, crypto.hmac_key)")

// SealEmail — адрес email строки rowID организации tenantID в виде
// хранилища: шифротекст и имитовставка (FR-28c). Вызывается до
// транзакции модуля.
func SealEmail(ctx context.Context, e Emails, tenantID, rowID uuid.UUID, email string) (domain.SealedEmail, error) {
	if e == nil {
		return domain.SealedEmail{}, errNoEmails
	}
	ct, err := e.Seal(ctx, tenantID, rowID, email)
	if err != nil {
		return domain.SealedEmail{}, fmt.Errorf("tenant: шифрование адреса: %w", err)
	}
	mac, err := e.Lookup(tenantID, email)
	if err != nil {
		return domain.SealedEmail{}, fmt.Errorf("tenant: имитовставка адреса: %w", err)
	}
	return domain.SealedEmail{Ciphertext: ct, MAC: mac}, nil
}

// openEmail — адрес строки rowID из хранилища; шифротекста нет (участник
// исключён) — пустой адрес. Вызывается после транзакции модуля.
func (s *Service) openEmail(ctx context.Context, tenantID, rowID uuid.UUID, se domain.SealedEmail) (string, error) {
	if len(se.Ciphertext) == 0 {
		return "", nil
	}
	if s.emails == nil {
		return "", errNoEmails
	}
	email, err := s.emails.Open(ctx, tenantID, rowID, se.Ciphertext)
	if err != nil {
		return "", fmt.Errorf("tenant: расшифровка адреса: %w", err)
	}
	return email, nil
}

// Relations — отношения движка авторизации (relation.Writer над
// tenants.outbox, R1.3.2): роль участника — отношение
// organization:T#<роль>@user:U, записываемое в транзакции изменения
// участника (authorization-model.md, раздел 4).
type Relations interface {
	SetOrgRole(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, role authz.OrgRole) error
	RemoveOrgMember(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID) error
}

// SiteRoles — роли участника на площадках (siteroles.Service, R1.3.6) в
// транзакции вызывающего: источник ролей и область действия читают их
// вместе с ролью организации, исключение удаляет их (10e/08, removeFlow,
// шаг 4).
type SiteRoles interface {
	ForUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID) ([]domain.SiteRoleGrant, error)
	RemoveUser(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID) error
	All(ctx context.Context, tx pgx.Tx) ([]domain.SiteRoleGrant, error)
}

// Deps — зависимости сервиса.
type Deps struct {
	Pool        *pg.Pool
	Members     Repository
	Invitations Invitations
	Tenants     TenantReader
	// Events — публикатор исходящей таблицы tenants.outbox.
	Events msgbus.Publisher
	// Relations — запись отношений в tenants.outbox (R1.3.2).
	Relations Relations
	// SiteRoles — роли на площадках (R1.3.6).
	SiteRoles SiteRoles
	// Quota — предел пользователей тарифа (R0.4.11).
	Quota UserQuota
	// Sealer — nil: приглашения недоступны (служебные подкоманды
	// процесса без ключа платформы).
	Sealer Sealer
	// Emails — поле адреса учётной записи (R0.10.8); nil — операции с
	// адресом недоступны (служебные подкоманды без ключей).
	Emails Emails
	Clock  clock.Clock
	// Random — источник случайности токенов; nil — crypto/rand.
	Random io.Reader
}

// Service — участники организации.
type Service struct {
	pool        *pg.Pool
	repo        Repository
	invitations Invitations
	tenants     TenantReader
	events      msgbus.Publisher
	relations   Relations
	siteRoles   SiteRoles
	quota       UserQuota
	sealer      Sealer
	emails      Emails
	clock       clock.Clock
	random      io.Reader
}

// New возвращает сервис.
func New(d Deps) *Service {
	return &Service{
		pool: d.Pool, repo: d.Members, invitations: d.Invitations, tenants: d.Tenants,
		events: d.Events, relations: d.Relations, siteRoles: d.SiteRoles, quota: d.Quota, sealer: d.Sealer, emails: d.Emails, clock: d.Clock, random: d.Random,
	}
}

// Проверка на этапе компиляции: сервис — источник ролей движка
// авторизации (13a-technology-stack.md, раздел 13: на R0 — те же
// отношения в таблицах, проверка запросом в PostgreSQL).
var _ authz.RoleSource = (*Service)(nil)

// Roles — authz.RoleSource: роль уровня организации пользователя userID
// из tenants.users и его роли на площадках из tenants.user_site_roles
// (R1.3.6) — источников истины, на каждый запрос (роль из токена для
// решений не читается). Не участник, приглашённый и исключённый — ролей
// нет (Roles{} без ошибки). Ошибка — источник недоступен.
func (s *Service) Roles(ctx context.Context, tenantID, userID uuid.UUID) (authz.Roles, error) {
	role, grants, err := s.activeRoles(ctx, tenantID, userID)
	if err != nil {
		return authz.Roles{}, err
	}
	out := authz.Roles{Org: authz.OrgRole(role)}
	if len(grants) > 0 {
		out.Sites = make(map[uuid.UUID]authz.SiteRole, len(grants))
		for _, g := range grants {
			out.Sites[g.SiteID] = authz.SiteRole(g.Role)
		}
	}
	return out, nil
}

// Проверка на этапе компиляции: перечень ролей участников для обратного
// запроса встроенной реализации (R1.3.9).
var _ authz.RoleLister = (*Service)(nil)

// MemberRoles — authz.RoleLister: роли всех активных участников
// организации tenantID — роль организации и роли на площадках — одной
// транзакцией (один снимок). Участник без ролей в перечень не входит.
func (s *Service) MemberRoles(ctx context.Context, tenantID uuid.UUID) (map[uuid.UUID]authz.Roles, error) {
	out := map[uuid.UUID]authz.Roles{}
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		orgRoles, err := s.repo.ActiveRoles(ctx, tx)
		if err != nil {
			return err
		}
		for user, role := range orgRoles {
			out[user] = authz.Roles{Org: authz.OrgRole(role)}
		}
		if s.siteRoles == nil {
			return nil
		}
		grants, err := s.siteRoles.All(ctx, tx)
		if err != nil {
			return err
		}
		for _, g := range grants {
			r := out[g.UserID]
			if r.Sites == nil {
				r.Sites = map[uuid.UUID]authz.SiteRole{}
			}
			r.Sites[g.SiteID] = authz.SiteRole(g.Role)
			out[g.UserID] = r
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("tenant: роли участников: %w", err)
	}
	return out, nil
}

// GetEffectiveScope — port.Tenant: роль для отображения (GET /me).
func (s *Service) GetEffectiveScope(ctx context.Context, req port.GetEffectiveScopeRequest) (port.GetEffectiveScopeResponse, error) {
	if req.TenantID == uuid.Nil || req.UserID == uuid.Nil {
		return port.GetEffectiveScopeResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/tenant_id", Detail: "организация и пользователь обязательны", Code: "required",
		})
	}
	role, grants, err := s.activeRoles(ctx, req.TenantID, req.UserID)
	if err != nil {
		return port.GetEffectiveScopeResponse{}, err
	}
	scope := port.EffectiveScope{TenantID: req.TenantID, UserID: req.UserID, OrgRole: role, OrgWide: role != ""}
	for _, g := range grants {
		scope.SiteGrants = append(scope.SiteGrants, port.SiteRoleGrantInfo{
			GrantID: g.ID, TenantID: g.TenantID, UserID: g.UserID, SiteID: g.SiteID, Role: g.Role,
			GrantedByUserID: g.GrantedBy, GrantedAt: g.GrantedAt,
		})
	}
	return port.GetEffectiveScopeResponse{Scope: scope}, nil
}

// activeRoles — роль организации и роли на площадках активного
// участника, одной транзакцией (один снимок); пусто — ролей нет.
func (s *Service) activeRoles(ctx context.Context, tenantID, userID uuid.UUID) (domain.OrgRole, []domain.SiteRoleGrant, error) {
	var (
		role   domain.OrgRole
		grants []domain.SiteRoleGrant
	)
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		m, err := s.repo.Get(ctx, tx, userID)
		if errors.Is(err, domain.ErrMemberNotFound) {
			return nil
		}
		if err != nil || m.Status != domain.MemberActive {
			return err
		}
		role = m.Role
		if s.siteRoles == nil {
			return nil
		}
		grants, err = s.siteRoles.ForUser(ctx, tx, userID)
		return err
	})
	if err != nil {
		return "", nil, fmt.Errorf("tenant: роли участника: %w", err)
	}
	return role, grants, nil
}
