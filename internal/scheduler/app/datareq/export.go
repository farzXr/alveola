package datareq

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"

	adminport "alveola/internal/admin/port"
	deviceport "alveola/internal/device/identity/port"
	monitoringport "alveola/internal/monitoring/port"
	notificationport "alveola/internal/notification/port"
	aggregationport "alveola/internal/telemetry/aggregation/port"
	tenantport "alveola/internal/tenant/port"
)

// ExportFormat — версия формата архива выгрузки (manifest.json, поле
// format): потребитель архива узнаёт по ней состав файлов.
const ExportFormat = "alveola-export/1"

// pageLimit — размер страницы при чтении перечней владельцев данных:
// наибольший, который принимают порты.
const pageLimit = 200

// Sources — владельцы данных, чьи порты читает выгрузка (состав — FR-46:
// участники, устройства, площадки, правила, показания, журнал тревог,
// журнал доставки, журнал действий).
type Sources struct {
	Tenants       tenantport.Tenant
	Devices       deviceport.DeviceRegistry
	Rules         monitoringport.MonitoringRules
	Notifications notificationport.Notifications
	Telemetry     aggregationport.TelemetryAggregation
	// Activity — журнал действий организации (модуль admin, R2.7.1).
	Activity adminport.ActivityLog
}

// ManifestFile — файл архива и число записей в нём.
type ManifestFile struct {
	Name    string `json:"name"`
	Records int64  `json:"records"`
	// Description — что в файле.
	Description string `json:"description"`
}

// Omission — часть состава FR-46, которой в архиве нет, и почему.
type Omission struct {
	What   string `json:"what"`
	Reason string `json:"reason"`
}

// Manifest — оглавление архива (manifest.json).
type Manifest struct {
	Format      string         `json:"format"`
	RequestID   uuid.UUID      `json:"request_id"`
	TenantID    uuid.UUID      `json:"tenant_id"`
	GeneratedAt time.Time      `json:"generated_at"`
	Files       []ManifestFile `json:"files"`
	Omitted     []Omission     `json:"omitted"`
}

// Exporter собирает архив выгрузки данных организации: ZIP с файлом на
// вид данных (JSON — перечни объектов в типах портов владельцев, CSV —
// показания) и оглавлением. Данные читаются через порты владельцев, а не
// запросами к чужим схемам (06-data-contracts.md, раздел 4.2).
type Exporter struct {
	src Sources
}

// NewExporter — выгрузка над портами владельцев данных.
func NewExporter(src Sources) *Exporter { return &Exporter{src: src} }

