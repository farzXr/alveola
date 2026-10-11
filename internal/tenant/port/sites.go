package port

import (
	"time"

	"github.com/google/uuid"
)

// SiteInfo — сообщение alveola.tenant.v1.Site (суффикс Info: имя
// сообщения совпадает с именем сущности, 00-conventions.md, раздел 2.2).
type SiteInfo struct {
	SiteID      uuid.UUID
	TenantID    uuid.UUID
	Name        string
	Description string
	// DeviceCount — закреплённые устройства (Device Identity,
	// CountDevices с площадками): справочно; ненулевое блокирует удаление
	// (FR-59).
	DeviceCount int32
	CreatedAt   time.Time
	// ETag — версия представления (заголовок ETag, If-Match RenameSite).
	ETag string
}

// CreateSiteRequest — alveola.tenant.v1.CreateSiteRequest.
type CreateSiteRequest struct {
	TenantID        uuid.UUID
	Name            string
	Description     string
	CreatedByUserID uuid.UUID
}

// CreateSiteResponse — alveola.tenant.v1.CreateSiteResponse.
type CreateSiteResponse struct {
	Site SiteInfo
}

// RenameSiteRequest — alveola.tenant.v1.RenameSiteRequest.
type RenameSiteRequest struct {
	TenantID uuid.UUID
	SiteID   uuid.UUID
	Name     string
	// Description — nil: не меняется; пустая строка — очищается.
	Description     *string
	ChangedByUserID uuid.UUID
	// IfMatch — ожидаемая версия (обязательна: изменение без версии
	// отвергает Gateway ответом 428).
	IfMatch string
}

// RenameSiteResponse — alveola.tenant.v1.RenameSiteResponse.
type RenameSiteResponse struct {
	Site SiteInfo
}

// GetSiteRequest — alveola.tenant.v1.GetSiteRequest.
type GetSiteRequest struct {
	TenantID uuid.UUID
	SiteID   uuid.UUID
}

// GetSiteResponse — alveola.tenant.v1.GetSiteResponse.
type GetSiteResponse struct {
	Site SiteInfo
}

// ListSitesRequest — alveola.tenant.v1.ListSitesRequest. Вместо
// for_user_id — SiteIDs: область действия пользователя разрешает движок
// авторизации (authz.AccessibleSites) на стороне вызывающего, и модуль
// tenant не дублирует его решение (NFR-SEC-7: единственная точка решения
// о доступе — движок). Расхождение с .proto передано в сверку
// документации.
type ListSitesRequest struct {
	TenantID uuid.UUID
	Page     PageRequest
	// SiteIDs — только эти площадки; nil — все площадки организации
	// (роль уровня организации, внутренние вызовы).
	SiteIDs []uuid.UUID
}

// ListSitesResponse — alveola.tenant.v1.ListSitesResponse (SitePage).
type ListSitesResponse struct {
	Sites []SiteInfo
	Page  PageResponse
}

// DeleteSiteRequest — alveola.tenant.v1.DeleteSiteRequest.
type DeleteSiteRequest struct {
	TenantID        uuid.UUID
	SiteID          uuid.UUID
	DeletedByUserID uuid.UUID
}

// DeleteSiteResponse — alveola.tenant.v1.DeleteSiteResponse. Перечень
// удерживающих ресурсов при отказе — в ошибке (apperr.ReferencesOf), как
// FAILED_PRECONDITION с blocking_references в gRPC.
type DeleteSiteResponse struct {
	Deleted bool
}
