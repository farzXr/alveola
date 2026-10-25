package httpin_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	adminmocks "alveola/internal/admin/port/mocks"
	devicemocks "alveola/internal/device/identity/port/mocks"
	provisioningmocks "alveola/internal/device/provisioning/port/mocks"
	runtimeport "alveola/internal/device/runtime/port"
	runtimemocks "alveola/internal/device/runtime/port/mocks"
	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/app/tenantctx"
	identitymocks "alveola/internal/identity/port/mocks"
	monitoringmocks "alveola/internal/monitoring/port/mocks"
	notificationport "alveola/internal/notification/port"
	notificationmocks "alveola/internal/notification/port/mocks"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/authz"
	authzmocks "alveola/internal/platform/authz/mocks"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/testkit"
	"alveola/internal/telemetry/aggregation/port"
	"alveola/internal/telemetry/aggregation/port/mocks"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

type env struct {
	srv     *httptest.Server
	idp     *testkit.OIDCProvider
	port    *mocks.TelemetryAggregation
	tenants *tenantmocks.Tenant
	roles   *authzmocks.RoleSource
	// devices, located — порт реестра устройств и источник
	// принадлежности устройств решений о доступе (R0.5.2).
	devices *devicemocks.DeviceRegistry
	located *authzmocks.ResourceLocator
	// runtime — порт Device Runtime (R0.5.5).
	runtime *runtimemocks.DeviceRuntime
	// rules — порт Monitoring & Rules: правила и тревоги (R0.7).
	rules *monitoringmocks.MonitoringRules
	// notifications — порт Notifications: контактные каналы (R0.8.1).
	notifications *notificationmocks.Notifications
	// provisioning — порт Device Provisioning: отзыв сертификатов
	// организацией (R1.6.2).
	provisioning *provisioningmocks.DeviceProvisioning
	// identity — порт Identity & Access: федерация SSO (R1.8.3).
	identity *identitymocks.Identity
	// activity — журнал действий организации модуля admin (R2.7.1).
	activity *adminmocks.ActivityLog
}

// newEnv — маршруты Gateway на собственном mux с настоящей проверкой
// токенов (authn), контекстом организации (tenantctx) и решениями о
// доступе (authz.Embedded); порты текущих показаний, организаций и
// источник ролей — моки. Любая организация — на пробном периоде, любой
// пользователь — её владелец, если тест не задал иначе.
func newEnv(t *testing.T) *env {
	t.Helper()
	return newEnvPlan(t, tenantport.PlanTrial)
}

// newEnvPlan — newEnv с тарифом организации plan (журнал действий,
// R2.7.1, доступен только на Pro и Enterprise).
func newEnvPlan(t *testing.T, plan tenantport.Plan) *env {
	t.Helper()
	return newEnvWith(t, func(d *envDeps) { d.plan = plan })
}

// envDeps — параметры окружения теста Gateway.
type envDeps struct {
	plan tenantport.Plan
	// pushProviders — подключённые провайдеры push (R2.7.3).
	pushProviders []notificationport.PushProvider
}