// Write пишет архив выгрузки организации tenantID в w и возвращает его
// оглавление. Архив пишется потоком: в памяти — один перечень, а не весь
// архив; показания идут строками прямо из ClickHouse.
func (e *Exporter) Write(ctx context.Context, w io.Writer, tenantID, requestID uuid.UUID, now time.Time) (Manifest, error) {
	m := Manifest{Format: ExportFormat, RequestID: requestID, TenantID: tenantID, GeneratedAt: now.UTC(),
		Omitted: []Omission{}}
	zw := zip.NewWriter(w)

	org, err := e.src.Tenants.GetTenant(ctx, tenantport.GetTenantRequest{TenantID: tenantID})
	if err != nil {
		return m, fmt.Errorf("выгрузка: организация: %w", err)
	}
	if err := e.json(zw, &m, "organization.json", "организация: название, тариф, статус", 1, org.Tenant); err != nil {
		return m, err
	}

	members, err := collect(ctx, func(cursor string) ([]tenantport.MembershipInfo, string, error) {
		r, err := e.src.Tenants.ListMembers(ctx, tenantport.ListMembersRequest{TenantID: tenantID, Cursor: cursor, Limit: pageLimit})
		return r.Members, r.NextCursor, err
	})
	if err != nil {
		return m, fmt.Errorf("выгрузка: участники: %w", err)
	}
	if err := e.json(zw, &m, "members.json", "участники: адрес, имя, роль, состояние", len(members), members); err != nil {
		return m, err
	}

	invitations, err := collect(ctx, func(cursor string) ([]tenantport.InvitationInfo, string, error) {
		r, err := e.src.Tenants.ListInvitations(ctx, tenantport.ListInvitationsRequest{TenantID: tenantID,
			Page: tenantport.PageRequest{Cursor: cursor, Limit: pageLimit}})
		return r.Invitations, r.Page.NextCursor, err
	})
	if err != nil {
		return m, fmt.Errorf("выгрузка: приглашения: %w", err)
	}
	if err := e.json(zw, &m, "invitations.json", "приглашения в организацию", len(invitations), invitations); err != nil {
		return m, err
	}

	sites, err := collect(ctx, func(cursor string) ([]tenantport.SiteInfo, string, error) {
		r, err := e.src.Tenants.ListSites(ctx, tenantport.ListSitesRequest{TenantID: tenantID,
			Page: tenantport.PageRequest{Cursor: cursor, Limit: pageLimit}})
		return r.Sites, r.Page.NextCursor, err
	})
	if err != nil {
		return m, fmt.Errorf("выгрузка: площадки: %w", err)
	}
	if err := e.json(zw, &m, "sites.json", "площадки", len(sites), sites); err != nil {
		return m, err
	}
	var grants []tenantport.SiteRoleGrantInfo
	for _, site := range sites {
		g, err := collect(ctx, func(cursor string) ([]tenantport.SiteRoleGrantInfo, string, error) {
			r, err := e.src.Tenants.ListSiteRoles(ctx, tenantport.ListSiteRolesRequest{TenantID: tenantID, SiteID: site.SiteID,
				Page: tenantport.PageRequest{Cursor: cursor, Limit: pageLimit}})
			return r.Grants, r.Page.NextCursor, err
		})
		if err != nil {
			return m, fmt.Errorf("выгрузка: роли на площадках: %w", err)
		}
		grants = append(grants, g...)
	}
	if err := e.json(zw, &m, "site_roles.json", "роли участников на площадках", len(grants), grants); err != nil {
		return m, err
	}

	devices, err := collect(ctx, func(cursor string) ([]deviceport.Device, string, error) {
		r, err := e.src.Devices.ListDevices(ctx, deviceport.ListDevicesRequest{TenantID: tenantID,
			Page: deviceport.PageRequest{Cursor: cursor, Limit: pageLimit}})
		return r.Devices, r.Page.NextCursor, err
	})
	if err != nil {
		return m, fmt.Errorf("выгрузка: устройства: %w", err)
	}
	if err := e.json(zw, &m, "devices.json", "устройства организации", len(devices), devices); err != nil {
		return m, err
	}

	rules, err := collect(ctx, func(cursor string) ([]monitoringport.ThresholdRule, string, error) {
		r, err := e.src.Rules.ListRules(ctx, monitoringport.ListRulesRequest{TenantID: tenantID,
			Page: monitoringport.PageRequest{Cursor: cursor, Limit: pageLimit}})
		return r.Rules, r.Page.NextCursor, err
	})
	if err != nil {
		return m, fmt.Errorf("выгрузка: правила: %w", err)
	}
	if err := e.json(zw, &m, "rules.json", "правила тревог", len(rules), rules); err != nil {
		return m, err
	}

	alerts, err := collect(ctx, func(cursor string) ([]monitoringport.Alert, string, error) {
		r, err := e.src.Rules.ListAlerts(ctx, monitoringport.ListAlertsRequest{TenantID: tenantID,
			Page: monitoringport.PageRequest{Cursor: cursor, Limit: pageLimit}})
		return r.Alerts, r.Page.NextCursor, err
	})
	if err != nil {
		return m, fmt.Errorf("выгрузка: тревоги: %w", err)
	}
	if err := e.json(zw, &m, "alerts.json", "журнал тревог", len(alerts), alerts); err != nil {
		return m, err
	}

	deliveries, err := collect(ctx, func(cursor string) ([]notificationport.NotificationDelivery, string, error) {
		r, err := e.src.Notifications.GetNotificationLog(ctx, notificationport.GetNotificationLogRequest{TenantID: tenantID,
			Page: notificationport.PageRequest{Cursor: cursor, Limit: pageLimit}})
		return r.Deliveries, r.Page.NextCursor, err
	})
	if err != nil {
		return m, fmt.Errorf("выгрузка: журнал доставки: %w", err)
	}
	if err := e.json(zw, &m, "notification_log.json", "журнал доставки оповещений (адреса — по маске)",
		len(deliveries), deliveries); err != nil {
		return m, err
	}

	// Журнал действий (R2.7.1) — при любом тарифе: просмотр в интерфейсе
	// ограничен тарифами Pro и Enterprise, но выгрузка возвращает
	// организации её данные, а журнал ведётся при любом тарифе.
	activity, err := e.activity(ctx, tenantID, uuid.Nil)
	if err != nil {
		return m, fmt.Errorf("выгрузка: журнал действий: %w", err)
	}
	if err := e.json(zw, &m, "activity_log.json", "журнал действий участников и автоматики за срок хранения тарифа",
		len(activity), activity); err != nil {
		return m, err
	}

	readings, err := zw.Create("readings.csv")
	if err != nil {
		return m, err
	}
	res, err := e.src.Telemetry.ExportHistory(ctx, aggregationport.ExportHistoryRequest{TenantID: tenantID,
		Resolution: aggregationport.ResolutionRaw, DataRequestID: requestID}, readings)
	if err != nil {
		return m, fmt.Errorf("выгрузка: показания: %w", err)
	}
	m.Files = append(m.Files, ManifestFile{Name: "readings.csv", Records: res.RowsWritten,
		Description: "показания устройств за срок хранения тарифа: CSV, UTF-8, заголовок в первой строке"})

	if err := e.json(zw, &m, "manifest.json", "", 0, nil); err != nil {
		return m, err
	}
	if err := zw.Close(); err != nil {
		return m, fmt.Errorf("выгрузка: архив: %w", err)
	}
	return m, nil
}

