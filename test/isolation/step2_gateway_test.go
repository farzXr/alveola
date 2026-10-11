//go:build isolation

package isolation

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
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	devicerepo "alveola/internal/device/identity/adapter/repo"
	deviceapp "alveola/internal/device/identity/app"
	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/gateway/app/tenantctx"
	monitoringrepo "alveola/internal/monitoring/adapter/repo"
	monitoringapp "alveola/internal/monitoring/app"
	"alveola/internal/monitoring/app/alertquery"
	"alveola/internal/monitoring/app/alerts"
	"alveola/internal/monitoring/app/rules"
	notificationcache "alveola/internal/notification/adapter/cache"
	notificationrepo "alveola/internal/notification/adapter/repo"
	notificationapp "alveola/internal/notification/app"
	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/app/deliverylog"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/authz"
	authzmocks "alveola/internal/platform/authz/mocks"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/ratelimit"
	"alveola/internal/platform/testkit"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

// gateway — клиентский API поверх настоящих модулей и базы с фикстурой
// двух организаций: правила и тревоги — Monitoring & Rules над схемой
// rules, принадлежность устройств решениям о доступе — реестр устройств
// над devices.devices, контактные каналы — Notifications над схемой
// notifications с ключами организаций фикстуры (R0.8.1). Моки — только
// состояние организации (tenantctx), перечень участников (владелец
// фикстуры) и роль: любой пользователь — владелец организации своего
// токена.
type gateway struct {
	*env
	srv *httptest.Server
	idp *testkit.OIDCProvider
}

func newGateway(t *testing.T) *gateway {
	t.Helper()
	e := newEnv(t, 8)
	idp := testkit.OIDC(t)
	a, err := authn.New(idp.Config())
	require.NoError(t, err)
	logger := slog.New(slog.DiscardHandler)
	pw := problem.New(logger)
	tenants := tenantmocks.NewTenant(t)
	tenants.EXPECT().GetTenant(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetTenantRequest) (tenantport.GetTenantResponse, error) {
			return tenantport.GetTenantResponse{Tenant: tenantport.TenantInfo{TenantID: req.TenantID,
				Plan: tenantport.PlanTrial, Status: tenantport.StatusTrial}}, nil
		}).Maybe()
	tenants.EXPECT().GetPlanLimits(mock.Anything, mock.Anything).
		Return(tenantport.GetPlanLimitsResponse{RulesPerDeviceLimit: 3}, nil).Maybe()
	tenants.EXPECT().ListMembers(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.ListMembersRequest) (tenantport.ListMembersResponse, error) {
			for _, tn := range []testkit.Tenant{e.tenants.A, e.tenants.B} {
				if tn.ID == req.TenantID {
					return tenantport.ListMembersResponse{Members: []tenantport.MembershipInfo{{TenantID: tn.ID,
						UserID: tn.UserIDs[0], Email: strings.ToLower(tn.Name) + "-owner@example.test",
						Role: tenantport.RoleOwner, Status: tenantport.MemberStatusActive}}}, nil
				}
			}
			return tenantport.ListMembersResponse{}, nil
		}).Maybe()
	roles := authzmocks.NewRoleSource(t)
	roles.EXPECT().Roles(mock.Anything, mock.Anything, mock.Anything).Return(authz.Roles{Org: authz.OrgOwner}, nil).Maybe()
	devices := deviceapp.New(e.pool, devicerepo.NewDeviceRepo(), nil)
	repo := monitoringrepo.New()
	events, err := inproc.OutboxPublisher(outbox.Table("rules"), clock.System{})
	require.NoError(t, err)
	lifecycle := alerts.New(alerts.Deps{Pool: e.pool, Rules: repo, States: repo, Alerts: repo, Events: events,
		Clock: clock.System{}})
	monitoring := monitoringapp.New(rules.New(e.pool, repo, devices, tenants, lifecycle, clock.System{}),
		alertquery.New(e.pool, repo), lifecycle)
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, pgkeys.New(e.pool))
	require.NoError(t, err)
	mac, err := crypto.NewMAC(testkit.TestHMACKey)
	require.NoError(t, err)
	notifications := notificationapp.New(channels.New(channels.Deps{Pool: e.pool, Repo: notificationrepo.NewChannels(),
		Keys: keys, MAC: mac, Codes: notificationcache.NewCodes(rdb), Attempts: ratelimit.New(rdb, clock.System{}),
		Members: tenants, Clock: clock.System{}}), deliverylog.New(e.pool, notificationrepo.New()))
	binder := tenantctx.NewBinder(tenants, clock.System{}, time.Minute, logger)
	mux := http.NewServeMux()
	httpin.Register(mux, httpin.NewServer(httpin.Deps{
		Tenants: tenants, Devices: devices, Monitoring: monitoring, Notifications: notifications,
		Authz: authz.NewEmbedded(roles, authz.Locators{Device: devices.Locator()}), Confirmer: binder,
	}), pw, logger, httpin.Options{Auth: authn.Middleware(a, pw, authn.RealmClient), Tenant: binder.Middleware(pw)})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &gateway{env: e, srv: srv, idp: idp}
}

