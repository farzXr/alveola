package authz

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"alveola/internal/platform/apperr"
)

// OrgRole — роль уровня организации; значения — alveola.common.v1.OrgRole
// без префикса (00-conventions.md, раздел 6), источник истины —
// tenants.users.org_role.
type OrgRole string

// Роли уровня организации.
const (
	OrgOwner    OrgRole = "OWNER"
	OrgAdmin    OrgRole = "ADMIN"
	OrgOperator OrgRole = "OPERATOR"
	OrgViewer   OrgRole = "VIEWER"
)

// SiteRole — роль уровня площадки (alveola.common.v1.SiteRole). Роли
// OWNER на площадке нет (FR-60).
type SiteRole string

// Роли уровня площадки.
const (
	SiteAdmin    SiteRole = "ADMIN"
	SiteOperator SiteRole = "OPERATOR"
	SiteViewer   SiteRole = "VIEWER"
)

// Roles — роли субъекта в его организации.
type Roles struct {
	// Org — роль уровня организации; пустая — роли нет (не участник или
	// только роли площадок).
	Org OrgRole
	// Sites — роли на площадках организации.
	Sites map[uuid.UUID]SiteRole
}

// RoleSource — источник ролей: на R0 модуль tenant запросом к
// tenants.users (org_role) и, с появлением площадок, к
// tenants.user_site_roles (13a-technology-stack.md, раздел 13: «те же
// отношения в таблицах, проверка запросом в PostgreSQL»). platform не
// импортирует модули, поэтому источник — порт, а реализацию подставляет
// Wire в cmd/ (go-module-structure.md, раздел 2.3).
//
// Субъект без ролей — Roles{} и nil, а не ошибка. Ошибка означает, что
// источник недоступен.
type RoleSource interface {
	Roles(ctx context.Context, tenantID, userID uuid.UUID) (Roles, error)
}

// RoleLister — роли всех активных участников организации (R1.3.9):
// источник обратного запроса Subjects встроенной реализации. Реализует
// тот же источник ролей (модуль tenant); без него Subjects недоступен.
type RoleLister interface {
	MemberRoles(ctx context.Context, tenantID uuid.UUID) (map[uuid.UUID]Roles, error)
}

// ErrNoRoleLister — источник ролей не перечисляет участников: дефект
// сборки приложения.
var ErrNoRoleLister = errors.New("authz: источник ролей не перечисляет участников организации")

// Placement — где находится ресурс внутри организации: площадка
// устройства (uuid.Nil — нераспределённое устройство, FR-54) либо сама
// площадка.
type Placement struct {
	SiteID uuid.UUID
}

// ResourceLocator — принадлежность ресурса организации и его площадка.
// Устройства — модуль device (devices.devices.tenant_id, site_id),
// площадки — модуль tenant (tenants.sites). found = false — ресурса нет
// в организации tenantID (чужой или несуществующий: для ответа это одно
// и то же, FR-51).
type ResourceLocator interface {
	Locate(ctx context.Context, tenantID uuid.UUID, r Resource) (p Placement, found bool, err error)
}

// Locators — источники принадлежности по типам ресурсов. Организацию
// источник не нужен: её идентификатор сравнивается с субъектом.
type Locators struct {
	Site   ResourceLocator
	Device ResourceLocator
}

// ErrNoLocator — для типа ресурса не подключён источник принадлежности:
// дефект сборки приложения, а не отказ в доступе.
var ErrNoLocator = errors.New("authz: нет источника принадлежности для типа ресурса")

// Embedded — реализация Authorizer библиотекой в процессе (R0;
// 13a-technology-stack.md, раздел 13). Вычисляет права по схеме
// отношений authorization-model.md, раздел 1, — тем же правилам, которые
// на R1+ вычисляет движок. Умолчание — отказ: право, не описанное
// схемой для типа ресурса, не выдаётся никому.
type Embedded struct {
	roles    RoleSource
	locators Locators
}