// newEnvWith — newEnv с параметрами opts.
func newEnvWith(t *testing.T, opts ...func(*envDeps)) *env {
	t.Helper()
	d := envDeps{plan: tenantport.PlanTrial}
	for _, o := range opts {
		o(&d)
	}
	plan := d.plan
	idp := testkit.OIDC(t)
	a, err := authn.New(idp.Config())
	require.NoError(t, err)
	logger := slog.New(slog.DiscardHandler)
	pw := problem.New(logger)
	agg := mocks.NewTelemetryAggregation(t)
	tenants := tenantmocks.NewTenant(t)
	tenants.EXPECT().GetTenant(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetTenantRequest) (tenantport.GetTenantResponse, error) {
			return tenantport.GetTenantResponse{Tenant: tenantport.TenantInfo{
				TenantID: req.TenantID, Name: "Школа № 42", Plan: plan, Status: tenantport.StatusTrial,
			}}, nil
		}).Maybe()
	tenants.EXPECT().GetEffectiveScope(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetEffectiveScopeRequest) (tenantport.GetEffectiveScopeResponse, error) {
			return tenantport.GetEffectiveScopeResponse{Scope: tenantport.EffectiveScope{
				TenantID: req.TenantID, UserID: req.UserID, OrgRole: tenantport.RoleOwner, OrgWide: true,
			}}, nil
		}).Maybe()
	roles := authzmocks.NewRoleSource(t)
	devices := devicemocks.NewDeviceRegistry(t)
	located := authzmocks.NewResourceLocator(t)
	runtime := runtimemocks.NewDeviceRuntime(t)
	rules := monitoringmocks.NewMonitoringRules(t)
	notifications := notificationmocks.NewNotifications(t)
	provisioning := provisioningmocks.NewDeviceProvisioning(t)
	identity := identitymocks.NewIdentity(t)
	activity := adminmocks.NewActivityLog(t)
	binder := tenantctx.NewBinder(tenants, clock.System{}, time.Minute, logger)
	mux := http.NewServeMux()
	httpin.Register(mux, httpin.NewServer(httpin.Deps{
		Telemetry: agg, Tenants: tenants, Devices: devices, Runtime: runtime, Monitoring: rules,
		Provisioning:  provisioning,
		Notifications: notifications, Authz: authz.NewEmbedded(roles, authz.Locators{Device: located, Site: located}),
		Confirmer: binder, Identity: identity, Activity: activity, PushProviders: d.pushProviders,
	}), pw, logger, httpin.Options{
		Auth:   authn.Middleware(a, pw, authn.RealmClient),
		Tenant: binder.Middleware(pw),
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &env{srv: srv, idp: idp, port: agg, tenants: tenants, roles: roles, devices: devices, located: located,
		runtime: runtime, rules: rules, notifications: notifications, provisioning: provisioning, identity: identity,
		activity: activity}
}

// owner — пользователь — владелец любой организации.
func (e *env) owner() {
	e.roles.EXPECT().Roles(mock.Anything, mock.Anything, mock.Anything).Return(authz.Roles{Org: authz.OrgOwner}, nil).Maybe()
}

func (e *env) get(t *testing.T, path, token string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.srv.URL+path, nil)
	require.NoError(t, err)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, body
}

