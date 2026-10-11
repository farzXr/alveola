//go:build isolation

package isolation

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/api"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/testkit"
)

// Периметр консоли поддержки (T-71; FR-4, FR-32; R1.4.1): операции
// поперёк организаций доступны только сотруднику области alveola-platform
// с ролью platform:support и вторым фактором не старше 15 минут.
// Пользователь организации (токен клиентской области — в том числе
// владелец tenant-A), сотрудник без второго фактора и сотрудник без роли
// перечня не получают; клиентский слушатель консоль не обслуживает.
// Сотрудник видит обе организации фикстуры — это назначение консоли, а
// не утечка: данных участников в ответе нет.
func TestSupport_PerimeterOfConsole(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesReal)
	a, b := s.tenants.A, s.tenants.B
	now := time.Now()
	sign := func(claims map[string]any) string {
		base := map[string]any{
			"iss": s.idp.Issuer(testkit.OIDCPlatformRealm), "sub": uuid.NewString(), "aud": testkit.OIDCPlatformID,
			"exp": now.Add(5 * time.Minute).Unix(), "auth_time": now.Unix(),
		}
		for k, v := range claims {
			base[k] = v
		}
		return s.idp.Sign(t, base)
	}
	const path = "/api/v1/support/organizations"

	refusals := map[string]struct {
		token  string
		status int
	}{
		"владелец tenant-A (клиентская область)": {s.idp.Token(t, a.UserIDs[0], a.ID), http.StatusUnauthorized},
		"без токена": {"", http.StatusUnauthorized},
		"сотрудник без второго фактора": {sign(map[string]any{"acr": "1", "amr": []string{"pwd"},
			"realm_access": map[string]any{"roles": []string{authn.PlatformSupport}}}), http.StatusUnauthorized},
		"сотрудник без роли": {sign(map[string]any{"acr": authn.ACRMFA}), http.StatusForbidden},
		"подтверждение старше 15 минут": {sign(map[string]any{"acr": authn.ACRMFA, "auth_time": now.Add(-16 * time.Minute).Unix(),
			"realm_access": map[string]any{"roles": []string{authn.PlatformSupport}}}), http.StatusUnauthorized},
	}
	for name, c := range refusals {
		r := s.staffCall(t, c.token, http.MethodGet, path, "")
		assert.Equal(t, c.status, r.status, "%s: %s", name, r.body)
		assert.NotContains(t, string(r.body), a.Name, name)
	}

	onClient := s.as(t, a.UserIDs[0], a.ID, http.MethodGet, path, "")
	assert.Equal(t, http.StatusNotFound, onClient.status, "клиентский слушатель консоль не обслуживает")

	r := s.staffCall(t, s.idp.StaffToken(t, uuid.NewString()), http.MethodGet, path, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var list api.SupportOrganizationList
	require.NoError(t, json.Unmarshal(r.body, &list))
	ids := map[string]bool{}
	for _, o := range list.Items {
		ids[o.Id] = true
	}
	assert.True(t, ids[a.ID.String()] && ids[b.ID.String()], "сотрудник видит организации обеих сторон")
	assert.NotContains(t, string(r.body), "@example", "адресов участников в перечне нет")
}

// Каждое чтение клиентских данных сотрудником фиксируется (FR-35,
// US-706, T-71a; R1.4.2): перечень организаций — запись на каждую
// показанную организацию (сотрудник, объект, время), чтение журнала —
// запись уровня платформы; отклонённая попытка сотрудника без второго
// фактора — запись с исходом FAILED. Пользователь организации журнал не
// пишет и не читает: попытка с токеном клиентской области не оставляет
// записи и не получает данных.
func TestSupport_ReadsAreRecorded(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesReal)
	a, b := s.tenants.A, s.tenants.B
	operator := uuid.NewString()
	token := s.idp.StaffToken(t, operator)
	r := s.staffCall(t, token, http.MethodGet, "/api/v1/support/organizations?limit=200", "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))

	count := func(where string, args ...any) int {
		t.Helper()
		var n int
		require.NoError(t, s.admin.QueryRow(t.Context(), `SELECT count(*) FROM audit.audit_log WHERE `+where, args...).Scan(&n))
		return n
	}
	for _, org := range []uuid.UUID{a.ID, b.ID} {
		assert.Equal(t, 1, count(`tenant_id = $1 AND actor_type = 'PLATFORM_OPERATOR' AND actor_id = $2
			AND action = 'CLIENT_DATA_VIEWED' AND target_type = 'organization' AND target_id = $1::text
			AND reason_code = 'SUPPORT_REQUEST' AND outcome = 'SUCCEEDED' AND occurred_at > now() - interval '1 minute'`,
			org, operator), "чтение организации %s записано", org)
	}

	log := s.staffCall(t, token, http.MethodGet, "/api/v1/support/audit-log?orgId="+a.ID.String(), "")
	require.Equal(t, http.StatusOK, log.status, string(log.body))
	var page api.AuditLogPage
	require.NoError(t, json.Unmarshal(log.body, &page))
	require.NotEmpty(t, page.Items)
	assert.Equal(t, operator, *page.Items[0].ActorId)
	assert.Equal(t, a.Name, *page.Items[0].OrgName, "название организации на момент чтения")
	assert.Equal(t, 1, count(`tenant_id IS NULL AND actor_id = $1 AND target_type = 'audit_log' AND target_id = $2`,
		operator, a.ID.String()), "чтение журнала записано")

	now := time.Now()
	stale := s.idp.Sign(t, map[string]any{
		"iss": s.idp.Issuer(testkit.OIDCPlatformRealm), "sub": operator, "aud": testkit.OIDCPlatformID,
		"exp": now.Add(5 * time.Minute).Unix(), "auth_time": now.Add(-time.Hour).Unix(), "acr": authn.ACRMFA,
		"realm_access": map[string]any{"roles": []string{authn.PlatformSupport}},
	})
	denied := s.staffCall(t, stale, http.MethodGet, "/api/v1/support/organizations", "")
	require.Equal(t, http.StatusUnauthorized, denied.status)
	assert.Equal(t, 1, count(`actor_id = $1 AND outcome = 'FAILED' AND reason_code = 'MFA_REQUIRED'`, operator),
		"отклонённая попытка записана")

	before := count(`true`)
	client := s.staffCall(t, s.idp.Token(t, a.UserIDs[0], a.ID), http.MethodGet, "/api/v1/support/audit-log", "")
	assert.Equal(t, http.StatusUnauthorized, client.status)
	assert.Equal(t, before, count(`true`), "запрос пользователя организации журнал не пишет")
}

