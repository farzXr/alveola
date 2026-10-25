package datareq

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"

	notificationport "alveola/internal/notification/port"
	tenantport "alveola/internal/tenant/port"
)

// SubjectExportFormat — версия формата архива выгрузки данных субъекта.
const SubjectExportFormat = "alveola-subject-export/1"

// SubjectPrefix — префикс архивов субъекта userID: внутри префикса
// организации, поэтому удаление данных организации удаляет и их.
func SubjectPrefix(tenantID, userID uuid.UUID) string {
	return TenantPrefix(tenantID) + "subjects/" + userID.String() + "/"
}

// SubjectArchiveKey — ключ архива выгрузки данных субъекта.
func SubjectArchiveKey(tenantID, userID, requestID uuid.UUID) string {
	return SubjectPrefix(tenantID, userID) + requestID.String() + ".zip"
}

// WriteSubject пишет архив выгрузки данных субъекта userID организации
// tenantID (FR-48a, R1.5.5): участие в организации (адрес, имя, роль,
// состояние), роли на площадках, контактные каналы, журнал доставки
// оповещений, адресованных ему, и его действия в журнале действий
// организации (R2.7.1) — то, что платформа хранит о нём как о
// пользователе. Данные организации (устройства, правила, показания)
// субъекту не принадлежат и в архив не входят: их выгружает организация
// (FR-46).
func (e *Exporter) WriteSubject(ctx context.Context, w io.Writer, tenantID, userID, requestID uuid.UUID, now time.Time) (Manifest, error) {
	m := Manifest{Format: SubjectExportFormat, RequestID: requestID, TenantID: tenantID, GeneratedAt: now.UTC(),
		Omitted: []Omission{
			{What: "полные адреса каналов, кроме адреса учётной записи", Reason: "порт Notifications отдаёт адреса " +
				"каналов только по маске (10d); адрес учётной записи — полностью в membership.json"},
		}}
	zw := zip.NewWriter(w)

	members, err := collect(ctx, func(cursor string) ([]tenantport.MembershipInfo, string, error) {
		r, err := e.src.Tenants.ListMembers(ctx, tenantport.ListMembersRequest{TenantID: tenantID, Cursor: cursor, Limit: pageLimit})
		return r.Members, r.NextCursor, err
	})
	if err != nil {
		return m, fmt.Errorf("выгрузка субъекта: участие: %w", err)
	}
	membership := filter(members, func(v tenantport.MembershipInfo) bool { return v.UserID == userID })
	if err := e.json(zw, &m, "membership.json", "участие в организации: адрес, имя, роль, состояние", len(membership),
		membership); err != nil {
		return m, err
	}

	sites, err := collect(ctx, func(cursor string) ([]tenantport.SiteInfo, string, error) {
		r, err := e.src.Tenants.ListSites(ctx, tenantport.ListSitesRequest{TenantID: tenantID,
			Page: tenantport.PageRequest{Cursor: cursor, Limit: pageLimit}})
		return r.Sites, r.Page.NextCursor, err
	})
	if err != nil {
		return m, fmt.Errorf("выгрузка субъекта: площадки: %w", err)
	}
	grants := []tenantport.SiteRoleGrantInfo{}
	for _, site := range sites {
		g, err := collect(ctx, func(cursor string) ([]tenantport.SiteRoleGrantInfo, string, error) {
			r, err := e.src.Tenants.ListSiteRoles(ctx, tenantport.ListSiteRolesRequest{TenantID: tenantID, SiteID: site.SiteID,
				Page: tenantport.PageRequest{Cursor: cursor, Limit: pageLimit}})
			return r.Grants, r.Page.NextCursor, err
		})
		if err != nil {
			return m, fmt.Errorf("выгрузка субъекта: роли на площадках: %w", err)
		}
		grants = append(grants, filter(g, func(v tenantport.SiteRoleGrantInfo) bool { return v.UserID == userID })...)
	}
	if err := e.json(zw, &m, "site_roles.json", "роли на площадках", len(grants), grants); err != nil {
		return m, err
	}

	channels, err := collect(ctx, func(cursor string) ([]notificationport.ContactChannel, string, error) {
		r, err := e.src.Notifications.ListContactChannels(ctx, notificationport.ListContactChannelsRequest{TenantID: tenantID,
			UserID: userID, Page: notificationport.PageRequest{Cursor: cursor, Limit: pageLimit}})
		return r.Channels, r.Page.NextCursor, err
	})
	if err != nil {
		return m, fmt.Errorf("выгрузка субъекта: контактные каналы: %w", err)
	}
	if err := e.json(zw, &m, "contact_channels.json", "контактные каналы (адреса — по маске), согласия",
		len(channels), channels); err != nil {
		return m, err
	}

	deliveries, err := collect(ctx, func(cursor string) ([]notificationport.NotificationDelivery, string, error) {
		r, err := e.src.Notifications.GetNotificationLog(ctx, notificationport.GetNotificationLogRequest{TenantID: tenantID,
			Page: notificationport.PageRequest{Cursor: cursor, Limit: pageLimit}})
		return r.Deliveries, r.Page.NextCursor, err
	})
	if err != nil {
		return m, fmt.Errorf("выгрузка субъекта: журнал доставки: %w", err)
	}
	mine := filter(deliveries, func(v notificationport.NotificationDelivery) bool { return v.UserID == userID })
	if err := e.json(zw, &m, "notification_log.json", "оповещения, доставленные пользователю (адреса — по маске)",
		len(mine), mine); err != nil {
		return m, err
	}

	// Действия пользователя в журнале организации (R2.7.1): записи, где он
	// субъект. Записи, где он объект действия (выдача ему роли), — данные
	// организации о составе участников, они в membership.json.
	activity, err := e.activity(ctx, tenantID, userID)
	if err != nil {
		return m, fmt.Errorf("выгрузка субъекта: журнал действий: %w", err)
	}
	if err := e.json(zw, &m, "activity_log.json", "действия пользователя в журнале действий организации",
		len(activity), activity); err != nil {
		return m, err
	}

	if err := e.json(zw, &m, "manifest.json", "", 0, nil); err != nil {
		return m, err
	}
	if err := zw.Close(); err != nil {
		return m, fmt.Errorf("выгрузка субъекта: архив: %w", err)
	}
	return m, nil
}

// filter — элементы items, для которых keep истинно (не nil: пустой
// перечень в JSON — [], а не null).
func filter[T any](items []T, keep func(T) bool) []T {
	out := []T{}
	for _, v := range items {
		if keep(v) {
			out = append(out, v)
		}
	}
	return out
}