// US-905 (Gateway): последние показания организации из токена в форме
// LatestReadingList — значения, индекс, категория индекса, признак
// устаревания и число открытых тревог (от порта Telemetry Aggregation),
// состояние подключения (одним вызовом Device Runtime; устройство без
// сведений — unknown); организация — из субъекта, перечень устройств — из
// запроса.
func TestGetLatestReadings_OK(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user, d1, d2 := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	site := uuid.New()
	e.port.EXPECT().GetLatestReadings(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req port.GetLatestReadingsRequest) (port.GetLatestReadingsResponse, error) {
			assert.Equal(t, tenant, req.TenantID, "организация — из токена")
			assert.Equal(t, []uuid.UUID{d1, d2}, req.DeviceIDs)
			assert.Equal(t, port.SiteFilter{}, req.SiteFilter, "без фильтра — все площадки")
			return port.GetLatestReadingsResponse{Items: []port.LatestReading{
				{DeviceID: d1, Stale: true, ActiveAlertCount: 2, Point: port.RawPoint{ObservedAt: at, CO2PPM: 1200,
					TemperatureC: 22.5, HumidityPct: 41, AQI: 125, AQIDominantMetric: port.MetricCO2PPM, AQIFormulaVersion: 2}},
				{DeviceID: d2, SiteID: site, Room: "Класс 101", Point: port.RawPoint{ObservedAt: at, CO2PPM: 500,
					AQI: 0, AQIDominantMetric: port.MetricUnknown, AQIFormulaVersion: 2}},
			}}, nil
		}).Once()
	e.runtime.EXPECT().BatchGetDeviceStatus(mock.Anything, runtimeport.BatchGetDeviceStatusRequest{TenantID: tenant,
		DeviceIDs: []uuid.UUID{d1, d2}}).Return(runtimeport.BatchGetDeviceStatusResponse{Items: []runtimeport.DeviceConnectivity{
		{DeviceID: d1, TenantID: tenant, State: runtimeport.StateOffline, Reason: runtimeport.ReasonHeartbeatTimeout,
			LastSeenAt: at},
	}}, nil).Once()

	status, h, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/telemetry/latest?deviceIds="+
		d1.String()+","+d2.String(), e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Equal(t, "application/json", h.Get("Content-Type"))
	var got struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal(body, &got))
	require.Len(t, got.Items, 2)
	first, second := got.Items[0], got.Items[1]
	assert.Equal(t, d1.String(), first["deviceId"])
	assert.Equal(t, "2026-10-03T09:00:00Z", first["observedAt"])
	assert.InDelta(t, 1200, first["co2Ppm"], 0)
	assert.InDelta(t, 22.5, first["temperatureC"], 0)
	assert.InDelta(t, 125, first["aqi"], 0)
	assert.Equal(t, "unhealthyForSensitive", first["aqiCategory"], "125 — [100, 150)")
	assert.Equal(t, "co2Ppm", first["aqiDominantMetric"])
	assert.InDelta(t, 2, first["aqiFormulaVersion"], 0)
	assert.Equal(t, true, first["stale"])
	assert.InDelta(t, 2, first["activeAlertCount"], 0)
	assert.Equal(t, map[string]any{"deviceId": d1.String(), "status": "offline", "reason": "heartbeatTimeout",
		"lastSeenAt": "2026-10-03T09:00:00Z"}, first["connectivity"])
	assert.NotContains(t, first, "siteId", "нераспределённое устройство")
	assert.Equal(t, site.String(), second["siteId"])
	assert.Equal(t, "Класс 101", second["room"])
	assert.Equal(t, "good", second["aqiCategory"])
	assert.Equal(t, false, second["stale"])
	assert.InDelta(t, 0, second["activeAlertCount"], 0)
	assert.NotContains(t, second, "aqiDominantMetric", "UNKNOWN не передаётся")
	assert.Equal(t, map[string]any{"deviceId": d2.String(), "status": "unknown", "siteId": site.String()},
		second["connectivity"], "Device Runtime не знает устройство — unknown")
}