// activity — журнал действий организации tenantID целиком (userID —
// только действия этого пользователя; uuid.Nil — все).
func (e *Exporter) activity(ctx context.Context, tenantID, userID uuid.UUID) ([]adminport.ActivityLogEntry, error) {
	return collect(ctx, func(cursor string) ([]adminport.ActivityLogEntry, string, error) {
		r, err := e.src.Activity.QueryActivityLog(ctx, adminport.QueryActivityLogRequest{TenantID: tenantID,
			ActorUserID: userID, Page: adminport.PageRequest{Cursor: cursor, Limit: pageLimit}})
		return r.Entries, r.Page.NextCursor, err
	})
}

// json пишет в архив файл name: перечень v в JSON с отступами. Файл
// manifest.json пишется последним — оглавлением самого архива.
func (e *Exporter) json(zw *zip.Writer, m *Manifest, name, description string, records int, v any) error {
	f, err := zw.Create(name)
	if err != nil {
		return fmt.Errorf("выгрузка: %s: %w", name, err)
	}
	if name == "manifest.json" {
		v = m
	} else {
		m.Files = append(m.Files, ManifestFile{Name: name, Records: int64(records), Description: description})
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("выгрузка: %s: %w", name, err)
	}
	return nil
}

// collect читает перечень постранично до последней страницы.
func collect[T any](ctx context.Context, page func(cursor string) ([]T, string, error)) ([]T, error) {
	out := []T{}
	cursor := ""
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		items, next, err := page(cursor)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
		if next == "" || next == cursor {
			return out, nil
		}
		cursor = next
	}
}