// call — запрос пользователя организации A к её же маршруту.
func (g *gateway) call(t *testing.T, method, path, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, g.srv.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+g.idp.Token(t, g.tenants.A.UserIDs[0], g.tenants.A.ID))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", uuid.NewString())
	req.Header.Set("If-Match", `"any"`)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	out, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, out
}

// problemFields — поля тела ответа об ошибке, по которым сравниваются
// «чужой» и «несуществующий» (10-test-strategy.md, TC-FR10-01: type,
// title, status, detail; traceId и instance различаются у любых двух
// запросов).
func problemFields(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var p map[string]any
	require.NoError(t, json.Unmarshal(body, &p), string(body))
	delete(p, "traceId")
	delete(p, "instance")
	return p
}

// Шаг 2 (10-test-strategy.md, раздел 5): пользователь tenant-A пытается
// прочитать, изменить и удалить правило tenant-B (R0.7.1) и создать
// правило на устройстве tenant-B. Шаг 3–4: каждая попытка — 404, тело
// совпадает с ответом для заведомо несуществующего идентификатора, и
// строки tenant-B не изменились. Собственное правило tenant-A
// читается — проверка не вырождена в «всё отвечает 404».
func TestStep2_ForeignRulesAreIndistinguishable(t *testing.T) {
	t.Parallel()
	g := newGateway(t)
	orgA := "/api/v1/organizations/" + g.tenants.A.ID.String()
	foreign, missing := g.tenants.B.RuleIDs[0].String(), uuid.NewString()

	status, body := g.call(t, http.MethodGet, orgA+"/rules/"+g.tenants.A.RuleIDs[0].String(), "")
	require.Equal(t, http.StatusOK, status, "своё правило: %s", body)

	for _, op := range []struct{ method, body string }{
		{http.MethodGet, ""},
		{http.MethodPatch, `{"value":5000}`},
		{http.MethodDelete, ""},
	} {
		fs, fbody := g.call(t, op.method, orgA+"/rules/"+foreign, op.body)
		ms, mbody := g.call(t, op.method, orgA+"/rules/"+missing, op.body)
		require.Equal(t, http.StatusNotFound, fs, "%s чужого правила: %s", op.method, fbody)
		require.Equal(t, http.StatusNotFound, ms, "%s несуществующего правила: %s", op.method, mbody)
		assert.Equal(t, problemFields(t, mbody), problemFields(t, fbody), "%s: чужое неотличимо от несуществующего", op.method)
	}

	createOn := func(device string) (int, []byte) {
		return g.call(t, http.MethodPost, orgA+"/rules",
			`{"scope":"device","deviceId":"`+device+`","metric":"co2Ppm","operator":"gt","value":1000}`)
	}
	fs, fbody := createOn(g.tenants.B.DeviceIDs[0].String())
	ms, mbody := createOn(uuid.NewString())
	require.Equal(t, http.StatusNotFound, fs, string(fbody))
	require.Equal(t, http.StatusNotFound, ms, string(mbody))
	assert.Equal(t, problemFields(t, mbody), problemFields(t, fbody), "правило на устройстве tenant-B")

	var value float64
	var deleted bool
	require.NoError(t, g.admin.QueryRow(t.Context(),
		`SELECT value, deleted_at IS NOT NULL FROM rules.rules WHERE rule_id = $1`, g.tenants.B.RuleIDs[0]).Scan(&value, &deleted))
	assert.InDelta(t, 1000, value, 0, "правило tenant-B не изменено")
	assert.False(t, deleted, "правило tenant-B не удалено")
	var n int
	require.NoError(t, g.admin.QueryRow(t.Context(),
		`SELECT count(*) FROM rules.rules WHERE device_id = $1`, g.tenants.B.DeviceIDs[0]).Scan(&n))
	assert.Equal(t, 1, n, "на устройстве tenant-B правило не создано")
}

