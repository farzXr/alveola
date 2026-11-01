//go:build isolation

package isolation

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/api"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/testkit"
)

// operation — операция клиентского API с {orgId} в маршруте. В шаблоне
// пути подставляются идентификаторы ресурсов организации ({deviceId},
// {ruleId}, {alertId}, {userId}, {invitationId}, {channelId}); тело —
// минимально допустимое по контракту, чтобы запрос доходил до
// обработчика, а не отвергался разбором тела.
type operation struct {
	name, method, path, body string
}

// orgOperations — все реализованные операции R0–R2 с {orgId}
// (httpin.Server). TestStep7_OperationListIsComplete сверяет перечень с
// исходным кодом Gateway: новая операция без строки здесь роняет набор.
var orgOperations = []operation{
	{"GetUsage", http.MethodGet, "/usage", ""},
	{"ListInvitations", http.MethodGet, "/invitations", ""},
	{"CreateInvitation", http.MethodPost, "/invitations", `{"email":"new-member@example.test","role":"viewer"}`},
	{"RevokeInvitation", http.MethodDelete, "/invitations/{invitationId}", ""},
	{"ListMembers", http.MethodGet, "/members", ""},
	{"UpdateMemberRole", http.MethodPatch, "/members/{userId}", `{"role":"viewer"}`},
	{"RemoveMember", http.MethodDelete, "/members/{userId}", ""},
	{"ListDevices", http.MethodGet, "/devices", ""},
	{"BindDevice", http.MethodPost, "/devices", `{"serialNumber":"tenant-X-device-1","claimCode":"ABCDEFGHJK"}`},
	{"GetDevice", http.MethodGet, "/devices/{deviceId}", ""},
	{"UnbindDevice", http.MethodDelete, "/devices/{deviceId}", ""},
	{"AssignDeviceToSite", http.MethodPut, "/devices/{deviceId}/site", `{"siteId":"{siteId}"}`},
	{"DetachDeviceFromSite", http.MethodDelete, "/devices/{deviceId}/site", ""},
	{"ListSites", http.MethodGet, "/sites", ""},
	{"CreateSite", http.MethodPost, "/sites", `{"name":"Новая площадка"}`},
	{"GetSite", http.MethodGet, "/sites/{siteId}", ""},
	{"UpdateSite", http.MethodPatch, "/sites/{siteId}", `{"name":"Переименованная площадка"}`},
	{"DeleteSite", http.MethodDelete, "/sites/{siteId}", ""},
	{"ListSiteRoles", http.MethodGet, "/sites/{siteId}/members", ""},
	{"GrantSiteRole", http.MethodPut, "/sites/{siteId}/members/{userId}", `{"role":"viewer"}`},
	{"RevokeSiteRole", http.MethodDelete, "/sites/{siteId}/members/{userId}", ""},
	{"RevokeDeviceCertificateByReason", http.MethodPost, "/devices/{deviceId}/certificate/revoke", `{"reason":"lost"}`},
	{"GetDeviceStatus", http.MethodGet, "/devices/{deviceId}/status", ""},
	{"GetDevicesStatus", http.MethodGet, "/devices/status", ""},
	{"CreateDeviceCommand", http.MethodPost, "/devices/{deviceId}/commands", `{"kind":"setTelemetryInterval","telemetryIntervalSec":60}`},
	{"ListDeviceCommands", http.MethodGet, "/devices/{deviceId}/commands", ""},
	{"GetDeviceCommand", http.MethodGet, "/devices/{deviceId}/commands/{commandId}", ""},
	{"GetTelemetryHistory", http.MethodGet, "/devices/{deviceId}/telemetry/history?from={from}&to={to}&resolution=hour", ""},
	{"GetLatestReadings", http.MethodGet, "/telemetry/latest", ""},
	{"ListRules", http.MethodGet, "/rules", ""},
	{"CreateRule", http.MethodPost, "/rules",
		`{"scope":"device","deviceId":"{deviceId}","metric":"co2Ppm","operator":"gt","value":1500}`},
	{"GetRule", http.MethodGet, "/rules/{ruleId}", ""},
	{"UpdateRule", http.MethodPatch, "/rules/{ruleId}", `{"value":5000}`},
	{"DeleteRule", http.MethodDelete, "/rules/{ruleId}", ""},
	{"ListAlerts", http.MethodGet, "/alerts", ""},
	{"GetAlert", http.MethodGet, "/alerts/{alertId}", ""},
	{"AcknowledgeAlert", http.MethodPost, "/alerts/{alertId}/ack", ""},
	{"ResolveAlert", http.MethodPost, "/alerts/{alertId}/resolve", `{"comment":"Датчик снят"}`},
	{"ListNotificationDeliveries", http.MethodGet, "/notifications/log", ""},
	{"ListContactChannels", http.MethodGet, "/notifications/channels", ""},
	{"CreateContactChannel", http.MethodPost, "/notifications/channels",
		`{"channel":"push","pushProvider":"webpush","address":"{\"endpoint\":\"https://push.example.test/1\"}","consentVersion":"1"}`},
	{"VerifyContactChannel", http.MethodPost, "/notifications/channels/{channelId}/verify", `{"code":"123456"}`},
	{"RemoveContactChannel", http.MethodDelete, "/notifications/channels/{channelId}", ""},
	{"GetPushConfig", http.MethodGet, "/notifications/push-config", ""},
	{"GetPushPolicy", http.MethodGet, "/notifications/push-policy", ""},
	{"UpdatePushPolicy", http.MethodPut, "/notifications/push-policy", `{"enabled":false}`},
	{"GetNotificationPreferences", http.MethodGet, "/notifications/preferences", ""},
	{"UpdateNotificationPreferences", http.MethodPut, "/notifications/preferences", `{"channels":["email"],"criticalChannelDuringDnd":"email"}`},
	{"GetSsoConfig", http.MethodGet, "/sso", ""},
	{"UpdateSsoConfig", http.MethodPut, "/sso",
		`{"enabled":true,"protocol":"oidc","metadataUrl":"https://idp.example.test/.well-known/openid-configuration","clientId":"alveola","clientSecret":"secret","allowedEmailDomains":["example.test"]}`},
	{"ListDataRequests", http.MethodGet, "/data-requests", ""},
	{"CreateDataRequest", http.MethodPost, "/data-requests", `{"kind":"export"}`},
	{"GetDataRequest", http.MethodGet, "/data-requests/{requestId}", ""},
	{"GetSubscription", http.MethodGet, "/subscription", ""},
	{"ChangePlan", http.MethodPut, "/subscription", `{"plan":"basic"}`},
	{"CreateSubscription", http.MethodPost, "/subscription/checkout", `{"plan":"basic","billingPeriod":"monthly"}`},
	{"CancelSubscription", http.MethodPost, "/subscription/cancel", ""},
	{"ResumeSubscription", http.MethodPost, "/subscription/resume", ""},
	{"ListActivityLog", http.MethodGet, "/audit-log", ""},
}

