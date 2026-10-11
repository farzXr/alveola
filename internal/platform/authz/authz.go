package authz

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"alveola/internal/platform/apperr"
)

// Subject — кто спрашивает (authorization-model.md, раздел 3). Ни роль
// организации, ни роли площадок в Subject не входят: они разрешаются на
// каждый запрос. Роль организации из токена (claim role) для авторизации
// не используется — она остаётся в нём только для отображения
// (05-api-contracts-overview.md, раздел 2.5).
type Subject struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
}

// ResourceType — тип сущности схемы отношений.
type ResourceType string

// Типы ресурсов. Правила и тревоги сущностями схемы не являются:
// проверка приводится к устройству или площадке вызывающим кодом
// (authorization-model.md, раздел 1.1).
const (
	ResourceOrganization ResourceType = "organization"
	ResourceSite         ResourceType = "site"
	ResourceDevice       ResourceType = "device"
)

// Resource — проверяемый ресурс: тип и идентификатор (для организации —
// tenant_id в текстовом виде).
type Resource struct {
	Type ResourceType
	ID   string
}

// Organization — ресурс «организация» с идентификатором tenantID.
func Organization(tenantID uuid.UUID) Resource {
	return Resource{Type: ResourceOrganization, ID: tenantID.String()}
}

// Site — ресурс «площадка».
func Site(siteID uuid.UUID) Resource { return Resource{Type: ResourceSite, ID: siteID.String()} }

// Device — ресурс «устройство».
func Device(deviceID uuid.UUID) Resource {
	return Resource{Type: ResourceDevice, ID: deviceID.String()}
}

// Permission — право, вычисляемое схемой отношений. Значения совпадают с
// частью после точки в x-required-permission OpenAPI
// (organization.administer → PermAdminister на ResourceOrganization).
type Permission string

// Права схемы отношений (authorization-model.md, раздел 1).
const (
	PermView          Permission = "view"
	PermOperate       Permission = "operate"
	PermAdminister    Permission = "administer"
	PermAcknowledge   Permission = "acknowledge"
	PermManage        Permission = "manage"
	PermManageBilling Permission = "manage_billing"
	PermManageMembers Permission = "manage_members"
	PermManageSites   Permission = "manage_sites"
)

// SiteScope — область действия для list-эндпоинтов. OrgWide — роль
// уровня организации: доступны все площадки и нераспределённые
// устройства, SiteIDs не заполняется. Иначе — перечень площадок; пустой
// перечень — доступно ничего.
type SiteScope struct {
	OrgWide bool
	SiteIDs []uuid.UUID
}

// Authorizer — порт авторизации (authorization-model.md, раздел 3).
// Существует с R0: реализация на R0 — библиотека в процессе (Embedded),
// на R1+ — клиент движка авторизации; вызывающий код не меняется.
//
// Любая неопределённость разрешается отказом. Отказ источника данных —
// ошибка вида apperr.Unavailable (503), а не false: отказ
// инфраструктуры, замаскированный под «нет доступа», не виден ни
// показателю ошибок 5xx, ни клиенту (authorization-model.md, раздел 6).
type Authorizer interface {
	// Check — точечная проверка права p субъекта s на ресурс r.
	Check(ctx context.Context, s Subject, p Permission, r Resource) (bool, error)
	// AccessibleSites — площадки, на которых субъект имеет право p.
	// Для list-эндпоинтов используется оно, а не Check на каждый элемент.
	AccessibleSites(ctx context.Context, s Subject, p Permission) (SiteScope, error)
}

// SubjectLookup — обратный запрос: пользователи организации tenantID с
// правом p на ресурс r (10d/02-recipient-selector.puml,
// Authorizer.LookupSubjects; R1.3.9). Отбор получателей оповещения —
// один вызов на тревогу независимо от числа участников, а не Check на
// каждого. Отдельный порт, а не метод Authorizer: перечислять субъектов
// нужно только отбору получателей, и кэш решений Gateway его не касается.
// Отказ источника — apperr.Unavailable.
type SubjectLookup interface {
	Subjects(ctx context.Context, tenantID uuid.UUID, p Permission, r Resource) ([]uuid.UUID, error)
}

// Ошибки Require. Тексты — для журнала; тело ответа формирует
// ProblemWriter Gateway по виду ошибки, и detail для NotFound не содержит
// идентификатора ресурса (00-conventions.md, раздел 8).
var (
	errOutOfScope = errors.New("authz: ресурс вне области действия субъекта")
	errForbidden  = errors.New("authz: операция не разрешена роли")
)

// Require проверяет право и превращает отказ в ошибку нужного вида
// (FR-51; SA/10-role-policy.md, «Разграничение кодов ответа»):
//
//   - право есть — nil;
//   - ресурс субъекту не виден (чужая организация, недоступная площадка,
//     нераспределённое устройство для роли площадки, нет отношений) —
//     apperr.NotFound: 403 подтвердил бы существование ресурса;
//   - ресурс виден, но роль не разрешает операцию — apperr.Forbidden;
//   - источник недоступен — apperr.Unavailable.
func Require(ctx context.Context, a Authorizer, s Subject, p Permission, r Resource) error {
	ok, err := a.Check(ctx, s, p, r)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	if p != PermView {
		visible, err := a.Check(ctx, s, PermView, r)
		if err != nil {
			return err
		}
		if visible {
			return apperr.Wrap(apperr.Forbidden, errForbidden)
		}
	}
	return apperr.Wrap(apperr.NotFound, errOutOfScope)
}
