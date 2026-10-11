package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Ошибки ролей на площадках (00-conventions.md, раздел 8).
var (
	// ErrInvalidSiteRole — роль не из перечня alveola.common.v1.SiteRole.
	ErrInvalidSiteRole = errors.New("tenant: неизвестная роль площадки")
	// ErrOwnerOnSite — попытка назначить роль OWNER на площадку (FR-60):
	// ответственность за биллинг и данные организации неделима по
	// объектам.
	ErrOwnerOnSite = errors.New("tenant: роль владельца на площадку не назначается")
	// ErrSiteRoleNotFound — у пользователя нет роли на площадке.
	ErrSiteRoleNotFound = errors.New("tenant: роль на площадке не найдена")
)

// SiteRole — роль уровня площадки; значения — alveola.common.v1.SiteRole
// без префикса. Значения OWNER в перечне нет намеренно (FR-60; 10e/03,
// SiteRole): тип, не содержащий владельца, делает ошибку невыразимой, а
// CHECK в базе — второй рубеж.
type SiteRole string

// Роли площадки.
const (
	SiteRoleAdmin    SiteRole = "ADMIN"
	SiteRoleOperator SiteRole = "OPERATOR"
	SiteRoleViewer   SiteRole = "VIEWER"
)

// SiteRoles — все роли площадки в порядке перечисления контракта.
var SiteRoles = []SiteRole{SiteRoleAdmin, SiteRoleOperator, SiteRoleViewer}

// Valid сообщает, что роль — из перечня SiteRoles.
func (r SiteRole) Valid() bool {
	for _, known := range SiteRoles {
		if r == known {
			return true
		}
	}
	return false
}

// Rank — старшинство роли площадки (admin ⊃ operator ⊃ viewer); пустая —
// 0 (R1.3.11: понижение — отзыв прав).
func (r SiteRole) Rank() int {
	switch r {
	case SiteRoleAdmin:
		return 3
	case SiteRoleOperator:
		return 2
	case SiteRoleViewer:
		return 1
	default:
		return 0
	}
}

// ParseSiteRole разбирает роль площадки без учёта регистра. OWNER —
// ErrOwnerOnSite (отдельная ошибка: контракт отвечает на неё 400 с
// пояснением FR-60), прочее неизвестное — ErrInvalidSiteRole.
func ParseSiteRole(s string) (SiteRole, error) {
	v := strings.ToUpper(strings.TrimSpace(s))
	if v == string(RoleOwner) {
		return "", ErrOwnerOnSite
	}
	r := SiteRole(v)
	if !r.Valid() {
		return "", fmt.Errorf("%w: %q", ErrInvalidSiteRole, s)
	}
	return r, nil
}

// SiteRoleGrant — роль пользователя на площадке: строка
// tenants.user_site_roles (06-data-contracts.md, раздел 4.1.1) и
// сообщение SiteRoleGrant.
type SiteRoleGrant struct {
	ID       uuid.UUID
	TenantID uuid.UUID
	UserID   uuid.UUID
	SiteID   uuid.UUID
	Role     SiteRole
	// GrantedBy — кто выдал роль (FR-55: выдача фиксируется с указанием
	// автора).
	GrantedBy uuid.UUID
	GrantedAt time.Time
	// SealedEmail — адрес участника из tenants.users (перечень ролей
	// площадки показывает его); заполняется только перечнем по площадке.
	SealedEmail SealedEmail
}

// errGrantIDs — роль без пользователя, площадки или автора.
var errGrantIDs = errors.New("tenant: роль площадки без пользователя, площадки или автора")

// NewSiteRoleGrant — роль role пользователя userID на площадке siteID
// организации tenantID, выданная by в момент now. Роль проверяется здесь,
// а не только типом: значение приходит из запроса строкой.
func NewSiteRoleGrant(id, tenantID, userID, siteID uuid.UUID, role SiteRole, by uuid.UUID, now time.Time) (SiteRoleGrant, error) {
	if !role.Valid() {
		return SiteRoleGrant{}, fmt.Errorf("%w: %q", ErrInvalidSiteRole, role)
	}
	if userID == uuid.Nil || siteID == uuid.Nil || by == uuid.Nil {
		return SiteRoleGrant{}, errGrantIDs
	}
	return SiteRoleGrant{
		ID: id, TenantID: tenantID, UserID: userID, SiteID: siteID, Role: role, GrantedBy: by, GrantedAt: now.UTC(),
	}, nil
}
