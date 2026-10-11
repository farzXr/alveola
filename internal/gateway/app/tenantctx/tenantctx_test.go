package tenantctx_test

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/app/tenantctx"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/clock"
	tenantport "alveola/internal/tenant/port"
	"alveola/internal/tenant/port/mocks"
)

type env struct {
	tenants *mocks.Tenant
	clock   *clock.Fake
	binder  *tenantctx.Binder
	mux     *http.ServeMux
	got     *tenantctx.Context
}

// newEnv — маршрут с {orgId} за Middleware; обработчик запоминает
// контекст организации.
func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{tenants: mocks.NewTenant(t), clock: clock.NewFake(time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC))}
	e.binder = tenantctx.NewBinder(e.tenants, e.clock, time.Minute, slog.New(slog.DiscardHandler))
	pw := problem.New(slog.New(slog.DiscardHandler))
	handler := e.binder.Middleware(pw)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := tenantctx.FromContext(r.Context())
		if ok {
			e.got = &c
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	e.mux = http.NewServeMux()
	e.mux.Handle("GET /api/v1/organizations/{orgId}/devices", handler)
	e.mux.Handle("POST /api/v1/organizations/{orgId}/devices", handler)
	e.mux.Handle("POST /api/v1/organizations/{orgId}/data-requests", handler)
	e.mux.Handle("GET /api/v1/me", handler)
	return e
}

func (e *env) do(t *testing.T, method, path string, p *authn.Principal) int {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, http.NoBody)
	if p != nil {
		r = r.WithContext(authn.WithPrincipal(r.Context(), *p))
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, r)
	return rec.Code
}

func (e *env) tenant(id uuid.UUID, status tenantport.Status) {
	e.tenants.EXPECT().GetTenant(mock.Anything, tenantport.GetTenantRequest{TenantID: id}).Return(tenantport.GetTenantResponse{
		Tenant: tenantport.TenantInfo{TenantID: id, Name: "Школа", Plan: tenantport.PlanTrial, Status: status},
	}, nil).Once()
}

// Своя организация: контекст с состоянием и тарифом; маршрут без {orgId}
// проходит без обращения к модулю tenant.
func TestMiddleware_OwnOrganization(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, user := uuid.New(), uuid.New()
	p := &authn.Principal{Realm: authn.RealmClient, TenantID: tenant, UserID: user}
	e.tenant(tenant, tenantport.StatusTrial)
	assert.Equal(t, http.StatusNoContent, e.do(t, http.MethodGet, "/api/v1/organizations/"+tenant.String()+"/devices", p))
	require.NotNil(t, e.got)
	assert.Equal(t, tenantctx.Context{TenantID: tenant, UserID: user, Status: tenantport.StatusTrial, Plan: tenantport.PlanTrial}, *e.got)

	e.got = nil
	assert.Equal(t, http.StatusNoContent, e.do(t, http.MethodGet, "/api/v1/me", p))
	assert.Nil(t, e.got, "без {orgId} контекста организации нет")
}

// Чужая, неразбираемая организация и субъект без организации — 404 без
// обращения к модулю tenant (FR-51).
func TestMiddleware_ForeignOrganizationIsNotFound(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant := uuid.New()
	p := &authn.Principal{Realm: authn.RealmClient, TenantID: tenant, UserID: uuid.New()}
	for _, org := range []string{uuid.NewString(), "не-uuid"} {
		assert.Equal(t, http.StatusNotFound, e.do(t, http.MethodGet, "/api/v1/organizations/"+org+"/devices", p), org)
	}
	noTenant := &authn.Principal{Realm: authn.RealmClient, UserID: uuid.New()}
	assert.Equal(t, http.StatusNotFound, e.do(t, http.MethodGet, "/api/v1/organizations/"+uuid.Nil.String()+"/devices", noTenant))
	assert.Equal(t, http.StatusUnauthorized, e.do(t, http.MethodGet, "/api/v1/organizations/"+tenant.String()+"/devices", nil))
}

// Состояние кэшируется на срок кэша; Invalidate сбрасывает его сразу.
func TestMiddleware_StatusCache(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant := uuid.New()
	p := &authn.Principal{Realm: authn.RealmClient, TenantID: tenant, UserID: uuid.New()}
	path := "/api/v1/organizations/" + tenant.String() + "/devices"
	e.tenant(tenant, tenantport.StatusActive)
	assert.Equal(t, http.StatusNoContent, e.do(t, http.MethodPost, path, p))
	assert.Equal(t, http.StatusNoContent, e.do(t, http.MethodPost, path, p), "из кэша: порт вызван один раз")

	e.clock.Advance(time.Minute)
	e.tenant(tenant, tenantport.StatusBlockedAdmin)
	assert.Equal(t, http.StatusForbidden, e.do(t, http.MethodPost, path, p), "после срока кэша — новое состояние")

	e.binder.Invalidate(tenant)
	e.tenant(tenant, tenantport.StatusActive)
	assert.Equal(t, http.StatusNoContent, e.do(t, http.MethodPost, path, p), "после Invalidate — сразу")
}

