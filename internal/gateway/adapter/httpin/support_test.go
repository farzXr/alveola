package httpin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/api"
	adminport "alveola/internal/admin/port"
	adminmocks "alveola/internal/admin/port/mocks"
	deviceport "alveola/internal/device/identity/port"
	devicemocks "alveola/internal/device/identity/port/mocks"
	runtimeport "alveola/internal/device/runtime/port"
	runtimemocks "alveola/internal/device/runtime/port/mocks"
	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/app/staff"
	"alveola/internal/gateway/app/support"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/testkit"
	aggregationport "alveola/internal/telemetry/aggregation/port"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

// supportEnv — слушатель консоли поддержки так, как его собирает
// cmd/alveola (newSupportServer): только маршруты консоли, staff.Middleware
// с настоящей проверкой токенов сотрудников, порты модулей — моки.
type supportEnv struct {
	srv     *httptest.Server
	idp     *testkit.OIDCProvider
	tenants *tenantmocks.Tenant
	// audit — журнал операторов модуля admin (R1.4.2).
	audit *adminmocks.PlatformAdmin
	// devices, runtime — реестр устройств и состояние связи (R1.4.4).
	devices *devicemocks.DeviceRegistry
	runtime *runtimemocks.DeviceRuntime
}

func newSupportEnv(t *testing.T) *supportEnv {
	t.Helper()
	idp := testkit.OIDC(t)
	a, err := authn.New(idp.Config())
	require.NoError(t, err)
	logger := slog.New(slog.DiscardHandler)
	pw := problem.New(logger)
	tenants := tenantmocks.NewTenant(t)
	audit := adminmocks.NewPlatformAdmin(t)
	devices := devicemocks.NewDeviceRegistry(t)
	runtime := runtimemocks.NewDeviceRuntime(t)
	console := support.New(support.Deps{Tenants: tenants, Audit: audit, Devices: devices, Runtime: runtime, Logger: logger})
	mux := http.NewServeMux()
	httpin.Register(mux, httpin.NewServer(httpin.Deps{Support: console}), pw, logger,
		httpin.Options{Auth: staff.Middleware(a, clock.System{}, pw, staff.WithRefusals(console.RecordRefusal)),
			Include: httpin.IsConsole})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &supportEnv{srv: srv, idp: idp, tenants: tenants, audit: audit, devices: devices, runtime: runtime}
}

