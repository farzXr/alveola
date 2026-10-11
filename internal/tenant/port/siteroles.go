package port

import (
	"time"

	"github.com/google/uuid"

	"alveola/internal/tenant/domain"
)

// SiteRole — роль уровня площадки (alveola.common.v1.SiteRole без
// префикса); OWNER в перечне нет (FR-60).
type SiteRole = domain.SiteRole

// Роли площадки.
const (
	SiteRoleAdmin    = domain.SiteRoleAdmin
	SiteRoleOperator = domain.SiteRoleOperator
	SiteRoleViewer   = domain.SiteRoleViewer
)

// SiteRoleGrantInfo — сообщение alveola.tenant.v1.SiteRoleGrant.
type SiteRoleGrantInfo struct {
	GrantID  uuid.UUID
	TenantID uuid.UUID
	UserID   uuid.UUID
	SiteID   uuid.UUID
	Role     SiteRole
	// GrantedByUserID — автор выдачи (FR-55).
	GrantedByUserID uuid.UUID
	GrantedAt       time.Time
	// Email — адрес участника; заполняется только ListSiteRoles по
	// площадке (поле 8, R1.3.6).
	Email string
}

// GrantSiteRoleRequest — alveola.tenant.v1.GrantSiteRoleRequest.
type GrantSiteRoleRequest struct {
	TenantID        uuid.UUID
	UserID          uuid.UUID
	SiteID          uuid.UUID
	Role            SiteRole
	GrantedByUserID uuid.UUID
}

// GrantSiteRoleResponse — alveola.tenant.v1.GrantSiteRoleResponse.
type GrantSiteRoleResponse struct {
	Grant SiteRoleGrantInfo
}

// RevokeSiteRoleRequest — alveola.tenant.v1.RevokeSiteRoleRequest.
type RevokeSiteRoleRequest struct {
	TenantID        uuid.UUID
	UserID          uuid.UUID
	SiteID          uuid.UUID
	RevokedByUserID uuid.UUID
}

// RevokeSiteRoleResponse — alveola.tenant.v1.RevokeSiteRoleResponse.
type RevokeSiteRoleResponse struct {
	Revoked bool
}

// ListSiteRolesRequest — alveola.tenant.v1.ListSiteRolesRequest: ровно
// одно из UserID и SiteID — роли пользователя по всем площадкам либо все
// роли одной площадки.
type ListSiteRolesRequest struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
	SiteID   uuid.UUID
	Page     PageRequest
}

// ListSiteRolesResponse — alveola.tenant.v1.ListSiteRolesResponse
// (SiteRoleGrantList).
type ListSiteRolesResponse struct {
	Grants []SiteRoleGrantInfo
	Page   PageResponse
}