// Фильтр площадок передаётся порту (siteIds, includeUnassigned);
// пустой ответ — без вызова Device Runtime.
func TestGetLatestReadings_SiteFilter(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user, site := uuid.New(), uuid.New(), uuid.New()
	e.port.EXPECT().GetLatestReadings(mock.Anything, port.GetLatestReadingsRequest{TenantID: tenant,
		SiteFilter: port.SiteFilter{SiteIDs: []uuid.UUID{site}, IncludeUnassigned: true}}).
		Return(port.GetLatestReadingsResponse{}, nil).Once()
	status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/telemetry/latest?siteIds="+site.String()+
		"&includeUnassigned=true", e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"items":[]}`, string(body))
}

// Категории индекса — шкала 06, раздел 5.3: нижняя граница входит в
// диапазон.
func TestAQICategory(t *testing.T) {
	t.Parallel()
	for aqi, want := range map[int32]string{0: "good", 49: "good", 50: "acceptable", 99: "acceptable",
		100: "unhealthyForSensitive", 150: "unhealthy", 199: "unhealthy", 200: "veryUnhealthy", 299: "veryUnhealthy",
		300: "hazardous", 500: "hazardous"} {
		assert.Equal(t, want, string(httpin.AQICategory(aqi)), "%d", aqi)
	}
}

// Чужая организация, несуществующая организация и неразбираемый
// идентификатор неразличимы: одинаковое тело 404 (FR-51), порт не
// вызывается.
func TestGetLatestReadings_ForeignOrgIsNotFound(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	token := e.idp.Token(t, uuid.New(), uuid.New())
	var bodies [][]byte
	for _, org := range []string{uuid.NewString(), uuid.NewString(), "не-uuid"} {
		status, h, body := e.get(t, "/api/v1/organizations/"+org+"/telemetry/latest", token)
		assert.Equal(t, http.StatusNotFound, status)
		assert.Equal(t, "application/problem+json", h.Get("Content-Type"))
		bodies = append(bodies, body)
	}
	assert.JSONEq(t, string(bodies[0]), string(bodies[1]))
	assert.JSONEq(t, string(bodies[0]), string(bodies[2]))
	assert.Contains(t, string(bodies[0]), `"type":"https://api.alveola.ru/problems/not-found"`)
}

// Без токена — 401 с WWW-Authenticate, и раньше разбора параметров:
// неверный параметр без токена тоже даёт 401, а не 422.
func TestGetLatestReadings_Unauthenticated(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	org := uuid.NewString()
	for _, path := range []string{
		"/api/v1/organizations/" + org + "/telemetry/latest",
		"/api/v1/organizations/" + org + "/telemetry/latest?deviceIds=не-uuid",
	} {
		status, h, _ := e.get(t, path, "")
		assert.Equal(t, http.StatusUnauthorized, status, path)
		assert.Equal(t, "Bearer", h.Get("WWW-Authenticate"))
	}
	expired := e.idp.Sign(t, map[string]any{
		"iss": e.idp.Issuer(testkit.OIDCClientRealm), "sub": uuid.NewString(), "aud": testkit.OIDCClientID,
		"exp": time.Now().Add(-time.Hour).Unix(), "tenant_id": org,
	})
	status, _, _ := e.get(t, "/api/v1/organizations/"+org+"/telemetry/latest", expired)
	assert.Equal(t, http.StatusUnauthorized, status, "просроченный токен")
}

// Неразбираемый параметр с токеном — 400 bad-request (ответ BadRequest
// контракта: «неверный тип значения»); пустой массив — «фильтра нет».
func TestGetLatestReadings_Params(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant := uuid.New()
	token := e.idp.Token(t, uuid.New(), tenant)
	base := "/api/v1/organizations/" + tenant.String() + "/telemetry/latest"
	status, _, body := e.get(t, base+"?deviceIds=не-uuid", token)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Contains(t, string(body), `"type":"https://api.alveola.ru/problems/bad-request"`)

	e.port.EXPECT().GetLatestReadings(mock.Anything, port.GetLatestReadingsRequest{TenantID: tenant}).
		Return(port.GetLatestReadingsResponse{}, nil).Once()
	status, _, body = e.get(t, base+"?deviceIds=&siteIds=", token)
	assert.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"items":[]}`, string(body))
}

// Право organization.view проверяется по роли участника на каждый
// запрос (authz.Require, R0.4.3): пользователь с токеном своей
// организации, но не её участник (исключён — R0.4.8), получает 404, а не
// данные; порт показаний не вызывается.
func TestGetLatestReadings_NotMemberIsNotFound(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, user := uuid.New(), uuid.New()
	e.roles.EXPECT().Roles(mock.Anything, tenant, user).Return(authz.Roles{}, nil).Once()
	status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/telemetry/latest", e.idp.Token(t, user, tenant))
	assert.Equal(t, http.StatusNotFound, status, string(body))
}

// Нереализованная операция — 404 not-found в формате RFC 9457
// (00-conventions.md, раздел 14), а не паника встроенного интерфейса.
func TestUnimplementedOperation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant := uuid.New()
	status, h, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/invoices", e.idp.Token(t, uuid.New(), tenant))
	assert.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, "application/problem+json", h.Get("Content-Type"))
	assert.Contains(t, string(body), "not-found")
}