// recorded — записи журнала операторов теста (RecordAdminAction).
func (e *supportEnv) recorded(t *testing.T) func() []adminport.RecordAdminActionRequest {
	t.Helper()
	var (
		mu  sync.Mutex
		got []adminport.RecordAdminActionRequest
	)
	e.audit.EXPECT().RecordAdminAction(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req adminport.RecordAdminActionRequest) (adminport.RecordAdminActionResponse, error) {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, req)
			return adminport.RecordAdminActionResponse{AuditID: uuid.New()}, nil
		}).Maybe()
	return func() []adminport.RecordAdminActionRequest {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

// staff — токен сотрудника поддержки sub со вторым фактором.
func (e *supportEnv) staff(t *testing.T, sub string) string {
	t.Helper()
	return e.idp.StaffToken(t, sub)
}

func (e *supportEnv) do(t *testing.T, method, path, token, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, e.srv.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", uuid.NewString())
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	out, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, out
}

// US-701 (Gateway): сотрудник со вторым фактором видит перечень
// организаций со статусом, тарифом и счётчиками; оператор передаётся
// модулю (обязателен для аудита), отбор статусов и запрос — из параметров,
// счётчики — из отчёта об использовании каждой организации.
func TestSupportListOrganizations_US701(t *testing.T) {
	t.Parallel()
	e := newSupportEnv(t)
	operator := uuid.NewString()
	school, office := uuid.New(), uuid.New()
	created := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	e.tenants.EXPECT().ListTenants(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.ListTenantsRequest) (tenantport.ListTenantsResponse, error) {
			assert.Equal(t, operator, req.SupportOperatorID, "оператор — из токена сотрудника")
			assert.Equal(t, []tenantport.Status{tenantport.StatusTrial, tenantport.StatusBlockedAdmin}, req.Statuses)
			assert.Equal(t, "школа", req.Query)
			assert.Equal(t, int32(2), req.Limit)
			return tenantport.ListTenantsResponse{Result: tenantport.TenantPage{Tenants: []tenantport.TenantInfo{
				{TenantID: school, Name: "Школа № 42", Plan: tenantport.PlanTrial, Status: tenantport.StatusTrial, CreatedAt: created},
				{TenantID: office, Name: "Школа искусств", Plan: tenantport.PlanPro, Status: tenantport.StatusBlockedAdmin, CreatedAt: created},
			}, NextCursor: office.String()}}, nil
		})
	e.tenants.EXPECT().GetUsageReport(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetUsageReportRequest) (tenantport.GetUsageReportResponse, error) {
			u := tenantport.UsageReport{TenantID: req.TenantID,
				Devices: tenantport.Usage{Current: 3, Limit: 5}, Users: tenantport.Usage{Current: 2, Limit: 3}}
			if req.TenantID == office {
				u.Devices = tenantport.Usage{Current: 12, Limit: 15, Overridden: true}
			}
			return tenantport.GetUsageReportResponse{Usage: u}, nil
		}).Times(2)

	records := e.recorded(t)
	status, body := e.do(t, http.MethodGet, "/api/v1/support/organizations?status=trial&status=blockedAdmin&query=+школа+&limit=2",
		e.staff(t, operator), "")
	require.Equal(t, http.StatusOK, status, string(body))
	var list api.SupportOrganizationList
	require.NoError(t, json.Unmarshal(body, &list))
	require.Len(t, list.Items, 2)
	assert.Equal(t, school.String(), list.Items[0].Id)
	assert.Equal(t, "Школа № 42", list.Items[0].Name)
	assert.Equal(t, api.SupportOrganizationPlanTrial, list.Items[0].Plan)
	assert.Equal(t, api.TenantStatusTrial, list.Items[0].Status)
	assert.Equal(t, 3, *list.Items[0].DeviceCount)
	assert.Equal(t, 2, *list.Items[0].UserCount)
	assert.False(t, *list.Items[0].LimitsOverridden)
	assert.Equal(t, api.TenantStatusBlockedAdmin, list.Items[1].Status)
	assert.Equal(t, 12, *list.Items[1].DeviceCount)
	assert.True(t, *list.Items[1].LimitsOverridden, "согласованное расширение отличимо от нарушения")
	require.NotNil(t, list.NextCursor)
	assert.Equal(t, office.String(), *list.NextCursor)
	assert.NotContains(t, string(body), "email", "в ответе нет полей участников")

	// US-706 (R1.4.2): чтение каждой показанной организации записано —
	// сотрудник, объект, основание.
	got := records()
	require.Len(t, got, 2)
	orgs := map[uuid.UUID]bool{}
	for _, r := range got {
		orgs[r.TenantID] = true
		assert.Equal(t, adminport.Actor{Type: adminport.ActorPlatformOperator, ID: operator}, r.Actor)
		assert.Equal(t, adminport.ActionClientDataViewed, r.Action)
		assert.Equal(t, support.TargetOrganization, r.TargetType)
		assert.Equal(t, r.TenantID.String(), r.TargetID)
		assert.Equal(t, adminport.ReasonSupportRequest, r.ReasonCode)
		assert.Equal(t, adminport.OutcomeSucceeded, r.Outcome)
	}
	assert.Equal(t, map[uuid.UUID]bool{school: true, office: true}, orgs)
}

// Чтение без свидетельства не выдаётся: отказ записи в журнал — отказ
// перечня (503 при недоступном журнале), данных в ответе нет.
func TestSupportListOrganizations_AuditFailureHidesData(t *testing.T) {
	t.Parallel()
	e := newSupportEnv(t)
	org := uuid.New()
	e.tenants.EXPECT().ListTenants(mock.Anything, mock.Anything).Return(tenantport.ListTenantsResponse{
		Result: tenantport.TenantPage{Tenants: []tenantport.TenantInfo{{TenantID: org, Name: "Тайная школа"}}},
	}, nil)
	e.tenants.EXPECT().GetUsageReport(mock.Anything, mock.Anything).Return(tenantport.GetUsageReportResponse{}, nil)
	e.audit.EXPECT().RecordAdminAction(mock.Anything, mock.Anything).
		Return(adminport.RecordAdminActionResponse{}, apperr.Wrap(apperr.Unavailable, errors.New("журнал недоступен")))
	status, body := e.do(t, http.MethodGet, "/api/v1/support/organizations", e.staff(t, uuid.NewString()), "")
	assert.Equal(t, http.StatusServiceUnavailable, status)
	assert.NotContains(t, string(body), "Тайная школа")
}