// operationsWithoutOrg — реализованные операции без {orgId}: вход и выход
// BFF, восстановление доступа, GET /me, регистрация организации и
// принятие приглашения по токену; права субъекта (R1.5.5) — организация
// из токена, без {orgId} в пути: заявку субъекта другой организации и
// другого пользователя проверяет TestStep2_SubjectDataRequests.
var operationsWithoutOrg = []string{"GetCurrentUser", "CreateOrganization", "AcceptInvitation",
	"ExportOwnData", "DeleteOwnProfile", "GetOwnDataRequest"}

// supportOperations — реализованные операции консоли поддержки (R1.4):
// слушатель консоли, сотрудник платформы действует поперёк организаций
// по назначению. Периметр консоли (второй фактор, роль, область Keycloak)
// и фиксация чтений проверяет support_test.go.
var supportOperations = []string{"SupportListOrganizations", "SupportListAuditLog", "SupportBlockOrganization",
	"SupportUnblockOrganization", "SupportFindDevice", "SupportResetClaimCode",
	"SupportForceRebindDevice", "SupportSetLimitOverride"}

// target — путь и тело операции op для ресурсов организации t в маршруте
// организации org.
func (op operation) target(org uuid.UUID, t testkit.Tenant) (string, string) {
	to := time.Now().UTC().Truncate(time.Second)
	r := strings.NewReplacer("{deviceId}", t.DeviceIDs[0].String(), "{ruleId}", t.RuleIDs[0].String(),
		"{alertId}", t.AlertIDs[0].String(), "{userId}", t.UserIDs[0].String(),
		"{invitationId}", t.InvitationIDs[0].String(), "{channelId}", t.ChannelIDs[0].String(),
		"{commandId}", t.CommandIDs[0].String(), "{siteId}", t.SiteIDs[0].String(),
		"{requestId}", t.DataRequestIDs[0].String(),
		"{from}", to.Add(-6*time.Hour).Format(time.RFC3339), "{to}", to.Format(time.RFC3339))
	return "/api/v1/organizations/" + org.String() + r.Replace(op.path), r.Replace(op.body)
}

