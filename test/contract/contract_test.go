//go:build contract

// Package contract — проверка реализации клиентского API против
// alveola-api.yaml инструментом Schemathesis: шаг 4 конвейера CI
// «Contract tests» (11-cicd-and-environments.md, раздел 2). Запуск —
// make test-contract (нужен Docker).
//
// Gateway поднимается в процессе теста теми же функциями, что в
// приложении (httpin.Register, session.Middleware, authn.Middleware,
// tenantctx, problem.Mapper), порты модулей — моки: проверяется
// соответствие HTTP-ответов контракту, а не хранилище (его проверяют
// интеграционные тесты модулей). Сессии BFF — в Redis testkit, поставщик
// идентичности — testkit.OIDC. Schemathesis
// работает в контейнере и обращается к тесту через туннель
// testcontainers (host.testcontainers.internal).
package contract

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"

	adminport "alveola/internal/admin/port"
	adminmocks "alveola/internal/admin/port/mocks"
	deviceport "alveola/internal/device/identity/port"
	devicemocks "alveola/internal/device/identity/port/mocks"
	provisioningport "alveola/internal/device/provisioning/port"
	provisioningmocks "alveola/internal/device/provisioning/port/mocks"
	runtimeport "alveola/internal/device/runtime/port"
	runtimemocks "alveola/internal/device/runtime/port/mocks"
	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/adapter/idem"
	"alveola/internal/gateway/adapter/oidcclient"
	"alveola/internal/gateway/adapter/sessionstore"
	"alveola/internal/gateway/app/session"
	"alveola/internal/gateway/app/staff"
	"alveola/internal/gateway/app/support"
	"alveola/internal/gateway/app/tenantctx"
	identityport "alveola/internal/identity/port"
	identitymocks "alveola/internal/identity/port/mocks"
	monitoringport "alveola/internal/monitoring/port"
	monitoringmocks "alveola/internal/monitoring/port/mocks"
	notificationport "alveola/internal/notification/port"
	notificationmocks "alveola/internal/notification/port/mocks"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/authz"
	authzmocks "alveola/internal/platform/authz/mocks"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/testkit"
	"alveola/internal/telemetry/aggregation/port"
	"alveola/internal/telemetry/aggregation/port/mocks"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

// operations — реализованные операции, которые проверяет Schemathesis.
// Задача, реализующая операцию, дописывает её сюда и в schemathesis.toml.
//
// startLogin (R0.4.2) не проверяется: ответ — 302 на страницу входа
// поставщика идентичности, Schemathesis следует перенаправлению, а
// поставщик процесса теста из контейнера недоступен (запрет
// перенаправлений — --max-redirects 0 — Schemathesis считает ошибкой
// сети). Ответ startLogin проверяют интеграционные тесты BFF
// (internal/gateway/adapter/httpin, US-103): код 302, Location, PKCE, 400
// на абсолютный returnTo.
var operations = []string{"getLatestReadings", "getCurrentUser", "completeLogin", "logout", "createOrganization",
	"requestPasswordReset", "createInvitation", "listInvitations", "revokeInvitation", "acceptInvitation",
	"listMembers", "updateMemberRole", "removeMember", "getSubscription", "changePlan", "createSubscription",
	"cancelSubscription", "resumeSubscription", "getUsage", "bindDevice", "listDevices", "getDevice", "unbindDevice", "getDeviceStatus", "getDevicesStatus",
	"createDeviceCommand", "listDeviceCommands", "getDeviceCommand",
	"createRule", "listRules", "getRule", "updateRule", "deleteRule", "getAlert", "listAlerts", "acknowledgeAlert",
	"resolveAlert", "revokeDeviceCertificateByReason",
	"listContactChannels", "createContactChannel", "verifyContactChannel", "removeContactChannel",
	"listNotificationDeliveries", "getPushConfig", "getPushPolicy", "updatePushPolicy", "getNotificationPreferences",
	"updateNotificationPreferences",
	"listSites", "createSite", "getSite", "updateSite", "deleteSite", "assignDeviceToSite", "detachDeviceFromSite",
	"listSiteRoles", "grantSiteRole", "revokeSiteRole",
	"listDataRequests", "createDataRequest", "getDataRequest", "exportOwnData", "deleteOwnProfile", "getOwnDataRequest",
	"getPlatformStatus", "getSsoConfig", "updateSsoConfig", "listActivityLog"}

// supportOperations — реализованные операции консоли поддержки (R1.4):
// Schemathesis проверяет их отдельным проходом против слушателя консоли
// (сервер support контракта) с токеном сотрудника со вторым фактором.
// Задача, реализующая операцию консоли, дописывает её сюда и в
// schemathesis.toml.
var supportOperations = []string{"supportListOrganizations", "supportListAuditLog", "supportBlockOrganization",
	"supportUnblockOrganization", "supportFindDevice", "supportResetClaimCode", "supportForceRebindDevice"}

// SchemathesisImage — версия закреплена: новая версия Schemathesis
// добавляет проверки, и красный шаг 4 должен означать изменение кода, а
// не инструмента (00-conventions.md, раздел 3.1a).
const SchemathesisImage = "schemathesis/schemathesis:v4.29.0"

// spec — контракт из docs/ (00-conventions.md, раздел 1): копия рядом с
// тестом разошлась бы с оригиналом.
const spec = "docs/phases/phase-b-requirements-and-contracts/api/alveola-api.yaml"

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, parent, dir, "не найден go.mod")
		dir = parent
	}
}

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