// Шаг 2 для тревог (R0.7.2, R0.7.5): тревога tenant-B не читается и не
// подтверждается пользователем tenant-A (404, как несуществующая) и не
// попадает в его журнал; своя тревога читается и в журнале есть.
func TestStep2_ForeignAlertsAreIndistinguishable(t *testing.T) {
	t.Parallel()
	g := newGateway(t)
	orgA := "/api/v1/organizations/" + g.tenants.A.ID.String()

	status, body := g.call(t, http.MethodGet, orgA+"/alerts/"+g.tenants.A.AlertIDs[0].String(), "")
	require.Equal(t, http.StatusOK, status, "своя тревога: %s", body)

	fs, fbody := g.call(t, http.MethodGet, orgA+"/alerts/"+g.tenants.B.AlertIDs[0].String(), "")
	ms, mbody := g.call(t, http.MethodGet, orgA+"/alerts/"+uuid.NewString(), "")
	require.Equal(t, http.StatusNotFound, fs, string(fbody))
	require.Equal(t, http.StatusNotFound, ms, string(mbody))
	assert.Equal(t, problemFields(t, mbody), problemFields(t, fbody), "чужая тревога неотличима от несуществующей")

	// «Подтвердить его тревогу» (R0.7.5): тот же 404, тревога tenant-B
	// остаётся неподтверждённой.
	fs, fbody = g.call(t, http.MethodPost, orgA+"/alerts/"+g.tenants.B.AlertIDs[0].String()+"/ack", "")
	ms, mbody = g.call(t, http.MethodPost, orgA+"/alerts/"+uuid.NewString()+"/ack", "")
	require.Equal(t, http.StatusNotFound, fs, string(fbody))
	require.Equal(t, http.StatusNotFound, ms, string(mbody))
	assert.Equal(t, problemFields(t, mbody), problemFields(t, fbody), "подтверждение чужой тревоги")
	var state string
	require.NoError(t, g.admin.QueryRow(t.Context(),
		`SELECT state FROM rules.alerts WHERE alert_id = $1`, g.tenants.B.AlertIDs[0]).Scan(&state))
	assert.Equal(t, "FIRING", state, "тревога tenant-B не подтверждена")

	status, body = g.call(t, http.MethodGet, orgA+"/alerts", "")
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), g.tenants.A.AlertIDs[0].String())
	assert.NotContains(t, string(body), g.tenants.B.AlertIDs[0].String(), "журнал — только своей организации")
}

// Шаг 2 для контактных каналов (R0.8.1): канал пользователя tenant-B не
// подтверждается и не удаляется пользователем tenant-A (404, тело как у
// несуществующего), не попадает в его перечень и не меняется; свой
// канал — адрес учётной записи из фикстуры — в перечне есть.
func TestStep2_ForeignContactChannelsAreIndistinguishable(t *testing.T) {
	t.Parallel()
	g := newGateway(t)
	orgA := "/api/v1/organizations/" + g.tenants.A.ID.String() + "/notifications/channels"
	foreign, missing := g.tenants.B.ChannelIDs[0].String(), uuid.NewString()

	status, body := g.call(t, http.MethodGet, orgA, "")
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), g.tenants.A.ChannelIDs[0].String(), "свой канал")
	assert.NotContains(t, string(body), foreign, "перечень — только свои каналы")

	for _, op := range []struct{ method, suffix, body string }{
		{http.MethodPost, "/verify", `{"code":"123456"}`},
		{http.MethodDelete, "", ""},
	} {
		fs, fbody := g.call(t, op.method, orgA+"/"+foreign+op.suffix, op.body)
		ms, mbody := g.call(t, op.method, orgA+"/"+missing+op.suffix, op.body)
		require.Equal(t, http.StatusNotFound, fs, "%s чужого канала: %s", op.method, fbody)
		require.Equal(t, http.StatusNotFound, ms, "%s несуществующего канала: %s", op.method, mbody)
		assert.Equal(t, problemFields(t, mbody), problemFields(t, fbody), "%s: чужое неотличимо от несуществующего", op.method)
	}
	var st string
	require.NoError(t, g.admin.QueryRow(t.Context(),
		`SELECT verification_status FROM notifications.contact_channels WHERE channel_id = $1`, g.tenants.B.ChannelIDs[0]).Scan(&st))
	assert.Equal(t, "VERIFIED", st, "канал tenant-B не тронут")
}

// Шаг 2 для журнала доставки (R0.8.5): в журнале организации A нет
// записей организации B — ни перечнем, ни отбором по тревоге B (пустой
// журнал, как у несуществующей тревоги); своя запись — есть.
func TestStep2_ForeignDeliveriesAreInvisible(t *testing.T) {
	t.Parallel()
	g := newGateway(t)
	log := "/api/v1/organizations/" + g.tenants.A.ID.String() + "/notifications/log"

	status, body := g.call(t, http.MethodGet, log, "")
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), g.tenants.A.DeliveryIDs[0].String(), "своя запись")
	assert.NotContains(t, string(body), g.tenants.B.DeliveryIDs[0].String(), "журнал — только своей организации")

	fs, fbody := g.call(t, http.MethodGet, log+"?alertId="+g.tenants.B.AlertIDs[0].String(), "")
	ms, mbody := g.call(t, http.MethodGet, log+"?alertId="+uuid.NewString(), "")
	require.Equal(t, http.StatusOK, fs, string(fbody))
	require.Equal(t, http.StatusOK, ms, string(mbody))
	assert.JSONEq(t, `{"items":[]}`, string(fbody), "тревога B — пустой журнал")
	assert.JSONEq(t, string(mbody), string(fbody), "неотличимо от несуществующей тревоги")
}