// Перечень orgOperations полон: в нём каждая операция контракта, которую
// реализует сервер Gateway (метод *httpin.Server с именем операции
// api.StrictServerInterface), кроме операций без {orgId}. Без этой
// сверки новая операция выпала бы из проверок слоя Gateway и движка
// авторизации молча.
func TestStep7_OperationListIsComplete(t *testing.T) {
	t.Parallel()
	ops := map[string]bool{}
	iface := reflect.TypeFor[api.StrictServerInterface]()
	for i := range iface.NumMethod() {
		ops[iface.Method(i).Name] = true
	}
	fset := token.NewFileSet()
	files, err := filepath.Glob("../../internal/gateway/adapter/httpin/*.go")
	require.NoError(t, err)
	var implemented []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || !ops[fn.Name.Name] {
				continue
			}
			if star, ok := fn.Recv.List[0].Type.(*ast.StarExpr); ok {
				if id, ok := star.X.(*ast.Ident); ok && id.Name == "Server" {
					implemented = append(implemented, fn.Name.Name)
				}
			}
		}
	}
	listed := slices.Concat(operationsWithoutOrg, supportOperations)
	for _, op := range orgOperations {
		listed = append(listed, op.name)
	}
	slices.Sort(implemented)
	slices.Sort(listed)
	assert.Equal(t, implemented, listed, "перечень операций набора изоляции расходится с реализованными операциями Gateway")
}

// Слой Gateway (шаг 7, точка «проверка Gateway»): пользователь tenant-A
// вызывает КАЖДУЮ операцию с {orgId} организации tenant-B и с её
// ресурсами. Движок авторизации стенда считает любого пользователя
// владельцем любой организации (rolesPermissive), а модули доверяют
// контексту организации, — межорганизационную границу держит только
// сверка {orgId} с организацией субъекта в tenantctx. Каждый ответ — 404,
// неотличимый от ответа для несуществующей организации.
func TestStep7_GatewayLayer_ForeignOrganizationPath(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesPermissive)
	ghost := testkit.Tenant{ID: uuid.New(), DeviceIDs: []uuid.UUID{uuid.New()}, RuleIDs: []uuid.UUID{uuid.New()},
		AlertIDs: []uuid.UUID{uuid.New()}, UserIDs: []uuid.UUID{uuid.New()}, InvitationIDs: []uuid.UUID{uuid.New()},
		ChannelIDs: []uuid.UUID{uuid.New()}, CommandIDs: []uuid.UUID{uuid.New()}, SiteIDs: []uuid.UUID{uuid.New()},
		DataRequestIDs: []uuid.UUID{uuid.New()}}
	a := s.tenants.A
	for _, op := range orgOperations {
		fpath, fbody := op.target(s.tenants.B.ID, s.tenants.B)
		mpath, mbody := op.target(ghost.ID, ghost)
		foreign := s.as(t, a.UserIDs[0], a.ID, op.method, fpath, fbody)
		missing := s.as(t, a.UserIDs[0], a.ID, op.method, mpath, mbody)
		assertIndistinguishable(t, "СЛОЙ GATEWAY: "+op.name+" в организации tenant-B", foreign, missing)
	}
	var role string
	require.NoError(t, s.admin.QueryRow(t.Context(),
		`SELECT org_role FROM tenants.users WHERE user_id = $1 AND status = 'ACTIVE'`, s.tenants.B.UserIDs[0]).Scan(&role))
	assert.Equal(t, "OWNER", role, "участник tenant-B не изменён")
}