// Недоступный модуль tenant — 503, а не обслуживание без проверки
// состояния и не отказ в доступе.
func TestMiddleware_TenantsUnavailable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant := uuid.New()
	e.tenants.EXPECT().GetTenant(mock.Anything, mock.Anything).Return(tenantport.GetTenantResponse{}, errors.New("pg down")).Once()
	p := &authn.Principal{Realm: authn.RealmClient, TenantID: tenant, UserID: uuid.New()}
	assert.Equal(t, http.StatusServiceUnavailable, e.do(t, http.MethodGet, "/api/v1/organizations/"+tenant.String()+"/devices", p))
}

// Поведение по состояниям (10a/05, statusCheckRule).
func TestCheckStatus(t *testing.T) {
	t.Parallel()
	const devices = "POST /api/v1/organizations/{orgId}/devices"
	const export = "POST /api/v1/organizations/{orgId}/data-requests"
	// Состояние заявки и ссылка на архив (R1.5.2).
	const exportList = "GET /api/v1/organizations/{orgId}/data-requests"
	const exportOne = "GET /api/v1/organizations/{orgId}/data-requests/{requestId}"
	cases := []struct {
		status  tenantport.Status
		method  string
		pattern string
		want    apperr.Kind // Internal — разрешено
	}{
		{tenantport.StatusPendingVerification, http.MethodPost, devices, apperr.Internal},
		{tenantport.StatusTrial, http.MethodPost, devices, apperr.Internal},
		{tenantport.StatusActive, http.MethodDelete, devices, apperr.Internal},
		{tenantport.StatusPendingPayment, http.MethodPost, devices, apperr.Internal},
		{tenantport.StatusSuspendedNonpayment, http.MethodGet, devices, apperr.Internal},
		{tenantport.StatusSuspendedNonpayment, http.MethodPost, devices, apperr.TenantSuspended},
		{tenantport.StatusPendingDeletion, http.MethodPatch, devices, apperr.TenantSuspended},
		{tenantport.StatusBlockedAdmin, http.MethodGet, devices, apperr.TenantBlocked},
		{tenantport.StatusBlockedAdmin, http.MethodPost, export, apperr.Internal},
		{tenantport.StatusBlockedAdmin, http.MethodGet, exportList, apperr.Internal},
		{tenantport.StatusBlockedAdmin, http.MethodGet, exportOne, apperr.Internal},
		// Организация, отменившая подписку или приостановленная, выгружает
		// данные (R1.5.2).
		{tenantport.StatusPendingDeletion, http.MethodPost, export, apperr.Internal},
		{tenantport.StatusSuspendedNonpayment, http.MethodPost, export, apperr.Internal},
		{tenantport.Status("UNKNOWN"), http.MethodGet, devices, apperr.TenantBlocked},
	}
	for _, tc := range cases {
		err := tenantctx.CheckStatus(tc.status, tc.method, tc.pattern)
		if tc.want == apperr.Internal {
			assert.NoError(t, err, "%s %s", tc.status, tc.method)
			continue
		}
		assert.True(t, apperr.Is(err, tc.want), "%s %s: %v", tc.status, tc.method, err)
	}
}

// Адрес владельца подтверждён (email_verified в токене), организация ждёт
// подтверждения — переход в TRIAL до проверки состояния (FR-5, R0.4.3).
// Без подтверждения адреса и для чужого субъекта перехода нет.
func TestMiddleware_ConfirmsOwnerEmail(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, owner := uuid.New(), uuid.New()
	path := "/api/v1/organizations/" + tenant.String() + "/devices"
	e.tenant(tenant, tenantport.StatusPendingVerification)
	unverified := &authn.Principal{Realm: authn.RealmClient, TenantID: tenant, UserID: owner}
	assert.Equal(t, http.StatusNoContent, e.do(t, http.MethodGet, path, unverified))
	assert.Equal(t, tenantport.StatusPendingVerification, e.got.Status, "адрес не подтверждён — ждём")

	e.tenants.EXPECT().ConfirmOwnerEmail(mock.Anything, tenantport.ConfirmOwnerEmailRequest{TenantID: tenant, UserID: owner}).
		Return(tenantport.ConfirmOwnerEmailResponse{Confirmed: true, Tenant: tenantport.TenantInfo{
			TenantID: tenant, Plan: tenantport.PlanTrial, Status: tenantport.StatusTrial,
		}}, nil).Once()
	verified := &authn.Principal{Realm: authn.RealmClient, TenantID: tenant, UserID: owner, EmailVerified: true}
	assert.Equal(t, http.StatusNoContent, e.do(t, http.MethodGet, path, verified))
	assert.Equal(t, tenantport.StatusTrial, e.got.Status)
	assert.Equal(t, http.StatusNoContent, e.do(t, http.MethodGet, path, verified), "состояние TRIAL — из кэша, повторного подтверждения нет")
}

func TestRequire(t *testing.T) {
	t.Parallel()
	_, err := tenantctx.Require(t.Context())
	assert.True(t, apperr.Is(err, apperr.NotFound))
	c := tenantctx.Context{TenantID: uuid.New()}
	got, err := tenantctx.Require(tenantctx.WithContext(t.Context(), c))
	require.NoError(t, err)
	assert.Equal(t, c, got)
}
