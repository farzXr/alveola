package httpin_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/api"
	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/app/staff"
	"alveola/internal/gateway/app/support"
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
}

func newSupportEnv(t *testing.T) *supportEnv {
	t.Helper()
	idp := testkit.OIDC(t)
	a, err := authn.New(idp.Config())
	require.NoError(t, err)
	logger := slog.New(slog.DiscardHandler)
	pw := problem.New(logger)
	tenants := tenantmocks.NewTenant(t)
	mux := http.NewServeMux()
	httpin.Register(mux, httpin.NewServer(httpin.Deps{Support: support.New(support.Deps{Tenants: tenants})}), pw, logger,
		httpin.Options{Auth: staff.Middleware(a, clock.System{}, pw), Include: httpin.IsConsole})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &supportEnv{srv: srv, idp: idp, tenants: tenants}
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
}

// Перечень недоступен без второго фактора (401 с требованием
// подтверждения), без роли (403) и с токеном области клиентов (401);
// порт при этом не вызывается. Неизвестный статус — 400.
func TestSupportListOrganizations_Refusals(t *testing.T) {
	t.Parallel()
	e := newSupportEnv(t)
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