// Блокировка организации сотрудником (R1.4.3) закрывает доступ только
// ей: клиентский API tenant-A — 403 tenant-blocked, tenant-B обслуживается
// как прежде; после снятия блокировки tenant-A снова обслуживается.
func TestSupport_BlockClosesOnlyTargetTenant(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesReal)
	a, b := s.tenants.A, s.tenants.B
	token := s.idp.StaffToken(t, uuid.NewString())
	r := s.staffCall(t, token, http.MethodPost, "/api/v1/support/organizations/"+a.ID.String()+"/block",
		`{"reason":"нарушение условий использования"}`)
	require.Equal(t, http.StatusOK, r.status, string(r.body))

	devicesOf := func(tn testkit.Tenant) response {
		return s.as(t, tn.UserIDs[0], tn.ID, http.MethodGet, "/api/v1/organizations/"+tn.ID.String()+"/devices", "")
	}
	blocked := devicesOf(a)
	assert.Equal(t, http.StatusForbidden, blocked.status)
	assert.Contains(t, string(blocked.body), "tenant-blocked")
	assert.Equal(t, http.StatusOK, devicesOf(b).status, "соседняя организация не затронута")

	r = s.staffCall(t, token, http.MethodPost, "/api/v1/support/organizations/"+a.ID.String()+"/unblock",
		`{"reason":"нарушение устранено клиентом"}`)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	assert.Equal(t, http.StatusOK, devicesOf(a).status)
}

// Поиск устройства по серийному номеру (R1.4.4) — поперёк организаций,
// но только сотруднику поддержки: пользователь организации номер чужого
// (и своего) устройства через консоль не ищет; сотрудник находит
// устройство tenant-B, и показ записан в журнал в организации tenant-B;
// кода привязки и помещения в ответе нет.
func TestSupport_DeviceSearchIsStaffOnly(t *testing.T) {
	t.Parallel()
	s := newStack(t, rolesReal)
	a, b := s.tenants.A, s.tenants.B
	var serial string
	require.NoError(t, s.admin.QueryRow(t.Context(), `SELECT serial_number FROM devices.devices WHERE device_id = $1`,
		b.DeviceIDs[0]).Scan(&serial))
	path := "/api/v1/support/devices?serialNumber=" + serial

	client := s.staffCall(t, s.idp.Token(t, a.UserIDs[0], a.ID), http.MethodGet, path, "")
	assert.Equal(t, http.StatusUnauthorized, client.status)
	assert.NotContains(t, string(client.body), b.DeviceIDs[0].String())
	onClient := s.as(t, a.UserIDs[0], a.ID, http.MethodGet, path, "")
	assert.Equal(t, http.StatusNotFound, onClient.status, "клиентский слушатель консоль не обслуживает")

	operator := uuid.NewString()
	r := s.staffCall(t, s.idp.StaffToken(t, operator), http.MethodGet, path, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var v api.SupportDeviceView
	require.NoError(t, json.Unmarshal(r.body, &v))
	assert.Equal(t, b.DeviceIDs[0], v.DeviceId)
	assert.Equal(t, b.ID.String(), v.OrganizationId.String())
	assert.NotContains(t, string(r.body), "claimCode")
	assert.NotContains(t, string(r.body), "room")
	var n int
	require.NoError(t, s.admin.QueryRow(t.Context(), `SELECT count(*) FROM audit.audit_log
		WHERE tenant_id = $1 AND actor_id = $2 AND target_type = 'device' AND target_id = $3`,
		b.ID, operator, b.DeviceIDs[0].String()).Scan(&n))
	assert.Equal(t, 1, n)
}