func TestSchemathesis(t *testing.T) {
	root := repoRoot(t)
	idp := testkit.OIDC(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	pw := problem.New(logger)

	tenant := uuid.New()
	agg := mocks.NewTelemetryAggregation(t)
	site := uuid.New()
	agg.EXPECT().GetLatestReadings(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req port.GetLatestReadingsRequest) (port.GetLatestReadingsResponse, error) {
			at := time.Now().UTC().Truncate(time.Millisecond)
			return port.GetLatestReadingsResponse{Items: []port.LatestReading{
				{DeviceID: uuid.New(), Point: port.RawPoint{ObservedAt: at, CO2PPM: 1200, TemperatureC: 22.5,
					HumidityPct: 41, AQI: 125, AQIDominantMetric: port.MetricCO2PPM, AQIFormulaVersion: 1}},
				{DeviceID: uuid.New(), SiteID: site, Room: "Класс 101", Point: port.RawPoint{ObservedAt: at,
					CO2PPM: 450, TemperatureC: 21, HumidityPct: 45, AQI: 0, AQIDominantMetric: port.MetricUnknown,
					AQIFormulaVersion: 1}},
			}}, nil
		}).Maybe()
	// История (R0.6.6): сырые точки для raw, агрегаты для hour и day —
	// разные схемы ответа (oneOf); окно шире 24 ч у raw — 400 с допустимым
	// разрешением (HistoryRangeProblem), как у модуля.
	agg.EXPECT().GetHistory(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req port.GetHistoryRequest) (port.GetHistoryResponse, error) {
			if req.Resolution == port.ResolutionRaw && req.Range.To.Sub(req.Range.From) > port.MaxRawWindow {
				return port.GetHistoryResponse{}, apperr.TooWide(apperr.Window{AllowedResolution: "hour",
					MaxWindow: port.MaxRawWindow}, nil, "Для разрешения raw окно не шире 24 ч.")
			}
			out := port.GetHistoryResponse{DeviceID: req.DeviceID, Resolution: req.Resolution,
				AQIFormulaVersions: []int32{2}, Comparable: true}
			at := req.Range.From.UTC().Truncate(time.Hour)
			if req.Resolution == port.ResolutionRaw {
				out.Raw = []port.RawPoint{{ObservedAt: req.Range.From.UTC(), CO2PPM: 800, TemperatureC: 22, HumidityPct: 45,
					AQI: 50, AQIDominantMetric: port.MetricCO2PPM, AQIFormulaVersion: 2}}
				return out, nil
			}
			out.Aggregated = []port.AggregatePoint{{BucketStart: at, Samples: 120, AQIFormulaVersion: 2,
				CO2PPM: port.AggregateValue{Avg: 900, Max: 1200}, TemperatureC: port.AggregateValue{Avg: 22, Max: 23},
				HumidityPct: port.AggregateValue{Avg: 45, Max: 50}, AQI: port.AggregateValue{Avg: 75, Max: 125}}}
			return out, nil
		}).Maybe()
	tenants := tenantmocks.NewTenant(t)
	// Организация теста — на тарифе Pro (R2.7.1): журнал действий
	// listActivityLog доступен на Pro и Enterprise, на пробном тарифе
	// Schemathesis видел бы только 403 и не проверил бы схему ответа 200.
	tenants.EXPECT().GetTenant(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetTenantRequest) (tenantport.GetTenantResponse, error) {
			return tenantport.GetTenantResponse{Tenant: tenantport.TenantInfo{
				TenantID: req.TenantID, Name: "Школа", Plan: tenantport.PlanPro, Status: tenantport.StatusActive,
			}}, nil
		}).Maybe()

	tenants.EXPECT().GetEffectiveScope(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetEffectiveScopeRequest) (tenantport.GetEffectiveScopeResponse, error) {
			return tenantport.GetEffectiveScopeResponse{Scope: tenantport.EffectiveScope{
				TenantID: req.TenantID, UserID: req.UserID, OrgRole: tenantport.RoleOwner, OrgWide: true,
			}}, nil
		}).Maybe()
	// Приглашения (R0.4.7): приглашение создаётся с ролью запроса,
	// перечень — одна страница, отзыв — успех; приём — пользователь токена
	// уже состоит в организации, ответ 409 даёт Gateway до порта.
	tenants.EXPECT().InviteUser(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.InviteUserRequest) (tenantport.InviteUserResponse, error) {
			role := req.Role
			if role == "" {
				role = tenantport.RoleViewer
			}
			return tenantport.InviteUserResponse{Invitation: tenantport.InvitationInfo{
				InvitationID: uuid.New(), TenantID: req.TenantID, Email: req.Email, Role: role,
				Status: tenantport.InvitationPending, ExpiresAt: time.Now().UTC().Add(7 * 24 * time.Hour),
			}}, nil
		}).Maybe()
	tenants.EXPECT().ListInvitations(mock.Anything, mock.Anything).Return(tenantport.ListInvitationsResponse{
		Invitations: []tenantport.InvitationInfo{{InvitationID: uuid.New(), TenantID: tenant, Email: "guest@example.test",
			Role: tenantport.RoleAdmin, Status: tenantport.InvitationPending, ExpiresAt: time.Now().UTC().Add(time.Hour)}},
		Page: tenantport.PageResponse{NextCursor: "next"},
	}, nil).Maybe()
	// Отозванное приглашение повторно не отзывается (404), как в модуле.
	var revoked sync.Map
	tenants.EXPECT().RevokeInvitation(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.RevokeInvitationRequest) (tenantport.RevokeInvitationResponse, error) {
			if _, gone := revoked.LoadOrStore(req.InvitationID, true); gone {
				return tenantport.RevokeInvitationResponse{}, apperr.Wrap(apperr.NotFound, errors.New("приглашение отозвано"))
			}
			return tenantport.RevokeInvitationResponse{Revoked: true}, nil
		}).Maybe()
	// Участники (R0.4.8): перечень — владелец и участник без имени, смена
	// роли — участник с ролью запроса, исключение — успех.
	tenants.EXPECT().ListMembers(mock.Anything, mock.Anything).Return(tenantport.ListMembersResponse{
		Members: []tenantport.MembershipInfo{
			{TenantID: tenant, UserID: uuid.New(), Email: "owner@example.test", DisplayName: "Анна", Role: tenantport.RoleOwner,
				Status: tenantport.MemberStatusActive, JoinedAt: time.Now().UTC()},
			{TenantID: tenant, UserID: uuid.New(), Email: "viewer@example.test", Role: tenantport.RoleViewer,
				Status: tenantport.MemberStatusActive, JoinedAt: time.Now().UTC()},
		},
		NextCursor: "next",
	}, nil).Maybe()
	// Исключённый участник для мока перестаёт существовать: проверка
	// Schemathesis «use after free» (сценарный проход) после DELETE ждёт
	// 404 на любую операцию с тем же участником.
	var removed sync.Map
	tenants.EXPECT().AssignRole(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.AssignRoleRequest) (tenantport.AssignRoleResponse, error) {
			if _, gone := removed.Load(req.UserID); gone {
				return tenantport.AssignRoleResponse{}, apperr.Wrap(apperr.NotFound, errors.New("участник исключён"))
			}
			return tenantport.AssignRoleResponse{Membership: tenantport.MembershipInfo{
				TenantID: req.TenantID, UserID: req.UserID, Email: "member@example.test", Role: req.Role,
				Status: tenantport.MemberStatusActive, JoinedAt: time.Now().UTC(),
			}}, nil
		}).Maybe()
	tenants.EXPECT().RemoveMember(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.RemoveMemberRequest) (tenantport.RemoveMemberResponse, error) {
			if _, gone := removed.LoadOrStore(req.UserID, true); gone {
				return tenantport.RemoveMemberResponse{}, apperr.Wrap(apperr.NotFound, errors.New("участник исключён"))
			}
			return tenantport.RemoveMemberResponse{Removed: true}, nil
		}).Maybe()
	// Подписка (R0.4.10): пробный период организации теста.
	trialStart := time.Now().UTC().Truncate(time.Second)
	tenants.EXPECT().GetSubscription(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetSubscriptionRequest) (tenantport.GetSubscriptionResponse, error) {
			return tenantport.GetSubscriptionResponse{Subscription: tenantport.SubscriptionInfo{
				SubscriptionID: req.TenantID, TenantID: req.TenantID, Plan: tenantport.PlanTrial,
				Status: tenantport.SubscriptionTrial, PeriodStart: trialStart, PeriodEnd: trialStart.Add(14 * 24 * time.Hour),
			}}, nil
		}).Maybe()
	// Использование (R0.4.12): устройства на 80 % предела, пользователи
	// исчерпаны — оба предупреждения в ответе.
	tenants.EXPECT().GetUsageReport(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetUsageReportRequest) (tenantport.GetUsageReportResponse, error) {
			return tenantport.GetUsageReportResponse{Usage: tenantport.UsageReport{
				TenantID: req.TenantID, Plan: tenantport.PlanTrial,
				Devices:             tenantport.Usage{Resource: tenantport.QuotaDevices, Current: 4, Limit: 5},
				Users:               tenantport.Usage{Resource: tenantport.QuotaUsers, Current: 3, Limit: 3},
				PendingInvitations:  1,
				Sites:               tenantport.Usage{Resource: tenantport.QuotaSites, Limit: 1},
				RulesPerDeviceLimit: 3, HistoryRetentionDays: 14,
			}}, nil
		}).Maybe()
	// Площадки (R1.3.5): создание и изменение — площадка тела, карточка —
	// площадка пути с версией, перечень — одна страница с продолжением у
	// первой, удаление — успех. Удалённая площадка организации больше не
	// принадлежит (источник принадлежности её не находит): проверка «use
	// after free» ждёт 404 на любую операцию с ней.
	var deletedSites sync.Map
	siteInfo := func(id, tenantID uuid.UUID, name string) tenantport.SiteInfo {
		return tenantport.SiteInfo{SiteID: id, TenantID: tenantID, Name: name, DeviceCount: 1,
			CreatedAt: time.Now().UTC().Truncate(time.Second), ETag: `"v1"`}
	}
	tenants.EXPECT().CreateSite(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.CreateSiteRequest) (tenantport.CreateSiteResponse, error) {
			return tenantport.CreateSiteResponse{Site: siteInfo(uuid.New(), req.TenantID, req.Name)}, nil
		}).Maybe()
	tenants.EXPECT().GetSite(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetSiteRequest) (tenantport.GetSiteResponse, error) {
			return tenantport.GetSiteResponse{Site: siteInfo(req.SiteID, req.TenantID, "Корпус А")}, nil
		}).Maybe()
	tenants.EXPECT().RenameSite(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.RenameSiteRequest) (tenantport.RenameSiteResponse, error) {
			return tenantport.RenameSiteResponse{Site: siteInfo(req.SiteID, req.TenantID, req.Name)}, nil
		}).Maybe()
	tenants.EXPECT().ListSites(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.ListSitesRequest) (tenantport.ListSitesResponse, error) {
			resp := tenantport.ListSitesResponse{Sites: []tenantport.SiteInfo{siteInfo(uuid.New(), req.TenantID, "Корпус Б")}}
			if req.Page.Cursor == "" {
				resp.Page.NextCursor = "next"
			}
			return resp, nil
		}).Maybe()
	tenants.EXPECT().DeleteSite(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.DeleteSiteRequest) (tenantport.DeleteSiteResponse, error) {
			deletedSites.Store(req.SiteID.String(), true)
			return tenantport.DeleteSiteResponse{Deleted: true}, nil
		}).Maybe()
	// Роли на площадках (R1.3.6): выдача возвращает роль запроса,
	// перечень — одна роль и следующая страница, отзыв — успех.
	grantInfo := func(tenantID, userID, siteID, by uuid.UUID, role tenantport.SiteRole) tenantport.SiteRoleGrantInfo {
		return tenantport.SiteRoleGrantInfo{GrantID: uuid.New(), TenantID: tenantID, UserID: userID, SiteID: siteID,
			Role: role, GrantedByUserID: by, GrantedAt: time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC),
			Email: "engineer@example.test"}
	}
	tenants.EXPECT().GrantSiteRole(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GrantSiteRoleRequest) (tenantport.GrantSiteRoleResponse, error) {
			return tenantport.GrantSiteRoleResponse{Grant: grantInfo(req.TenantID, req.UserID, req.SiteID,
				req.GrantedByUserID, req.Role)}, nil
		}).Maybe()
	tenants.EXPECT().ListSiteRoles(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.ListSiteRolesRequest) (tenantport.ListSiteRolesResponse, error) {
			resp := tenantport.ListSiteRolesResponse{Grants: []tenantport.SiteRoleGrantInfo{
				grantInfo(req.TenantID, uuid.New(), req.SiteID, uuid.New(), tenantport.SiteRoleViewer)}}
			if req.Page.Cursor == "" {
				resp.Page.NextCursor = "next"
			}
			return resp, nil
		}).Maybe()
	tenants.EXPECT().RevokeSiteRole(mock.Anything, mock.Anything).
		Return(tenantport.RevokeSiteRoleResponse{Revoked: true}, nil).Maybe()
	// Заявки на выгрузку данных (R1.5.2): заявка принимается в pending со
	// сроком 30 дней, перечень — готовая и прерванная, карточка — готовая
	// заявка с идентификатором пути (ссылки нет: хранилище архивов в тесте
	// не подключено).
	requestedAt := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	dataRequest := func(tenant, id uuid.UUID, status tenantport.DataRequestStatus) tenantport.DataRequestInfo {
		r := tenantport.DataRequestInfo{RequestID: id, TenantID: tenant, Kind: tenantport.DataRequestExport, Status: status,
			RequestedAt: requestedAt, DueAt: requestedAt.Add(30 * 24 * time.Hour)}
		switch status {
		case tenantport.DataRequestReady:
			r.CompletedAt, r.ExportURI, r.ExportExpiresAt = requestedAt.Add(time.Hour), "s3://exports/k.zip", requestedAt.Add(7*24*time.Hour)
		case tenantport.DataRequestFailed:
			r.CompletedAt, r.FailureReason = requestedAt.Add(time.Hour), "хранилище недоступно"
		case tenantport.DataRequestPending, tenantport.DataRequestInProgress, tenantport.DataRequestCompleted:
			// Незавершённая (и завершённая удалением) заявка — без ссылки и причины.
		}
		return r
	}
	tenants.EXPECT().RequestDataExport(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.RequestDataExportRequest) (tenantport.RequestDataExportResponse, error) {
			return tenantport.RequestDataExportResponse{Created: true,
				Request: dataRequest(req.TenantID, uuid.New(), tenantport.DataRequestPending)}, nil
		}).Maybe()
	tenants.EXPECT().ListDataRequests(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.ListDataRequestsRequest) (tenantport.ListDataRequestsResponse, error) {
			return tenantport.ListDataRequestsResponse{Requests: []tenantport.DataRequestInfo{
				dataRequest(req.TenantID, uuid.New(), tenantport.DataRequestReady),
				dataRequest(req.TenantID, uuid.New(), tenantport.DataRequestFailed),
			}}, nil
		}).Maybe()
	tenants.EXPECT().GetDataRequest(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetDataRequestRequest) (tenantport.GetDataRequestResponse, error) {
			return tenantport.GetDataRequestResponse{Request: dataRequest(req.TenantID, req.RequestID, tenantport.DataRequestReady)}, nil
		}).Maybe()
	// Заявки субъекта (R1.5.5): выгрузка — pending со сроком 12 дней,
	// уничтожение — pending со сроком 30 дней.
	tenants.EXPECT().RequestSubjectExport(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.RequestSubjectRequest) (tenantport.RequestSubjectResponse, error) {
			r := dataRequest(req.TenantID, uuid.New(), tenantport.DataRequestPending)
			r.SubjectUserID, r.DueAt = req.UserID, requestedAt.Add(12*24*time.Hour)
			return tenantport.RequestSubjectResponse{Created: true, Request: r}, nil
		}).Maybe()
	tenants.EXPECT().RequestSubjectDeletion(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.RequestSubjectRequest) (tenantport.RequestSubjectResponse, error) {
			r := dataRequest(req.TenantID, uuid.New(), tenantport.DataRequestPending)
			r.Kind, r.SubjectUserID = tenantport.DataRequestDeletion, req.UserID
			return tenantport.RequestSubjectResponse{Created: true, Request: r}, nil
		}).Maybe()
	// Пользователь токена — владелец организации теста.
	roles := authzmocks.NewRoleSource(t)
	roles.EXPECT().Roles(mock.Anything, mock.Anything, mock.Anything).Return(authz.Roles{Org: authz.OrgOwner}, nil).Maybe()
	// Устройства (R0.5.2): привязка возвращает привязанное устройство с
	// серийным номером запроса, карточка — устройство организации теста с
	// идентификатором пути (любое устройство принадлежит ей), перечень —
	// одна страница.
	devices := devicemocks.NewDeviceRegistry(t)
	devices.EXPECT().BindDevice(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req deviceport.BindDeviceRequest) (deviceport.BindDeviceResponse, error) {
			return deviceport.BindDeviceResponse{Device: deviceport.Device{
				DeviceID: uuid.New(), TenantID: req.TenantID, SerialNumber: req.SerialNumber, Room: req.Room,
				Status: deviceport.DeviceStatusBound, BindingGeneration: 1, RequestedTelemetryIntervalSec: 30,
				BoundAt: time.Now().UTC().Truncate(time.Second),
			}}, nil
		}).Maybe()
	devices.EXPECT().GetDevice(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req deviceport.GetDeviceRequest) (deviceport.GetDeviceResponse, error) {
			return deviceport.GetDeviceResponse{Device: deviceport.Device{
				DeviceID: req.DeviceID, TenantID: req.TenantID, SerialNumber: "ALV-0001", SiteID: site,
				Status: deviceport.DeviceStatusBound, BindingGeneration: 2, RequestedTelemetryIntervalSec: 30,
				ReportedTelemetryIntervalSec: 30, BoundAt: time.Now().UTC().Truncate(time.Second),
			}}, nil
		}).Maybe()
	// Следующая страница есть только у первой: обход страниц
	// (getDevicesStatus, R0.5.5) обязан завершиться.
	devices.EXPECT().ListDevices(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req deviceport.ListDevicesRequest) (deviceport.ListDevicesResponse, error) {
			resp := deviceport.ListDevicesResponse{Devices: []deviceport.Device{{DeviceID: uuid.New(), TenantID: tenant,
				SerialNumber: "ALV-0002", Room: "Класс 101", Status: deviceport.DeviceStatusBound, BindingGeneration: 1,
				RequestedTelemetryIntervalSec: 30}}}
			if req.Page.Cursor == "" {
				resp.Page.NextCursor = "next"
			}
			return resp, nil
		}).Maybe()
	// Отвязка (R0.5.4): устройство после отвязки и новый код. Отвязанное
	// устройство организации больше не принадлежит: источник
	// принадлежности его не находит — проверка Schemathesis «use after
	// free» (сценарный проход) ждёт 404 на любую операцию с ним.
	var unbound sync.Map
	devices.EXPECT().UnbindDevice(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req deviceport.UnbindDeviceRequest) (deviceport.UnbindDeviceResponse, error) {
			unbound.Store(req.DeviceID.String(), true)
			return deviceport.UnbindDeviceResponse{Device: deviceport.Device{
				DeviceID: req.DeviceID, SerialNumber: "ALV-0001", Status: deviceport.DeviceStatusUnbound,
				BindingGeneration: 3, RequestedTelemetryIntervalSec: 30,
			}, NewClaimCode: "ABCDE-FGHJK"}, nil
		}).Maybe()
	// Состояние связи (R0.5.5): устройство в сети с последним признаком;
	// пакет — по элементу на запрошенное устройство.
	runtime := runtimemocks.NewDeviceRuntime(t)
	connectivity := func(id uuid.UUID) runtimeport.DeviceConnectivity {
		at := time.Now().UTC().Truncate(time.Second)
		return runtimeport.DeviceConnectivity{DeviceID: id, TenantID: tenant, SiteID: site, State: runtimeport.StateOnline,
			Reason: runtimeport.ReasonReconnect, LastSeenAt: at, ChangedAt: at, TimeoutSec: 85}
	}
	runtime.EXPECT().GetDeviceStatus(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req runtimeport.GetDeviceStatusRequest) (runtimeport.GetDeviceStatusResponse, error) {
			return runtimeport.GetDeviceStatusResponse{Connectivity: connectivity(req.DeviceID)}, nil
		}).Maybe()
	runtime.EXPECT().BatchGetDeviceStatus(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req runtimeport.BatchGetDeviceStatusRequest) (runtimeport.BatchGetDeviceStatusResponse, error) {
			out := runtimeport.BatchGetDeviceStatusResponse{}
			for _, id := range req.DeviceIDs {
				out.Items = append(out.Items, connectivity(id))
			}
			return out, nil
		}).Maybe()
	// Команды (R1.2.3): постановка — команда в состоянии accepted (вид без
	// исполнителя — 422, как у модуля); карточка и перечень — поставленные
	// этим тестом, иначе 404.
	var cmdMu sync.Mutex
	cmds := map[uuid.UUID]runtimeport.Command{}
	runtime.EXPECT().EnqueueCommand(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req runtimeport.EnqueueCommandRequest) (runtimeport.EnqueueCommandResponse, error) {
			if req.Kind != runtimeport.CommandSetTelemetryInterval {
				return runtimeport.EnqueueCommandResponse{}, apperr.InvalidInput(apperr.Violation{Pointer: "/kind",
					Detail: "команда этого вида не поддерживается", Code: "unsupported"})
			}
			at := time.Now().UTC().Truncate(time.Millisecond)
			c := runtimeport.Command{ID: uuid.New(), TenantID: req.TenantID, DeviceID: req.DeviceID, Kind: req.Kind,
				State: runtimeport.CommandAccepted, TelemetryIntervalSec: req.TelemetryIntervalSec, CreatedAt: at,
				ExpiresAt: at.Add(24 * time.Hour)}
			cmdMu.Lock()
			cmds[c.ID] = c
			cmdMu.Unlock()
			return runtimeport.EnqueueCommandResponse{Command: c}, nil
		}).Maybe()
	runtime.EXPECT().GetCommand(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req runtimeport.GetCommandRequest) (runtimeport.GetCommandResponse, error) {
			cmdMu.Lock()
			defer cmdMu.Unlock()
			c, ok := cmds[req.CommandID]
			if !ok || c.TenantID != req.TenantID {
				return runtimeport.GetCommandResponse{}, apperr.New(apperr.NotFound, "нет команды")
			}
			return runtimeport.GetCommandResponse{Command: c}, nil
		}).Maybe()
	runtime.EXPECT().ListCommands(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req runtimeport.ListCommandsRequest) (runtimeport.ListCommandsResponse, error) {
			cmdMu.Lock()
			defer cmdMu.Unlock()
			out := runtimeport.ListCommandsResponse{}
			for _, c := range cmds {
				if c.TenantID == req.TenantID && c.DeviceID == req.DeviceID {
					out.Commands = append(out.Commands, c)
				}
			}
			return out, nil
		}).Maybe()
	// Правила (R0.7.1): создание — правило устройства тела с умолчаниями,
	// карточка и изменение — правило с идентификатором пути на устройстве
	// организации теста, перечень — одна страница. Удалённое правило для
	// мока перестаёт существовать: проверка «use after free» ждёт 404.
	monitoring := monitoringmocks.NewMonitoringRules(t)
	ruleAt := time.Now().UTC().Truncate(time.Second)
	thresholdRule := func(id, device uuid.UUID) monitoringport.ThresholdRule {
		return monitoringport.ThresholdRule{RuleID: id, TenantID: tenant, DeviceID: device,
			Metric: monitoringport.RuleMetricCO2PPM, Operator: monitoringport.OperatorGT, Value: 1000,
			Scope: monitoringport.RuleScopeDevice, ForDurationSec: 60, RepeatIntervalSec: 900,
			Severity: monitoringport.RuleSeverityWarning, Enabled: true, CreatedAt: ruleAt, UpdatedAt: ruleAt, ETag: `"v1"`}
	}
	var deletedRules sync.Map
	ruleGone := apperr.Wrap(apperr.NotFound, errors.New("правило удалено"))
	monitoring.EXPECT().CreateRule(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req monitoringport.CreateRuleRequest) (monitoringport.CreateRuleResponse, error) {
			return monitoringport.CreateRuleResponse{Rule: thresholdRule(uuid.New(), req.DeviceID)}, nil
		}).Maybe()
	monitoring.EXPECT().GetRule(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req monitoringport.GetRuleRequest) (monitoringport.GetRuleResponse, error) {
			if _, gone := deletedRules.Load(req.RuleID); gone {
				return monitoringport.GetRuleResponse{}, ruleGone
			}
			return monitoringport.GetRuleResponse{Rule: thresholdRule(req.RuleID, uuid.New())}, nil
		}).Maybe()
	monitoring.EXPECT().UpdateRule(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req monitoringport.UpdateRuleRequest) (monitoringport.UpdateRuleResponse, error) {
			return monitoringport.UpdateRuleResponse{Rule: thresholdRule(req.RuleID, uuid.New())}, nil
		}).Maybe()
	monitoring.EXPECT().DeleteRule(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req monitoringport.DeleteRuleRequest) (monitoringport.DeleteRuleResponse, error) {
			deletedRules.Store(req.RuleID, true)
			return monitoringport.DeleteRuleResponse{Deleted: true}, nil
		}).Maybe()
	monitoring.EXPECT().ListRules(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req monitoringport.ListRulesRequest) (monitoringport.ListRulesResponse, error) {
			resp := monitoringport.ListRulesResponse{Rules: []monitoringport.ThresholdRule{thresholdRule(uuid.New(), uuid.New())}}
			if req.Page.Cursor == "" {
				resp.Page.NextCursor = uuid.NewString()
			}
			return resp, nil
		}).Maybe()
	// Тревоги (R0.7.2): карточка — открытая тревога по правилу с
	// идентификатором пути, журнал — тревога по правилу и закрытая тревога
	// о потере связи на одной странице.
	alertAt := time.Now().UTC().Truncate(time.Second)
	thresholdAlert := func(id uuid.UUID) monitoringport.Alert {
		return monitoringport.Alert{ID: id, TenantID: tenant, DeviceID: uuid.New(), SiteID: site, RuleID: uuid.New(),
			Kind: monitoringport.KindThresholdBreach, State: monitoringport.AlertStateFiring,
			Severity: monitoringport.RuleSeverityCritical, Metric: monitoringport.RuleMetricTemperatureC,
			Value: 22.4, Threshold: 22.4, Seq: 1, TriggeredAt: alertAt}
	}
	monitoring.EXPECT().GetAlert(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req monitoringport.GetAlertRequest) (monitoringport.GetAlertResponse, error) {
			return monitoringport.GetAlertResponse{Alert: thresholdAlert(req.AlertID)}, nil
		}).Maybe()
	// Подтверждение (R0.7.5): тревога пути в acknowledged с пользователем
	// токена.
	monitoring.EXPECT().AcknowledgeAlert(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req monitoringport.AcknowledgeAlertRequest) (monitoringport.AcknowledgeAlertResponse, error) {
			a := thresholdAlert(req.AlertID)
			a.State, a.AcknowledgedBy, a.AcknowledgedAt = monitoringport.AlertStateAcknowledged, req.AcknowledgedByUserID,
				alertAt.Add(time.Minute)
			return monitoringport.AcknowledgeAlertResponse{Alert: a}, nil
		}).Maybe()
	// Ручное закрытие (R1.6.1): тревога пути в resolved с основанием
	// manual, закрывшим — пользователем токена — и комментарием запроса.
	monitoring.EXPECT().ResolveAlert(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req monitoringport.ResolveAlertRequest) (monitoringport.ResolveAlertResponse, error) {
			a := thresholdAlert(req.AlertID)
			a.State, a.Resolution, a.ResolvedAt = monitoringport.AlertStateResolved, monitoringport.ResolutionManual,
				alertAt.Add(time.Minute)
			a.ResolvedBy, a.ResolutionComment = req.ResolvedByUserID, req.Comment
			return monitoringport.ResolveAlertResponse{Alert: a}, nil
		}).Maybe()
	monitoring.EXPECT().ListAlerts(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req monitoringport.ListAlertsRequest) (monitoringport.ListAlertsResponse, error) {
			resp := monitoringport.ListAlertsResponse{Alerts: []monitoringport.Alert{thresholdAlert(uuid.New()), {
				ID: uuid.New(), TenantID: tenant, DeviceID: uuid.New(), Kind: monitoringport.KindDeviceOffline,
				State: monitoringport.AlertStateResolved, Severity: monitoringport.RuleSeverityWarning, Seq: 2,
				TriggeredAt: alertAt, ResolvedAt: alertAt.Add(time.Minute), Resolution: monitoringport.ResolutionDeviceOnline,
			}}}
			if req.Page.Cursor == "" {
				resp.Page.NextCursor = uuid.NewString()
			}
			return resp, nil
		}).Maybe()
	// Контактные каналы (R0.8.1): перечень — адрес учётной записи и
	// неподтверждённый push на одной странице, добавление — канал запроса
	// в pending, подтверждение — канал пути в verified, удаление — успех,
	// повторное — 404, как в модуле.
	notifications := notificationmocks.NewNotifications(t)
	channelAt := time.Now().UTC().Truncate(time.Second)
	notifications.EXPECT().ListContactChannels(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req notificationport.ListContactChannelsRequest) (notificationport.ListContactChannelsResponse, error) {
			resp := notificationport.ListContactChannelsResponse{Channels: []notificationport.ContactChannel{
				{ChannelID: uuid.New(), Channel: notificationport.ChannelEmail, MaskedAddress: "o***@example.test",
					VerificationStatus: notificationport.VerificationVerified, VerifiedAt: channelAt},
				{ChannelID: uuid.New(), Channel: notificationport.ChannelPush, PushProvider: notificationport.PushWebPush,
					MaskedAddress: "fcm.googleapis.com/…a1b2", VerificationStatus: notificationport.VerificationPending},
			}}
			if req.Page.Cursor == "" {
				resp.Page.NextCursor = uuid.NewString()
			}
			return resp, nil
		}).Maybe()
	notifications.EXPECT().AddContactChannel(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req notificationport.AddContactChannelRequest) (notificationport.AddContactChannelResponse, error) {
			return notificationport.AddContactChannelResponse{Channel: notificationport.ContactChannel{ChannelID: uuid.New(),
				Channel: req.Channel, PushProvider: req.PushProvider, MaskedAddress: "***",
				VerificationStatus: notificationport.VerificationPending}}, nil
		}).Maybe()
	notifications.EXPECT().VerifyContactChannel(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req notificationport.VerifyContactChannelRequest) (notificationport.VerifyContactChannelResponse, error) {
			return notificationport.VerifyContactChannelResponse{Channel: notificationport.ContactChannel{ChannelID: req.ChannelID,
				Channel: notificationport.ChannelPush, PushProvider: notificationport.PushWebPush, MaskedAddress: "***",
				VerificationStatus: notificationport.VerificationVerified, VerifiedAt: channelAt}}, nil
		}).Maybe()
	var removedChannels sync.Map
	notifications.EXPECT().RemoveContactChannel(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req notificationport.RemoveContactChannelRequest) (notificationport.RemoveContactChannelResponse, error) {
			if _, gone := removedChannels.LoadOrStore(req.ChannelID, true); gone {
				return notificationport.RemoveContactChannelResponse{}, apperr.Wrap(apperr.NotFound, errors.New("канал удалён"))
			}
			return notificationport.RemoveContactChannelResponse{Removed: true}, nil
		}).Maybe()
	// Предпочтения оповещений (R1.6.4): по умолчанию — почта и push, без
	// окна; изменение возвращает настройки запроса (канал критических —
	// почта, если не задан) с новой версией.
	notifications.EXPECT().GetChannelPreferences(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req notificationport.GetChannelPreferencesRequest) (notificationport.GetChannelPreferencesResponse, error) {
			return notificationport.GetChannelPreferencesResponse{Preferences: notificationport.ChannelPreferences{
				TenantID: req.TenantID, UserID: req.UserID,
				Channels:                 []notificationport.Channel{notificationport.ChannelEmail, notificationport.ChannelPush},
				CriticalChannelDuringDND: notificationport.ChannelEmail, ETag: `"0123456789abcdef0123456789abcdef"`,
			}}, nil
		}).Maybe()
	notifications.EXPECT().SetChannelPreferences(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req notificationport.SetChannelPreferencesRequest) (notificationport.SetChannelPreferencesResponse, error) {
			p := req.Preferences
			p.TenantID, p.UserID, p.ETag = req.TenantID, req.UserID, `"fedcba9876543210fedcba9876543210"`
			if p.CriticalChannelDuringDND == "" {
				p.CriticalChannelDuringDND = notificationport.ChannelEmail
			}
			return notificationport.SetChannelPreferencesResponse{Preferences: p}, nil
		}).Maybe()
	// Настройка push организации (R2.7.3, EN-R2.7c): чтение — push
	// включён владельцем с принятой версией предупреждения; изменение
	// возвращает значение запроса. Отказ без версии предупреждения (422),
	// отзыв каналов при выключении и 409 добавления канала проверяют
	// интеграционные тесты модуля и процесса serve.
	// Параметры push (R0.8.6, R2.7.3, с R2.5.2 — от модуля): публичный ключ
	// VAPID и провайдеры RuStore Push, Web Push и FCM.
	notifications.EXPECT().GetPushConfig(mock.Anything, mock.Anything).Return(notificationport.GetPushConfigResponse{
		Providers: []notificationport.PushProvider{notificationport.PushRuStore, notificationport.PushWebPush,
			notificationport.PushFCM},
		VAPIDPublicKey: "BIYSftUzj-gIs4oh75VMgXczX-HqmBqa01CSDeN8_2bU3HV02hC1QNhxSQWmH42nNTcmqeYB1cGDmoQl_dqsk-8",
		CrossBorderNotice: notificationport.PushNotice{Version: notificationport.CrossBorderNoticeVersion,
			Text: notificationport.CrossBorderNoticeText},
		OrganizationEnabled: true}, nil).Maybe()
	notifications.EXPECT().GetPushPolicy(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req notificationport.GetPushPolicyRequest) (notificationport.GetPushPolicyResponse, error) {
			return notificationport.GetPushPolicyResponse{Policy: notificationport.PushPolicy{TenantID: req.TenantID,
				Enabled: true, Decided: true, AcceptedNoticeVersion: notificationport.OwnerPushNoticeVersion,
				ChangedBy: uuid.New(), ChangedAt: channelAt, OwnerNotice: notificationport.PushNotice{Version: notificationport.OwnerPushNoticeVersion, Text: notificationport.OwnerPushNoticeText}}}, nil
		}).Maybe()
	notifications.EXPECT().SetPushPolicy(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req notificationport.SetPushPolicyRequest) (notificationport.SetPushPolicyResponse, error) {
			return notificationport.SetPushPolicyResponse{Policy: notificationport.PushPolicy{TenantID: req.TenantID,
				Enabled: req.Enabled, Decided: true, AcceptedNoticeVersion: notificationport.OwnerPushNoticeVersion,
				ChangedBy: req.UserID, ChangedAt: channelAt, OwnerNotice: notificationport.PushNotice{Version: notificationport.OwnerPushNoticeVersion, Text: notificationport.OwnerPushNoticeText}}}, nil
		}).Maybe()
	// Журнал доставки (R0.8.5): отправленное письмо о тревоге, подавленное
	// напоминание и приглашение (адресат — не пользователь) на одной
	// странице.
	notifications.EXPECT().GetNotificationLog(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req notificationport.GetNotificationLogRequest) (notificationport.GetNotificationLogResponse, error) {
			alert := uuid.New()
			resp := notificationport.GetNotificationLogResponse{Deliveries: []notificationport.NotificationDelivery{
				{DeliveryID: uuid.New(), AlertID: alert, SiteID: site, UserID: uuid.New(), Channel: notificationport.ChannelEmail,
					MaskedAddress: "o***@example.test", Status: "SENT", Attempt: 1, SentAt: channelAt},
				{DeliveryID: uuid.New(), AlertID: alert, UserID: uuid.New(), Channel: notificationport.ChannelEmail,
					MaskedAddress: "o***@example.test", Status: "SUPPRESSED", SuppressionReason: "ALERT_ACKNOWLEDGED", RepeatIndex: 1},
				{DeliveryID: uuid.New(), Channel: notificationport.ChannelEmail, MaskedAddress: "g***@example.test",
					Status: "FAILED", FailureReason: "SMTP 550", Attempt: 1},
				{DeliveryID: uuid.New(), AlertID: alert, UserID: uuid.New(), Channel: notificationport.ChannelPush,
					PushProvider: notificationport.PushRuStore, MaskedAddress: "RuStore …0001", Status: "SENT", Attempt: 1,
					SentAt: channelAt},
			}}
			if req.Page.Cursor == "" {
				resp.Page.NextCursor = uuid.NewString()
			}
			return resp, nil
		}).Maybe()
	// Закрепление и открепление (R1.3.5): устройство пути с площадкой тела
	// либо без площадки.
	devices.EXPECT().AssignDeviceToSite(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req deviceport.AssignDeviceToSiteRequest) (deviceport.AssignDeviceToSiteResponse, error) {
			return deviceport.AssignDeviceToSiteResponse{Device: deviceport.Device{DeviceID: req.DeviceID, TenantID: req.TenantID,
				SerialNumber: "ALV-0001", SiteID: req.SiteID, Status: deviceport.DeviceStatusBound, BindingGeneration: 2,
				RequestedTelemetryIntervalSec: 30}}, nil
		}).Maybe()
	devices.EXPECT().DetachDeviceFromSite(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req deviceport.DetachDeviceFromSiteRequest) (deviceport.DetachDeviceFromSiteResponse, error) {
			return deviceport.DetachDeviceFromSiteResponse{Device: deviceport.Device{DeviceID: req.DeviceID, TenantID: req.TenantID,
				SerialNumber: "ALV-0001", Status: deviceport.DeviceStatusBound, BindingGeneration: 2,
				RequestedTelemetryIntervalSec: 30}}, nil
		}).Maybe()
	sitesLocated := authzmocks.NewResourceLocator(t)
	sitesLocated.EXPECT().Locate(mock.Anything, mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, _ uuid.UUID, r authz.Resource) (authz.Placement, bool, error) {
			_, gone := deletedSites.Load(r.ID)
			return authz.Placement{SiteID: uuid.MustParse(r.ID)}, !gone, nil
		}).Maybe()
	located := authzmocks.NewResourceLocator(t)
	located.EXPECT().Locate(mock.Anything, mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, _ uuid.UUID, r authz.Resource) (authz.Placement, bool, error) {
			_, gone := unbound.Load(r.ID)
			return authz.Placement{SiteID: site}, !gone, nil
		}).Maybe()

	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr, ok := ln.Addr().(*net.TCPAddr)
	require.True(t, ok)
	hostPort := addr.Port
	base := "http://" + testcontainers.HostInternal + ":" + strconv.Itoa(hostPort)

	// Вход через BFF: адрес возврата — адрес Gateway, каким его видит
	// Schemathesis; обмен кода поставщик отвергает (400 completeLogin).
	oidcCfg := idp.BFFConfig(base + httpin.BaseURL + "/auth/callback")
	a, err := authn.New(oidcCfg)
	require.NoError(t, err)
	exchanger, err := oidcclient.New(oidcCfg, nil)
	require.NoError(t, err)
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	cipher, err := crypto.New([]byte("0123456789abcdef0123456789abcdef"))
	require.NoError(t, err)
	sessions := session.NewManager(sessionstore.New(rdb, cipher), exchanger, a, clock.System{}, time.Hour, logger)
	cookies := session.NewCookies(config.Session{CookieName: "__Host-sid", TTL: time.Hour, Secure: true})
	bff := httpin.NewBFF(sessions, cookies, pw)
	// Восстановление доступа: порт identity принимает любой корректный
	// адрес (очередь — в модуле identity, R0.4.5).
	identity := identitymocks.NewIdentity(t)
	identity.EXPECT().RequestPasswordReset(mock.Anything, mock.Anything).
		Return(identityport.RequestPasswordResetResponse{}, nil).Maybe()
	public := bff.Public()
	// Федерация корпоративного провайдера (R1.8.3): чтение — ненастроенная
	// федерация, изменение возвращает настройки запроса в
	// pendingVerification с новой версией. Тариф, признак, отказы Keycloak и
	// If-Match проверяют интеграционные тесты модуля identity.
	identity.EXPECT().GetSsoConfig(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req identityport.GetSsoConfigRequest) (identityport.GetSsoConfigResponse, error) {
			alias := "sso-" + req.TenantID.String()
			return identityport.GetSsoConfigResponse{Config: identityport.SsoConfig{
				AllowedEmailDomains: []string{}, IdpAlias: alias, LoginURL: "http://localhost:8000/login?sso=" + alias,
				Status: identityport.SsoNotConfigured, ETag: `"0123456789abcdef01234567"`,
			}}, nil
		}).Maybe()
	identity.EXPECT().UpdateSsoConfig(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req identityport.UpdateSsoConfigRequest) (identityport.UpdateSsoConfigResponse, error) {
			c := req.Config
			c.IdpAlias = "sso-" + req.TenantID.String()
			c.LoginURL = "http://localhost:8000/login?sso=" + c.IdpAlias
			c.Status, c.ETag = identityport.SsoPendingVerification, `"fedcba9876543210fedcba98"`
			return identityport.UpdateSsoConfigResponse{Config: c}, nil
		}).Maybe()
	for pattern, h := range httpin.NewRecovery(identity, pw, nil, logger).Public() {
		public[pattern] = h
	}
	// Сводка состояния платформы (R1.7.2): деградация с открытым и
	// завершённым инцидентом и объявленным окном обслуживания — все поля
	// схемы PlatformStatus в ответе.
	health := adminmocks.NewPlatformHealth(t)
	incidentStart := time.Now().UTC().Add(-time.Hour)
	incidentEnd := incidentStart.Add(30 * time.Minute)
	health.EXPECT().GetPlatformStatus(mock.Anything, mock.Anything).Return(adminport.GetPlatformStatusResponse{
		State: adminport.StateDegraded, Availability30d: 0.9993,
		Maintenance: &adminport.MaintenanceWindow{From: incidentStart.Add(96 * time.Hour), To: incidentStart.Add(97 * time.Hour),
			Description: "Обновление СУБД", CriticalDeliveryPreserved: true},
		Incidents: []adminport.PlatformIncident{
			{IncidentID: uuid.New(), Severity: adminport.SeveritySev2, Summary: "Задержка оповещений.", StartedAt: incidentEnd},
			{IncidentID: uuid.New(), Severity: adminport.SeveritySev1, Summary: "Платформа недоступна.", StartedAt: incidentStart, ResolvedAt: &incidentEnd},
		},
		DashboardURL: "https://grafana.example/d/alveola-modules",
	}, nil).Maybe()
	for pattern, h := range httpin.NewPlatformStatus(health, pw, logger).Public() {
		public[pattern] = h
	}

	// Отзыв сертификата организацией (R1.6.2): отозван один сертификат,
	// запрет и разрыв сессии — с момента ответа.
	provisioning := provisioningmocks.NewDeviceProvisioning(t)
	provisioning.EXPECT().RevokeCertificate(mock.Anything, mock.Anything).RunAndReturn(
		func(context.Context, provisioningport.RevokeCertificateRequest) (provisioningport.RevokeCertificateResponse, error) {
			at := time.Now().UTC().Truncate(time.Second)
			return provisioningport.RevokeCertificateResponse{RevokedSerialsHex: []string{"0a1b2c"}, RevokedAt: at,
				EffectiveAt: at, ActiveSessionTerminated: true, ClientIDBanned: true}, nil
		}).Maybe()

	// Журнал действий организации (R2.7.1): действие участника с
	// площадкой и действие автоматики; организация теста — на тарифе Pro
	// (мок GetTenant), владелец — по роли из GetEffectiveScope. Отбор,
	// страницы, тариф Basic и чужие записи проверяют модульный тест
	// Gateway и интеграционные тесты модуля admin.
	activity := adminmocks.NewActivityLog(t)
	activity.EXPECT().QueryActivityLog(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req adminport.QueryActivityLogRequest) (adminport.QueryActivityLogResponse, error) {
			at := time.Now().UTC().Truncate(time.Second)
			return adminport.QueryActivityLogResponse{Entries: []adminport.ActivityLogEntry{
				{ID: uuid.New(), TenantID: req.TenantID, ActorType: adminport.ActivityActorUser, ActorID: uuid.NewString(),
					Action: adminport.ActivitySiteRoleGranted, TargetType: adminport.TargetMember, TargetID: uuid.NewString(),
					SiteID: uuid.New(), OccurredAt: at},
				{ID: uuid.New(), TenantID: req.TenantID, ActorType: adminport.ActivityActorSystem, ActorID: "monitoring",
					Action: adminport.ActivityAlertResolved, TargetType: adminport.TargetAlert, TargetID: uuid.NewString(),
					OccurredAt: at.Add(-time.Minute)},
			}, Page: adminport.PageResponse{NextCursor: "next"}}, nil
		}).Maybe()

	binder := tenantctx.NewBinder(tenants, clock.System{}, time.Minute, logger)
	mux := http.NewServeMux()
	httpin.Register(mux, httpin.NewServer(httpin.Deps{
		Telemetry: agg, Tenants: tenants, Devices: devices, Runtime: runtime, Monitoring: monitoring,
		Provisioning: provisioning, Notifications: notifications,
		Authz:    authz.NewEmbedded(roles, authz.Locators{Device: located, Site: sitesLocated}),
		Sessions: sessions, Confirmer: binder, Identity: identity, Activity: activity,
	}), pw, logger, httpin.Options{
		Auth:        session.Middleware(sessions, cookies, []string{base}, authn.Middleware(a, pw, authn.RealmClient), pw),
		Tenant:      binder.Middleware(pw),
		Idempotency: idem.New(idem.NewRedisStore(rdb), pw).Middleware(),
		Public:      public,
		Custom:      bff.Custom(),
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }() //nolint:errcheck // остановка — Close ниже
	t.Cleanup(func() { assert.NoError(t, srv.Close()) })

	// Слушатель консоли поддержки (R1.4.1): только маршруты консоли,
	// staff.Middleware с токеном сотрудника; порт организаций — тот же мок.
	// Перечень — одна страница из двух организаций со счётчиками.
	tenants.EXPECT().ListTenants(mock.Anything, mock.Anything).Return(tenantport.ListTenantsResponse{
		Result: tenantport.TenantPage{Tenants: []tenantport.TenantInfo{
			{TenantID: tenant, Name: "Школа", Plan: tenantport.PlanTrial, Status: tenantport.StatusTrial, CreatedAt: time.Now().UTC()},
			{TenantID: uuid.New(), Name: "Офис", Plan: tenantport.PlanPro, Status: tenantport.StatusBlockedAdmin, CreatedAt: time.Now().UTC()},
		}, NextCursor: "next"},
	}, nil).Maybe()
	tenants.EXPECT().GetUsageReport(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetUsageReportRequest) (tenantport.GetUsageReportResponse, error) {
			return tenantport.GetUsageReportResponse{Usage: tenantport.UsageReport{TenantID: req.TenantID,
				Devices: tenantport.Usage{Current: 2, Limit: 5}, Users: tenantport.Usage{Current: 1, Limit: 3}}}, nil
		}).Maybe()
	supportLn, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	supportAddr, ok := supportLn.Addr().(*net.TCPAddr)
	require.True(t, ok)
	supportPort := supportAddr.Port
	// Журнал операторов (R1.4.2): запись чтений — успех; журнал — начало
	// и завершение одной операции и чтение уровня платформы.
	audit := adminmocks.NewPlatformAdmin(t)
	audit.EXPECT().RecordAdminAction(mock.Anything, mock.Anything).
		Return(adminport.RecordAdminActionResponse{AuditID: uuid.New()}, nil).Maybe()
	corr, at := uuid.New(), time.Now().UTC().Truncate(time.Second)
	audit.EXPECT().QueryAdminLog(mock.Anything, mock.Anything).Return(adminport.QueryAdminLogResponse{
		Entries: []adminport.AdminLogEntry{
			{AuditID: uuid.New(), TenantID: tenant, TenantName: "Школа", Actor: adminport.Actor{
				Type: adminport.ActorPlatformOperator, ID: "op-1"}, Action: adminport.ActionTenantBlocked,
				TargetType: "organization", TargetID: tenant.String(), ReasonCode: adminport.ReasonTermsViolation,
				Phase: adminport.PhaseComplete, CorrelationID: corr, Outcome: adminport.OutcomeSucceeded, OccurredAt: at},
			{AuditID: uuid.New(), TenantID: tenant, TenantName: "Школа", Actor: adminport.Actor{
				Type: adminport.ActorPlatformOperator, ID: "op-1"}, Action: adminport.ActionTenantBlocked,
				TargetType: "organization", TargetID: tenant.String(), ReasonCode: adminport.ReasonTermsViolation,
				Phase: adminport.PhaseBegin, CorrelationID: corr, OccurredAt: at.Add(-time.Second)},
			{AuditID: uuid.New(), Actor: adminport.Actor{Type: adminport.ActorPlatformOperator, ID: "op-2"},
				Action: adminport.ActionClientDataViewed, TargetType: "audit_log", TargetID: "*",
				ReasonCode: adminport.ReasonSupportRequest, Phase: adminport.PhaseSingle,
				Outcome: adminport.OutcomeSucceeded, OccurredAt: at.Add(-time.Minute)},
		}, Page: adminport.PageResponse{NextCursor: "next"},
	}, nil).Maybe()
	// Блокировка и снятие (R1.4.3): организация пути блокируется и
	// снимается успешно; журнал — начало и завершение.
	audit.EXPECT().BeginAdminAction(mock.Anything, mock.Anything).
		Return(adminport.BeginAdminActionResponse{CorrelationID: uuid.New()}, nil).Maybe()
	audit.EXPECT().CompleteAdminAction(mock.Anything, mock.Anything).
		Return(adminport.CompleteAdminActionResponse{AuditID: uuid.New()}, nil).Maybe()
	tenants.EXPECT().BlockTenant(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.BlockTenantRequest) (tenantport.BlockTenantResponse, error) {
			return tenantport.BlockTenantResponse{Tenant: tenantport.TenantInfo{TenantID: req.TenantID, Name: "Школа",
				Plan: tenantport.PlanTrial, Status: tenantport.StatusBlockedAdmin, StatusReason: req.Reason,
				CreatedAt: time.Now().UTC()}}, nil
		}).Maybe()
	tenants.EXPECT().UnblockTenant(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.UnblockTenantRequest) (tenantport.UnblockTenantResponse, error) {
			return tenantport.UnblockTenantResponse{Tenant: tenantport.TenantInfo{TenantID: req.TenantID, Name: "Школа",
				Plan: tenantport.PlanTrial, Status: tenantport.StatusTrial, CreatedAt: time.Now().UTC()}}, nil
		}).Maybe()
	// Поиск устройства и перевыпуск кода (R1.4.4): любой серийный номер —
	// привязанное устройство организации теста с сертификатом и отказом;
	// перевыпуск — успех.
	devices.EXPECT().FindDeviceBySerial(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req deviceport.FindDeviceBySerialRequest) (deviceport.FindDeviceBySerialResponse, error) {
			now := time.Now().UTC().Truncate(time.Second)
			return deviceport.FindDeviceBySerialResponse{
				Device: deviceport.Device{DeviceID: uuid.New(), TenantID: tenant, SerialNumber: req.SerialNumber,
					Status: deviceport.DeviceStatusBound, BindingGeneration: 1},
				TenantName: "Школа",
				Certificate: &deviceport.CertificateStatus{CertificateSerialHex: "0a1b", State: "ACTIVE", IssuedAt: now,
					ExpiresAt: now.Add(90 * 24 * time.Hour)},
				RecentFailures: []deviceport.RecentFailure{{FailureClass: "SCHEMA_INVALID", OccurredAt: now, Count: 1}},
			}, nil
		}).Maybe()
	devices.EXPECT().ResetClaimCode(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req deviceport.ResetClaimCodeRequest) (deviceport.ResetClaimCodeResponse, error) {
			return deviceport.ResetClaimCodeResponse{DeviceID: req.DeviceID, NewClaimCode: "ABCDE-FGHJK"}, nil
		}).Maybe()
	runtime.EXPECT().GetDeviceStatus(mock.Anything, mock.Anything).Return(runtimeport.GetDeviceStatusResponse{}, nil).Maybe()
	// Принудительная перепривязка (R1.4.5): устройство — в целевой
	// организации, новый код.
	devices.EXPECT().ForceRebindDevice(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req deviceport.ForceRebindDeviceRequest) (deviceport.ForceRebindDeviceResponse, error) {
			return deviceport.ForceRebindDeviceResponse{Device: deviceport.Device{DeviceID: req.DeviceID, TenantID: req.ToTenantID,
				SerialNumber: "ALV-0001", Status: deviceport.DeviceStatusBound, BindingGeneration: 2,
				RequestedTelemetryIntervalSec: 30}, NewClaimCode: "ABCDE-FGHJK"}, nil
		}).Maybe()
	console := support.New(support.Deps{Tenants: tenants, Audit: audit, Devices: devices, Runtime: runtime, Logger: logger})
	supportMux := http.NewServeMux()
	httpin.Register(supportMux, httpin.NewServer(httpin.Deps{Support: console}), pw, logger,
		httpin.Options{
			Auth:        staff.Middleware(a, clock.System{}, pw),
			Idempotency: idem.New(idem.NewRedisStore(rdb), pw).Middleware(),
			Include:     httpin.IsSupport,
		})
	supportSrv := &http.Server{Handler: supportMux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = supportSrv.Serve(supportLn) }() //nolint:errcheck // остановка — Close ниже
	t.Cleanup(func() { assert.NoError(t, supportSrv.Close()) })

	token := idp.Token(t, uuid.New(), tenant)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	// Контейнер ждёт, а Schemathesis запускается в нём командой exec:
	// туннель к процессу теста (WithHostPortAccess) поднимается ПОСЛЕ
	// старта контейнера, и команда, запущенная при старте, получила бы
	// «connection refused».
	c, err := testcontainers.Run(ctx, SchemathesisImage,
		testcontainers.WithHostPortAccess(hostPort, supportPort),
		testcontainers.WithEntrypoint("sleep", "600"),
		testcontainers.WithFiles(
			testcontainers.ContainerFile{HostFilePath: filepath.Join(root, spec), ContainerFilePath: "/spec/alveola-api.yaml", FileMode: 0o644},
			testcontainers.ContainerFile{HostFilePath: filepath.Join(root, "test/contract/schemathesis.toml"), ContainerFilePath: "/spec/schemathesis.toml", FileMode: 0o644},
		),
	)
	if c != nil {
		t.Cleanup(func() { assert.NoError(t, testcontainers.TerminateContainer(c)) })
	}
	require.NoError(t, err)

	// Два прохода. Корректные по схеме запросы (positive) и неверные
	// (negative) — оба с проверкой status_code_conformance: каждый код
	// ответа обязан быть объявлен у операции. До R0.10.6 негативный проход
	// её не выполнял — у getLatestReadings и ещё 32 операций в контракте не
	// было ответа 400, которым Gateway отвечает на неразбираемый параметр
	// (BadRequest каталога контракта); с v1.3.17 он объявлен.
	//
	// В негативном проходе выключена и positive_data_acceptance
	// («допустимые данные принимаются»): Schemathesis отбрасывает
	// порождённый заголовок, который не может передать (недопустимые в
	// заголовке байты), и считает запрос без обязательного
	// Idempotency-Key допустимым по схеме; отказ 400 на такой запрос он
	// засчитывал бы как «отвергнут корректный запрос» — то у одной, то у
	// другой изменяющей операции в зависимости от порядка примеров
	// (acceptInvitation, removeContactChannel, R0.8.1). Приём допустимых
	// данных проверяет позитивный проход.
	passes := map[string][]string{
		"positive": {"--mode", "positive"},
		"negative": {"--mode", "negative", "--exclude-checks", "positive_data_acceptance"},
	}
	// Цели: клиентский API с токеном пользователя организации и консоль
	// поддержки (R1.4.1) с токеном сотрудника — каждая в двух проходах.
	supportBase := "http://" + testcontainers.HostInternal + ":" + strconv.Itoa(supportPort)
	targets := []struct {
		name, url, token string
		ops              []string
	}{
		{"client", base + httpin.BaseURL, token, operations},
		{"support", supportBase + httpin.BaseURL, idp.StaffToken(t, uuid.NewString()), supportOperations},
	}
	for _, target := range targets {
		for _, name := range []string{"positive", "negative"} {
			cmd := []string{
				"env", "ALVEOLA_CONTRACT_ORG_ID=" + tenant.String(),
				"schemathesis", "--no-color", "--config-file", "/spec/schemathesis.toml",
				"run", "/spec/alveola-api.yaml",
				"--url", target.url,
				"--header", "Authorization: Bearer " + target.token,
				"--max-examples", "50",
			}
			for _, op := range target.ops {
				cmd = append(cmd, "--include-operation-id", op)
			}
			cmd = append(cmd, passes[name]...)
			code, r, err := c.Exec(ctx, cmd, tcexec.Multiplexed())
			require.NoError(t, err)
			out, err := io.ReadAll(r)
			require.NoError(t, err)
			t.Logf("%s, проход %s:\n%s", target.name, name, strings.TrimSpace(string(out)))
			require.Equal(t, 0, code, "%s, проход %s: Schemathesis нашёл расхождения с контрактом (вывод выше)", target.name, name)
			assert.Contains(t, string(out), "Tested: "+strconv.Itoa(len(target.ops)), target.name+" "+name)
		}
	}
}