// Слой движка авторизации (шаг 7, точка «запрос к движку авторизации»):
// решение принимается над настоящими источниками — роли из tenants.users,
// принадлежность устройств из devices.devices. Ни одно право ни на
// организацию tenant-B, ни на её устройство владельцу tenant-A не
// выдаётся, хотя роль владельца у него есть; владелец tenant-B не
// получает прав в организации tenant-A по чужой роли. Свои ресурсы —
// доступны: проверка не вырождена в «всё запрещено».
func TestStep7_AuthzLayer_Engine(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesReal)
	a, b := s.tenants.A, s.tenants.B
	ownerA := authz.Subject{TenantID: a.ID, UserID: a.UserIDs[0]}
	ctx := t.Context()

	for _, p := range []authz.Permission{authz.PermView, authz.PermOperate, authz.PermAdminister,
		authz.PermManageMembers, authz.PermManageBilling, authz.PermManageSites} {
		ok, err := s.authz.Check(ctx, ownerA, p, authz.Organization(a.ID))
		require.NoError(t, err)
		assert.True(t, ok, "своя организация, право %s", p)
		ok, err = s.authz.Check(ctx, ownerA, p, authz.Organization(b.ID))
		require.NoError(t, err)
		assert.False(t, ok, "СЛОЙ AUTHZ: право %s на организацию tenant-B выдано владельцу tenant-A", p)
		ok, err = s.authz.Check(ctx, authz.Subject{TenantID: a.ID, UserID: b.UserIDs[0]}, p, authz.Organization(a.ID))
		require.NoError(t, err)
		assert.False(t, ok, "СЛОЙ AUTHZ: право %s в tenant-A выдано участнику tenant-B", p)
	}
	for _, p := range []authz.Permission{authz.PermView, authz.PermManage, authz.PermAcknowledge} {
		ok, err := s.authz.Check(ctx, ownerA, p, authz.Device(a.DeviceIDs[0]))
		require.NoError(t, err)
		assert.True(t, ok, "своё устройство, право %s", p)
		ok, err = s.authz.Check(ctx, ownerA, p, authz.Device(b.DeviceIDs[0]))
		require.NoError(t, err)
		assert.False(t, ok, "СЛОЙ AUTHZ: право %s на устройство tenant-B выдано владельцу tenant-A", p)
		err = authz.Require(ctx, s.authz, ownerA, p, authz.Device(b.DeviceIDs[0]))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "вне области", "чужое устройство — NotFound, а не Forbidden: %v", err)
	}
}

// TC-FR51-01 (10-test-strategy.md, раздел 4): наблюдатель своей
// организации отвязывает её устройство и меняет её правило — 403
// (ресурс в области действия, роли не хватает прав); те же запросы к
// ресурсам tenant-B — 404, неотличимый от несуществующих. 403 — только
// у движка авторизации: ни сверка организации, ни RLS роли не знают.
func TestStep7_TC_FR51_01_ForbiddenOnlyInsideScope(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesReal)
	a := s.tenants.A
	viewer := uuid.New()
	email := "viewer-" + viewer.String()[:8] + "@example.test"
	sealed, err := s.emails.Seal(t.Context(), a.ID, viewer, email)
	require.NoError(t, err)
	mac, err := s.emails.Lookup(a.ID, email)
	require.NoError(t, err)
	_, err = s.admin.Exec(t.Context(), `
		INSERT INTO tenants.users (user_id, tenant_id, idp_subject_id, email_ciphertext, email_hmac, display_name,
		                           org_role, status)
		VALUES ($1, $2, $3, $4, $5, 'Наблюдатель', 'VIEWER', 'ACTIVE')`, viewer, a.ID, viewer.String(), sealed, mac)
	require.NoError(t, err)

	for _, op := range []struct {
		name, method, prefix, body string
		own, foreign               uuid.UUID
	}{
		{"отвязка устройства", http.MethodDelete, "/devices/", "", a.DeviceIDs[0], s.tenants.B.DeviceIDs[0]},
		{"изменение правила", http.MethodPatch, "/rules/", `{"value":5000}`, a.RuleIDs[0], s.tenants.B.RuleIDs[0]},
	} {
		own := s.as(t, viewer, a.ID, op.method, s.orgA()+op.prefix+op.own.String(), op.body)
		assert.Equal(t, http.StatusForbidden, own.status, "TC-FR51-01: %s наблюдателем своей организации: %s", op.name, own.body)
		foreign := s.as(t, viewer, a.ID, op.method, s.orgA()+op.prefix+op.foreign.String(), op.body)
		missing := s.as(t, viewer, a.ID, op.method, s.orgA()+op.prefix+uuid.NewString(), op.body)
		assertIndistinguishable(t, "TC-FR51-01: "+op.name+" чужого ресурса", foreign, missing)
	}
	var status string
	require.NoError(t, s.admin.QueryRow(t.Context(),
		`SELECT status FROM devices.devices WHERE device_id = $1`, a.DeviceIDs[0]).Scan(&status))
	assert.Equal(t, "BOUND", status, "TC-FR51-01: устройство не отвязано наблюдателем")
}

