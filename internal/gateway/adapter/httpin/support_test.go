package httpin_test

import (
	"context"
	"encoding/json"
	"errors"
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
	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/app/staff"
	"alveola/internal/gateway/app/support"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/testkit"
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
	console := support.New(support.Deps{Tenants: tenants, Audit: audit, Logger: logger})
	mux := http.NewServeMux()
	httpin.Register(mux, httpin.NewServer(httpin.Deps{Support: console}), pw, logger,
		httpin.Options{Auth: staff.Middleware(a, clock.System{}, pw, staff.WithRefusals(console.RecordRefusal)),
			Include: httpin.IsConsole})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &supportEnv{srv: srv, idp: idp, tenants: tenants, audit: audit}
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