// Журнал аудита (FR-35): отбор передаётся модулю admin, записи — в типе
// контракта (фаза, исход, связь начала и завершения, название
// организации); само чтение журнала записано как действие уровня
// платформы с организацией отбора в target_id. Неверный orgId — 400.
func TestSupportListAuditLog(t *testing.T) {
	t.Parallel()
	e := newSupportEnv(t)
	operator, org, corr := uuid.NewString(), uuid.New(), uuid.New()
	from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	at := time.Date(2026, 10, 2, 9, 30, 0, 0, time.UTC)
	e.audit.EXPECT().QueryAdminLog(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req adminport.QueryAdminLogRequest) (adminport.QueryAdminLogResponse, error) {
			assert.Equal(t, org, req.TenantID)
			assert.Equal(t, "op-9", req.ActorID)
			assert.Equal(t, from, req.Range.From)
			assert.True(t, req.Range.To.IsZero())
			assert.Equal(t, int32(10), req.Page.Limit)
			return adminport.QueryAdminLogResponse{Entries: []adminport.AdminLogEntry{
				{AuditID: uuid.New(), TenantID: org, TenantName: "Школа № 42", Actor: adminport.Actor{
					Type: adminport.ActorPlatformOperator, ID: "op-9"}, Action: adminport.ActionTenantBlocked,
					TargetType: support.TargetOrganization, TargetID: org.String(), ReasonCode: adminport.ReasonTermsViolation,
					Phase: adminport.PhaseBegin, CorrelationID: corr, OccurredAt: at},
				{AuditID: uuid.New(), Actor: adminport.Actor{Type: adminport.ActorPlatformOperator, ID: "op-9"},
					Action: adminport.ActionClientDataViewed, TargetType: support.TargetAuditLog, TargetID: "*",
					ReasonCode: adminport.ReasonSupportRequest, Phase: adminport.PhaseSingle,
					Outcome: adminport.OutcomeSucceeded, OccurredAt: at},
			}, Page: adminport.PageResponse{NextCursor: "c2"}}, nil
		})
	records := e.recorded(t)
	status, body := e.do(t, http.MethodGet, "/api/v1/support/audit-log?orgId="+org.String()+
		"&operatorId=op-9&from=2026-10-01T00:00:00Z&limit=10", e.staff(t, operator), "")
	require.Equal(t, http.StatusOK, status, string(body))
	var page api.AuditLogPage
	require.NoError(t, json.Unmarshal(body, &page))
	require.Len(t, page.Items, 2)
	begin := page.Items[0]
	assert.Equal(t, "TENANT_BLOCKED", begin.Action)
	assert.Equal(t, api.AuditLogEntryActorTypePlatformOperator, begin.ActorType)
	assert.Equal(t, "Школа № 42", *begin.OrgName)
	assert.Equal(t, org.String(), *begin.OrgId)
	assert.Equal(t, api.AuditLogEntryPhaseBegin, *begin.Phase)
	assert.Nil(t, begin.Outcome, "у записи начала исхода нет")
	assert.Equal(t, corr.String(), *begin.CorrelationId)
	assert.Equal(t, at, begin.OccurredAt)
	platform := page.Items[1]
	assert.Nil(t, platform.OrgId)
	assert.Nil(t, platform.OrgName)
	assert.Equal(t, api.AuditLogEntryOutcomeSucceeded, *platform.Outcome)
	assert.Equal(t, "c2", *page.NextCursor)

	got := records()
	require.Len(t, got, 1, "чтение журнала — тоже запись")
	assert.Equal(t, uuid.Nil, got[0].TenantID)
	assert.Equal(t, support.TargetAuditLog, got[0].TargetType)
	assert.Equal(t, org.String(), got[0].TargetID)
	assert.Equal(t, operator, got[0].Actor.ID)

	status, _ = e.do(t, http.MethodGet, "/api/v1/support/audit-log?orgId=школа", e.staff(t, operator), "")
	assert.Equal(t, http.StatusBadRequest, status)
	status, _ = e.do(t, http.MethodGet, "/api/v1/support/audit-log?to=", e.staff(t, operator), "")
	assert.Equal(t, http.StatusBadRequest, status, "пустая строка — не момент времени")
}