// NewEmbedded возвращает библиотечную реализацию.
func NewEmbedded(roles RoleSource, locators Locators) *Embedded {
	return &Embedded{roles: roles, locators: locators}
}

// Схема отношений как данные (authorization-model.md, раздел 1).
//
// organization: permission X = перечень ролей организации.
var orgPermissions = map[Permission][]OrgRole{
	PermManageBilling: {OrgOwner},
	PermAdminister:    {OrgOwner, OrgAdmin},
	PermOperate:       {OrgOwner, OrgAdmin, OrgOperator},
	PermView:          {OrgOwner, OrgAdmin, OrgOperator, OrgViewer},
	// Решение Р-5: выдача ролей, приглашение и исключение участников,
	// управление площадками — одно право administer.
	PermManageMembers: {OrgOwner, OrgAdmin},
	PermManageSites:   {OrgOwner, OrgAdmin},
}

// site: permission X = роли площадки OR organization.X.
var sitePermissions = map[Permission][]SiteRole{
	PermAdminister: {SiteAdmin},
	PermOperate:    {SiteOperator, SiteAdmin},
	PermView:       {SiteViewer, SiteOperator, SiteAdmin},
}

// device: permission X = site.Y OR organization.Y — право устройства
// выводится из права площадки и организации с именем Y.
var devicePermissions = map[Permission]Permission{
	PermManage:      PermAdminister, // привязка, отвязка, отзыв сертификата, закрепление
	PermAcknowledge: PermOperate,    // подтверждение и закрытие тревог
	PermView:        PermView,
}

func orgGrants(role OrgRole, p Permission) bool {
	return role != "" && slices.Contains(orgPermissions[p], role)
}

func siteGrants(role SiteRole, p Permission) bool {
	return role != "" && slices.Contains(sitePermissions[p], role)
}

// Check вычисляет право p субъекта s на ресурс r.
func (e *Embedded) Check(ctx context.Context, s Subject, p Permission, r Resource) (bool, error) {
	if s.TenantID == uuid.Nil || s.UserID == uuid.Nil {
		return false, nil
	}
	switch r.Type {
	case ResourceOrganization:
		if _, ok := orgPermissions[p]; !ok {
			return false, nil
		}
		// Чужая организация — отказ без обращения к источнику ролей.
		if r.ID != s.TenantID.String() {
			return false, nil
		}
		roles, err := e.rolesOf(ctx, s)
		if err != nil {
			return false, err
		}
		return orgGrants(roles.Org, p), nil

	case ResourceSite:
		if _, ok := sitePermissions[p]; !ok {
			return false, nil
		}
		roles, err := e.rolesOf(ctx, s)
		if err != nil || !roles.any() {
			return false, err
		}
		place, found, err := e.locate(ctx, e.locators.Site, s, r)
		if err != nil || !found {
			return false, err
		}
		return siteGrants(roles.Sites[place.SiteID], p) || orgGrants(roles.Org, p), nil

	case ResourceDevice:
		base, ok := devicePermissions[p]
		if !ok {
			return false, nil
		}
		roles, err := e.rolesOf(ctx, s)
		if err != nil || !roles.any() {
			return false, err
		}
		place, found, err := e.locate(ctx, e.locators.Device, s, r)
		if err != nil || !found {
			return false, err
		}
		// Нераспределённое устройство: отношения site нет, и site.Y не
		// вычисляется ни во что истинное — остаётся только роль
		// организации (FR-10a — свойство схемы, а не отдельная проверка).
		viaSite := place.SiteID != uuid.Nil && siteGrants(roles.Sites[place.SiteID], base)
		return viaSite || orgGrants(roles.Org, base), nil

	default:
		return false, nil
	}
}