// TC-FR51-03 и TC-NFR-SEC7-04: движок авторизации недоступен — КАЖДАЯ
// операция с {orgId} над собственными ресурсами отвечает 503
// authz-unavailable с Retry-After, а не 403 и не 404 (отказ инфраструктуры не
// маскируется под отсутствие доступа) и не выполняется. Заодно это
// доказывает, что каждая операция обращается к движку: обработчик,
// пропускающий проверку права, ответил бы иначе.
func TestStep7_TC_FR51_03_AuthzUnavailable(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesUnavailable)
	a := s.tenants.A
	for _, op := range orgOperations {
		path, body := op.target(a.ID, a)
		r := s.as(t, a.UserIDs[0], a.ID, op.method, path, body)
		if !assert.Equal(t, http.StatusServiceUnavailable, r.status, "%s: %s", op.name, r.body) {
			continue
		}
		var p struct {
			Type string `json:"type"`
		}
		require.NoError(t, json.Unmarshal(r.body, &p))
		assert.True(t, strings.HasSuffix(p.Type, "/authz-unavailable"), "%s: type %s", op.name, p.Type)
		// Контракт: 503 — с Retry-After (R0.10.8).
		assert.NotEmpty(t, r.header.Get("Retry-After"), "%s: 503 без Retry-After", op.name)
	}
	var n int
	require.NoError(t, s.admin.QueryRow(t.Context(),
		`SELECT count(*) FROM rules.rules WHERE tenant_id = $1 AND deleted_at IS NULL`, a.ID).Scan(&n))
	assert.Equal(t, 1, n, "ни одна операция не выполнена без решения движка")
}

// Слой SQL-предиката (шаг 7, точка «SQL-предикат»): в ClickHouse защиты
// на уровне строк нет, и изоляцию показаний держит только обязательный
// предикат tenant_id в запросе (chquery, 10i README). Единственный
// случай, когда прочие слои его не страхуют, — перепривязанное
// устройство: оно принадлежит tenant-A (реестр, движок и RLS пропускают
// запрос), а в хранилище остались показания, записанные от имени
// прежнего владельца tenant-B. Ни текущие показания, ни история
// устройства tenant-A их не содержат; собственные показания tenant-A —
// содержат.
func TestStep7_SQLPredicateLayer_ReboundDeviceKeepsPreviousOwnerReadings(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesReal)
	a, b := s.tenants.A, s.tenants.B
	rebound := uuid.New()
	_, err := s.admin.Exec(t.Context(), `
		INSERT INTO devices.devices (device_id, tenant_id, serial_number, status, tenant_status, retention_days,
		                             binding_generation, bound_at)
		VALUES ($1, $2, 'rebound-device-1', 'BOUND', 'TRIAL', 14, 3, now())`, rebound, a.ID)
	require.NoError(t, err)
	s.reading(t, b.ID, rebound, time.Now().Add(-2*time.Hour), 1777)
	s.reading(t, a.ID, a.DeviceIDs[0], time.Now().Add(-time.Hour), 900)

	status, body := s.call(t, http.MethodGet, s.orgA()+"/telemetry/latest", "")
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), a.DeviceIDs[0].String(), "свои показания видны")
	assert.NotContains(t, string(body), rebound.String(),
		"СЛОЙ SQL-ПРЕДИКАТ: текущие показания содержат показание прежнего владельца")

	for _, res := range []string{"raw", "hour"} {
		to := time.Now().UTC().Truncate(time.Second)
		path := s.orgA() + "/devices/" + rebound.String() + "/telemetry/history?from=" +
			to.Add(-6*time.Hour).Format(time.RFC3339) + "&to=" + to.Format(time.RFC3339) + "&resolution=" + res
		status, body = s.call(t, http.MethodGet, path, "")
		require.Equal(t, http.StatusOK, status, string(body))
		assert.NotContains(t, string(body), "1777",
			"СЛОЙ SQL-ПРЕДИКАТ: история (%s) содержит показание прежнего владельца: %s", res, body)
	}
}