// Перечень недоступен без второго фактора (401 с требованием
// подтверждения), без роли (403) и с токеном области клиентов (401);
// порт при этом не вызывается. Неизвестный статус — 400.
func TestSupportListOrganizations_Refusals(t *testing.T) {
	t.Parallel()
	e := newSupportEnv(t)
	e.recorded(t) // отказы сотрудников записываются (TestSupport_RefusalsAreRecorded)
	now := time.Now()
	noMFA := e.idp.Sign(t, map[string]any{
		"iss": e.idp.Issuer(testkit.OIDCPlatformRealm), "sub": uuid.NewString(), "aud": testkit.OIDCPlatformID,
		"exp": now.Add(5 * time.Minute).Unix(), "auth_time": now.Unix(), "acr": "1",
		"realm_access": map[string]any{"roles": []string{authn.PlatformSupport}},
	})
	noRole := e.idp.Sign(t, map[string]any{
		"iss": e.idp.Issuer(testkit.OIDCPlatformRealm), "sub": uuid.NewString(), "aud": testkit.OIDCPlatformID,
		"exp": now.Add(5 * time.Minute).Unix(), "auth_time": now.Unix(), "acr": authn.ACRMFA,
	})
	for name, token := range map[string]string{
		"без токена": "", "без второго фактора": noMFA, "область клиентов": e.idp.Token(t, uuid.New(), uuid.New()),
	} {
		status, _ := e.do(t, http.MethodGet, "/api/v1/support/organizations", token, "")
		assert.Equal(t, http.StatusUnauthorized, status, name)
	}
	status, _ := e.do(t, http.MethodGet, "/api/v1/support/organizations", noRole, "")
	assert.Equal(t, http.StatusForbidden, status, "без роли platform:support")
	status, body := e.do(t, http.MethodGet, "/api/v1/support/organizations?status=frozen", e.staff(t, uuid.NewString()), "")
	assert.Equal(t, http.StatusBadRequest, status, string(body))
}

// Отклонённые попытки сотрудников записываются (R1.4.2; 10j/02): без
// второго фактора — MFA_REQUIRED, без роли — PERMISSION_DENIED, с
// действием операции и объектом из пути; запрос без токена и с токеном
// области клиентов не записывается — субъект неизвестен.
func TestSupport_RefusalsAreRecorded(t *testing.T) {
	t.Parallel()
	e := newSupportEnv(t)
	records := e.recorded(t)
	now := time.Now()
	staffNoMFA, staffNoRole := uuid.NewString(), uuid.NewString()
	noMFA := e.idp.Sign(t, map[string]any{
		"iss": e.idp.Issuer(testkit.OIDCPlatformRealm), "sub": staffNoMFA, "aud": testkit.OIDCPlatformID,
		"exp": now.Add(5 * time.Minute).Unix(), "auth_time": now.Unix(), "acr": "1",
		"realm_access": map[string]any{"roles": []string{authn.PlatformSupport}},
	})
	noRole := e.idp.Sign(t, map[string]any{
		"iss": e.idp.Issuer(testkit.OIDCPlatformRealm), "sub": staffNoRole, "aud": testkit.OIDCPlatformID,
		"exp": now.Add(5 * time.Minute).Unix(), "auth_time": now.Unix(), "acr": authn.ACRMFA,
	})
	org := uuid.NewString()
	status, _ := e.do(t, http.MethodPost, "/api/v1/support/organizations/"+org+"/block", noMFA, `{"reason":"нарушение условий"}`)
	require.Equal(t, http.StatusUnauthorized, status)
	status, _ = e.do(t, http.MethodGet, "/api/v1/support/organizations", noRole, "")
	require.Equal(t, http.StatusForbidden, status)
	status, _ = e.do(t, http.MethodGet, "/api/v1/support/organizations", "", "")
	require.Equal(t, http.StatusUnauthorized, status)
	status, _ = e.do(t, http.MethodGet, "/api/v1/support/organizations", e.idp.Token(t, uuid.New(), uuid.New()), "")
	require.Equal(t, http.StatusUnauthorized, status)

	got := records()
	require.Len(t, got, 2, "записаны только попытки сотрудников с проверенным токеном")
	byActor := map[string]adminport.RecordAdminActionRequest{}
	for _, r := range got {
		byActor[r.Actor.ID] = r
		assert.Equal(t, adminport.OutcomeFailed, r.Outcome)
		assert.Equal(t, uuid.Nil, r.TenantID, "отказ — запись уровня платформы")
	}
	assert.Equal(t, adminport.ActionTenantBlocked, byActor[staffNoMFA].Action)
	assert.Equal(t, adminport.ReasonMFARequired, byActor[staffNoMFA].ReasonCode)
	assert.Equal(t, support.TargetOrganization, byActor[staffNoMFA].TargetType)
	assert.Equal(t, org, byActor[staffNoMFA].TargetID)
	assert.Equal(t, adminport.ActionClientDataViewed, byActor[staffNoRole].Action)
	assert.Equal(t, adminport.ReasonPermissionDenied, byActor[staffNoRole].ReasonCode)
}