// AccessibleSites — площадки с правом p. p — право площадки или
// устройства (view, operate, administer, acknowledge, manage): права
// устройства приводятся к праву площадки.
func (e *Embedded) AccessibleSites(ctx context.Context, s Subject, p Permission) (SiteScope, error) {
	if s.TenantID == uuid.Nil || s.UserID == uuid.Nil {
		return SiteScope{}, nil
	}
	base := p
	if b, ok := devicePermissions[p]; ok {
		base = b
	}
	if _, ok := sitePermissions[base]; !ok {
		return SiteScope{}, nil
	}
	roles, err := e.rolesOf(ctx, s)
	if err != nil {
		return SiteScope{}, err
	}
	if orgGrants(roles.Org, base) {
		return SiteScope{OrgWide: true}, nil
	}
	ids := make([]uuid.UUID, 0, len(roles.Sites))
	for id, role := range roles.Sites {
		if siteGrants(role, base) {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	return SiteScope{SiteIDs: ids}, nil
}

// Subjects — authz.SubjectLookup: участники организации tenantID, у
// которых право p на ресурс r вычисляется по той же схеме, что Check
// (FR-56: объединение роли организации и роли площадки ресурса).
// Нераспределённое устройство — только роли организации (FR-10a).
// Порядок — по идентификатору.
func (e *Embedded) Subjects(ctx context.Context, tenantID uuid.UUID, p Permission, r Resource) ([]uuid.UUID, error) {
	lister, ok := e.roles.(RoleLister)
	if !ok {
		return nil, ErrNoRoleLister
	}
	if tenantID == uuid.Nil {
		return nil, nil
	}
	s := Subject{TenantID: tenantID, UserID: uuid.Nil}
	var grants func(Roles) bool
	switch r.Type {
	case ResourceOrganization:
		if r.ID != tenantID.String() {
			return nil, nil
		}
		grants = func(roles Roles) bool { return orgGrants(roles.Org, p) }
	case ResourceSite, ResourceDevice:
		base := p
		if r.Type == ResourceDevice {
			b, ok := devicePermissions[p]
			if !ok {
				return nil, nil
			}
			base = b
		}
		if _, ok := sitePermissions[base]; !ok {
			return nil, nil
		}
		l := e.locators.Site
		if r.Type == ResourceDevice {
			l = e.locators.Device
		}
		place, found, err := e.locate(ctx, l, s, r)
		if err != nil || !found {
			return nil, err
		}
		grants = func(roles Roles) bool {
			viaSite := place.SiteID != uuid.Nil && siteGrants(roles.Sites[place.SiteID], base)
			return viaSite || orgGrants(roles.Org, base)
		}
	default:
		return nil, nil
	}
	all, err := lister.MemberRoles(ctx, tenantID)
	if err != nil {
		return nil, apperr.Wrap(apperr.Unavailable, fmt.Errorf("authz: перечень ролей участников: %w", err))
	}
	var out []uuid.UUID
	for user, roles := range all {
		if grants(roles) {
			out = append(out, user)
		}
	}
	slices.SortFunc(out, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	return out, nil
}

func (r Roles) any() bool { return r.Org != "" || len(r.Sites) > 0 }

func (e *Embedded) rolesOf(ctx context.Context, s Subject) (Roles, error) {
	roles, err := e.roles.Roles(ctx, s.TenantID, s.UserID)
	if err != nil {
		return Roles{}, apperr.Wrap(apperr.Unavailable, fmt.Errorf("authz: источник ролей: %w", err))
	}
	return roles, nil
}

func (e *Embedded) locate(ctx context.Context, l ResourceLocator, s Subject, r Resource) (Placement, bool, error) {
	if l == nil {
		return Placement{}, false, fmt.Errorf("%w: %s", ErrNoLocator, r.Type)
	}
	place, found, err := l.Locate(ctx, s.TenantID, r)
	if err != nil {
		return Placement{}, false, apperr.Wrap(apperr.Unavailable, fmt.Errorf("authz: принадлежность ресурса %s: %w", r.Type, err))
	}
	return place, found, nil
}

// Проверка на этапе компиляции.
var (
	_ Authorizer    = (*Embedded)(nil)
	_ SubjectLookup = (*Embedded)(nil)
)