// Сервер без консоли (клиентский слушатель собирает Server без
// Deps.Support): операция консоли — 404, даже если маршрут оказался
// зарегистрирован.
func TestSupportListOrganizations_NoConsole(t *testing.T) {
	t.Parallel()
	idp := testkit.OIDC(t)
	a, err := authn.New(idp.Config())
	require.NoError(t, err)
	logger := slog.New(slog.DiscardHandler)
	pw := problem.New(logger)
	mux := http.NewServeMux()
	httpin.Register(mux, httpin.NewServer(httpin.Deps{}), pw, logger, httpin.Options{Auth: staff.Middleware(a, clock.System{}, pw)})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	e := &supportEnv{srv: srv, idp: idp}
	status, _ := e.do(t, http.MethodGet, "/api/v1/support/organizations", e.staff(t, uuid.NewString()), "")
	assert.Equal(t, http.StatusNotFound, status)
}

// IsConsole: слушатель консоли регистрирует операции /support/** и вход
// BFF, клиентский API — нет.
func TestIsConsole(t *testing.T) {
	t.Parallel()
	for pattern, want := range map[string]bool{
		"GET /api/v1/support/organizations":     true,
		"POST /api/v1/support/devices/{id}/x":   true,
		"GET /api/v1/auth/login":                true,
		"GET /api/v1/auth/callback":             true,
		"POST /api/v1/auth/logout":              true,
		"GET /api/v1/me":                        false,
		"POST /api/v1/auth/password-reset":      false,
		"GET /api/v1/organizations/{orgId}/x":   false,
		"GET /api/v1/devices/firmware/update":   false,
		"POST /api/v1/organizations":            false,
		"GET /api/v1/support-is-not-a-prefix/x": false,
	} {
		assert.Equal(t, want, httpin.IsConsole(pattern), pattern)
	}
}

// US-703 (Gateway): блокировка — журнал до действия (начало с состоянием
// до и введённым основанием), блокировка модулем организаций с
// оператором и основанием, завершение с исходом; ответ — организация со
// статусом blockedAdmin.
func TestSupportBlockOrganization_AuditFirst(t *testing.T) {
	t.Parallel()
	e := newSupportEnv(t)
	operator, org, corr := uuid.NewString(), uuid.New(), uuid.New()
	var order []string
	e.tenants.EXPECT().GetTenant(mock.Anything, tenantport.GetTenantRequest{TenantID: org}).Return(tenantport.GetTenantResponse{
		Tenant: tenantport.TenantInfo{TenantID: org, Name: "Школа", Plan: tenantport.PlanBasic, Status: tenantport.StatusActive},
	}, nil)
	e.audit.EXPECT().BeginAdminAction(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req adminport.BeginAdminActionRequest) (adminport.BeginAdminActionResponse, error) {
			order = append(order, "begin")
			assert.Equal(t, org, req.TenantID)
			assert.Equal(t, adminport.ActionTenantBlocked, req.Action)
			assert.Equal(t, adminport.ReasonTermsViolation, req.ReasonCode)
			assert.Equal(t, operator, req.Actor.ID)
			assert.JSONEq(t, `{"status":"ACTIVE"}`, string(req.BeforeState))
			assert.Equal(t, "массовая рассылка спама", req.ReasonDetail)
			return adminport.BeginAdminActionResponse{CorrelationID: corr}, nil
		})
	e.tenants.EXPECT().BlockTenant(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.BlockTenantRequest) (tenantport.BlockTenantResponse, error) {
			order = append(order, "block")
			assert.Equal(t, tenantport.BlockTenantRequest{TenantID: org, Reason: "массовая рассылка спама", SupportOperatorID: operator}, req)
			return tenantport.BlockTenantResponse{Tenant: tenantport.TenantInfo{TenantID: org, Name: "Школа", Plan: tenantport.PlanBasic,
				Status: tenantport.StatusBlockedAdmin, StatusReason: req.Reason}}, nil
		})
	e.audit.EXPECT().CompleteAdminAction(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req adminport.CompleteAdminActionRequest) (adminport.CompleteAdminActionResponse, error) {
			order = append(order, "complete")
			assert.Equal(t, corr, req.CorrelationID)
			assert.Equal(t, adminport.OutcomeSucceeded, req.Outcome)
			assert.JSONEq(t, `{"status":"BLOCKED_ADMIN","statusReason":"массовая рассылка спама"}`, string(req.AfterState))
			return adminport.CompleteAdminActionResponse{AuditID: uuid.New()}, nil
		})
	e.tenants.EXPECT().GetUsageReport(mock.Anything, mock.Anything).Return(tenantport.GetUsageReportResponse{}, nil)

	status, body := e.do(t, http.MethodPost, "/api/v1/support/organizations/"+org.String()+"/block", e.staff(t, operator),
		`{"reason":"массовая рассылка спама"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	var o api.SupportOrganization
	require.NoError(t, json.Unmarshal(body, &o))
	assert.Equal(t, api.TenantStatusBlockedAdmin, o.Status)
	assert.Equal(t, []string{"begin", "block", "complete"}, order, "журнал — до действия")
}

// Предел устройств расширения FR-45 равен пределу ответа текущих показаний:
// организация крупнее него видела бы на дашборде молча обрезанный перечень
// (R0.6.7). Само расширение появится в R3.3.1, поэтому значение в пределах
// нормы пока даёт 404 нереализованной операции, а не отказ проверки.
func TestSupportSetLimitOverride_DeviceLimitCap(t *testing.T) {
	t.Parallel()
	e := newSupportEnv(t)
	token := e.staff(t, uuid.NewString())
	path := "/api/v1/support/organizations/" + uuid.NewString() + "/limit-override"
	body := func(limit int) string {
		return fmt.Sprintf(`{"reason":"договор с клиентом","deviceLimit":%d}`, limit)
	}

	status, out := e.do(t, http.MethodPut, path, token, body(aggregationport.MaxLatestDevices+1))
	assert.Equal(t, http.StatusUnprocessableEntity, status, string(out))
	assert.Contains(t, string(out), "/deviceLimit")

	status, out = e.do(t, http.MethodPut, path, token, body(aggregationport.MaxLatestDevices))
	assert.Equal(t, http.StatusNotFound, status, string(out))
	status, out = e.do(t, http.MethodPut, path, token, `{"reason":"договор с клиентом"}`)
	assert.Equal(t, http.StatusNotFound, status, string(out))
}

// Снятие блокировки с не заблокированной администратором организации —
// 409 (приостановка за неоплату этим вызовом не снимается), в журнале —
// завершение с исходом FAILED; основание короче 10 символов или с
// пробельными краями — 422 без обращения к модулям; неизвестная
// организация — 404 без записи.
func TestSupportUnblockOrganization_Refusals(t *testing.T) {
	t.Parallel()
	e := newSupportEnv(t)
	operator, org, missing, corr := uuid.NewString(), uuid.New(), uuid.New(), uuid.New()
	e.tenants.EXPECT().GetTenant(mock.Anything, tenantport.GetTenantRequest{TenantID: org}).Return(tenantport.GetTenantResponse{
		Tenant: tenantport.TenantInfo{TenantID: org, Status: tenantport.StatusSuspendedNonpayment},
	}, nil)
	e.tenants.EXPECT().GetTenant(mock.Anything, tenantport.GetTenantRequest{TenantID: missing}).
		Return(tenantport.GetTenantResponse{}, apperr.Wrap(apperr.NotFound, errors.New("нет")))
	e.audit.EXPECT().BeginAdminAction(mock.Anything, mock.Anything).Return(adminport.BeginAdminActionResponse{CorrelationID: corr}, nil).Once()
	e.tenants.EXPECT().UnblockTenant(mock.Anything, mock.Anything).Return(tenantport.UnblockTenantResponse{},
		apperr.Explained(apperr.Conflict, errors.New("не заблокирована"), "Организация не заблокирована администратором."))
	e.audit.EXPECT().CompleteAdminAction(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req adminport.CompleteAdminActionRequest) (adminport.CompleteAdminActionResponse, error) {
			assert.Equal(t, adminport.OutcomeFailed, req.Outcome)
			assert.NotEmpty(t, req.FailureReason)
			assert.Empty(t, req.AfterState)
			return adminport.CompleteAdminActionResponse{}, nil
		}).Once()

	token := e.staff(t, operator)
	status, body := e.do(t, http.MethodPost, "/api/v1/support/organizations/"+org.String()+"/unblock", token,
		`{"reason":"оплата поступила"}`)
	assert.Equal(t, http.StatusConflict, status, string(body))
	// Основание короче 10 символов и основание с пробельными краями (схема
	// SupportReason: края не обрезаются, а отвергаются) — 422 /reason.
	for _, reason := range []string{`коротко`, `123456789\n`, ` оплата поступила`, `оплата поступила\t`} {
		status, body = e.do(t, http.MethodPost, "/api/v1/support/organizations/"+org.String()+"/unblock", token, `{"reason":"`+reason+`"}`)
		assert.Equal(t, http.StatusUnprocessableEntity, status, reason)
		assert.Contains(t, string(body), "/reason")
	}
	status, _ = e.do(t, http.MethodPost, "/api/v1/support/organizations/"+missing.String()+"/block", token,
		`{"reason":"нарушение условий"}`)
	assert.Equal(t, http.StatusNotFound, status)
}

// US-704 (Gateway): поиск по серийному номеру — представление контракта
// (состояние, организация, сертификат — PENDING_SUPERSEDE как rotating,
// блокировка попыток, отказы по классам, последний признак живости);
// кода привязки и помещения в ответе нет; показ записан в журнал в
// организации устройства.
func TestSupportFindDevice_US704(t *testing.T) {
	t.Parallel()
	e := newSupportEnv(t)
	operator, org, device := uuid.NewString(), uuid.New(), uuid.New()
	seen := time.Date(2026, 10, 6, 8, 59, 0, 0, time.UTC)
	locked := time.Date(2026, 10, 6, 9, 10, 0, 0, time.UTC)
	e.devices.EXPECT().FindDeviceBySerial(mock.Anything, deviceport.FindDeviceBySerialRequest{SerialNumber: "ALV-0042",
		SupportOperator: operator}).Return(deviceport.FindDeviceBySerialResponse{
		Device: deviceport.Device{DeviceID: device, TenantID: org, SerialNumber: "ALV-0042", Status: deviceport.DeviceStatusBound,
			BindingGeneration: 3},
		TenantName:       "Школа № 42",
		Certificate:      &deviceport.CertificateStatus{CertificateSerialHex: "0a1b", State: "PENDING_SUPERSEDE"},
		ClaimLockedUntil: locked,
		RecentFailures:   []deviceport.RecentFailure{{FailureClass: "SCHEMA_INVALID", OccurredAt: seen, Count: 4}},
	}, nil)
	e.runtime.EXPECT().GetDeviceStatus(mock.Anything, runtimeport.GetDeviceStatusRequest{TenantID: org, DeviceID: device}).
		Return(runtimeport.GetDeviceStatusResponse{Connectivity: runtimeport.DeviceConnectivity{LastSeenAt: seen}}, nil)
	records := e.recorded(t)

	status, body := e.do(t, http.MethodGet, "/api/v1/support/devices?serialNumber=ALV-0042", e.staff(t, operator), "")
	require.Equal(t, http.StatusOK, status, string(body))
	var v api.SupportDeviceView
	require.NoError(t, json.Unmarshal(body, &v))
	assert.Equal(t, device, v.DeviceId)
	assert.Equal(t, api.SupportDeviceViewStatusBound, v.Status)
	assert.Equal(t, "Школа № 42", *v.OrganizationName)
	assert.Equal(t, api.SupportDeviceViewCertificateStatusRotating, *v.Certificate.Status)
	assert.Equal(t, locked, *v.ClaimLockedUntil)
	assert.Equal(t, seen, *v.LastSeenAt)
	require.Len(t, *v.RecentFailures, 1)
	assert.Equal(t, 4, *(*v.RecentFailures)[0].Count)
	assert.NotContains(t, string(body), "claimCode")
	assert.NotContains(t, string(body), "room")

	got := records()
	require.Len(t, got, 1)
	assert.Equal(t, org, got[0].TenantID)
	assert.Equal(t, support.TargetDevice, got[0].TargetType)
	assert.Equal(t, device.String(), got[0].TargetID)
	assert.Equal(t, adminport.ActionClientDataViewed, got[0].Action)
}

// Перевыпуск кода: с orgId — запись журнала в организации обратившегося
// с основанием (шифротекстом её ключа) и снятие её блокировки попыток;
// без orgId — запись уровня платформы без основания; код — в ответе и
// только в нём; основание короче 10 символов — 422.
func TestSupportResetClaimCode(t *testing.T) {
	t.Parallel()
	e := newSupportEnv(t)
	operator, device, org := uuid.NewString(), uuid.New(), uuid.New()
	var begins []adminport.BeginAdminActionRequest
	e.audit.EXPECT().BeginAdminAction(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req adminport.BeginAdminActionRequest) (adminport.BeginAdminActionResponse, error) {
			begins = append(begins, req)
			return adminport.BeginAdminActionResponse{CorrelationID: uuid.New()}, nil
		})
	e.audit.EXPECT().CompleteAdminAction(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req adminport.CompleteAdminActionRequest) (adminport.CompleteAdminActionResponse, error) {
			assert.Equal(t, adminport.OutcomeSucceeded, req.Outcome)
			assert.NotContains(t, string(req.AfterState)+req.FailureReason, "ABCDE")
			return adminport.CompleteAdminActionResponse{}, nil
		})
	e.devices.EXPECT().ResetClaimCode(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req deviceport.ResetClaimCodeRequest) (deviceport.ResetClaimCodeResponse, error) {
			assert.Equal(t, operator, req.SupportOperator)
			return deviceport.ResetClaimCodeResponse{DeviceID: req.DeviceID, NewClaimCode: "ABCDE-FGHJK"}, nil
		})
	token := e.staff(t, operator)
	path := "/api/v1/support/devices/" + device.String() + "/reset-claim-code"

	status, body := e.do(t, http.MethodPost, path, token, `{"reason":"код стёрся на корпусе","orgId":"`+org.String()+`"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), `"claimCode":"ABCDE-FGHJK"`)
	status, _ = e.do(t, http.MethodPost, path, token, `{"reason":"код стёрся на корпусе"}`)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, begins, 2)
	assert.Equal(t, org, begins[0].TenantID)
	assert.Equal(t, "код стёрся на корпусе", begins[0].ReasonDetail)
	assert.Equal(t, adminport.ActionClaimCodeReset, begins[0].Action)
	assert.Equal(t, uuid.Nil, begins[1].TenantID)
	assert.Empty(t, begins[1].ReasonDetail, "у записи уровня платформы основания нет — шифровать нечем")

	status, _ = e.do(t, http.MethodPost, path, token, `{"reason":"коротко"}`)
	assert.Equal(t, http.StatusUnprocessableEntity, status)
}

// US-702 (Gateway): перепривязка — журнал до действия в организации,
// откуда уходит устройство (DEVICE_FORCE_REBOUND, OWNERSHIP_TRANSFER,
// основание шифротекстом), перепривязка с ожидаемой организацией из
// тела, завершение с организацией после; ответ — устройство, новый код и
// признак отзыва сертификата. Неверная ожидаемая организация — 404 и
// завершение FAILED.
func TestSupportForceRebind_US702(t *testing.T) {
	t.Parallel()
	e := newSupportEnv(t)
	operator, device, from, to, other := uuid.NewString(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	var order []string
	e.audit.EXPECT().BeginAdminAction(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req adminport.BeginAdminActionRequest) (adminport.BeginAdminActionResponse, error) {
			order = append(order, "begin")
			assert.Equal(t, adminport.ActionDeviceForceRebound, req.Action)
			assert.Equal(t, adminport.ReasonOwnershipTransfer, req.ReasonCode)
			assert.Equal(t, device.String(), req.TargetID)
			assert.Equal(t, "смена юрлица клиента", req.ReasonDetail)
			return adminport.BeginAdminActionResponse{CorrelationID: uuid.New()}, nil
		})
	e.devices.EXPECT().ForceRebindDevice(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req deviceport.ForceRebindDeviceRequest) (deviceport.ForceRebindDeviceResponse, error) {
			order = append(order, "rebind")
			assert.Equal(t, operator, req.SupportOperator)
			if req.FromTenantID != from {
				return deviceport.ForceRebindDeviceResponse{}, apperr.Wrap(apperr.NotFound, errors.New("не в ожидаемой организации"))
			}
			return deviceport.ForceRebindDeviceResponse{Device: deviceport.Device{DeviceID: device, TenantID: to,
				SerialNumber: "ALV-702", Status: deviceport.DeviceStatusBound, BindingGeneration: 4,
				RequestedTelemetryIntervalSec: 30}, NewClaimCode: "ABCDE-FGHJK"}, nil
		})
	var outcomes []adminport.CompleteAdminActionRequest
	e.audit.EXPECT().CompleteAdminAction(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req adminport.CompleteAdminActionRequest) (adminport.CompleteAdminActionResponse, error) {
			order = append(order, "complete")
			outcomes = append(outcomes, req)
			return adminport.CompleteAdminActionResponse{}, nil
		})
	token := e.staff(t, operator)
	path := "/api/v1/support/devices/" + device.String() + "/force-rebind"

	status, body := e.do(t, http.MethodPost, path, token,
		`{"expectedOrgId":"`+from.String()+`","newOrgId":"`+to.String()+`","reason":"смена юрлица клиента"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	var res api.SupportForceRebindResult
	require.NoError(t, json.Unmarshal(body, &res))
	assert.Equal(t, "ABCDE-FGHJK", res.ClaimCode)
	assert.True(t, res.CertificateRevoked)
	assert.Equal(t, int64(4), res.Device.BindingGeneration)
	assert.Equal(t, []string{"begin", "rebind", "complete"}, order)
	require.Len(t, outcomes, 1)
	assert.Equal(t, adminport.OutcomeSucceeded, outcomes[0].Outcome)
	assert.JSONEq(t, `{"organizationId":"`+to.String()+`","bindingGeneration":4}`, string(outcomes[0].AfterState))

	status, _ = e.do(t, http.MethodPost, path, token,
		`{"expectedOrgId":"`+other.String()+`","newOrgId":"`+to.String()+`","reason":"смена юрлица клиента"}`)
	assert.Equal(t, http.StatusNotFound, status)
	require.Len(t, outcomes, 2)
	assert.Equal(t, adminport.OutcomeFailed, outcomes[1].Outcome)
}
