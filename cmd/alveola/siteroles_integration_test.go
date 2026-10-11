//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// adminSQL выполняет запрос владельцем базы (в обход RLS) — подготовка
// стенда, которую клиентский API не предоставляет.
func adminSQL(t *testing.T, a addrs, sql string, args ...any) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	_, err = conn.Exec(t.Context(), sql, args...)
	require.NoError(t, err)
}

// allowSites — предел площадок организации n (у пробного тарифа одна)
// индивидуальным расширением на сутки.
func allowSites(t *testing.T, a addrs, orgID string, n int) {
	t.Helper()
	adminSQL(t, a, `
		UPDATE tenants.tenants
		SET custom_limit_override = jsonb_build_object(
		    'site_limit', $2::int, 'user_limit', 10, 'reason_code', 'TEST',
		    'granted_by', jsonb_build_object('type', 'PLATFORM_OPERATOR', 'id', 'test'),
		    'expires_at', $3::timestamptz)
		WHERE tenant_id = $1`, orgID, n, time.Now().Add(24*time.Hour))
}

// createSiteAPI — площадка через клиентский API; возвращает её
// идентификатор.
func createSiteAPI(t *testing.T, org, token, name string) string {
	t.Helper()
	status, body := bearer(t, http.MethodPost, org+"/sites", token, `{"name":"`+name+`"}`)
	require.Equal(t, http.StatusCreated, status, body)
	var site map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &site))
	id, _ := site["siteId"].(string) //nolint:errcheck // пустое значение уронит проверки ниже
	require.NotEmpty(t, id)
	return id
}

// placedDevice — устройство организации, закреплённое владельцем за
// площадкой site (пусто — нераспределённое).
func placedDevice(t *testing.T, orgID, org, token, serial, site string) string {
	t.Helper()
	d := registerDevice(t, orgID, serial)
	if site != "" {
		status, body := bearer(t, http.MethodPut, org+"/devices/"+d+"/site", token, `{"siteId":"`+site+`"}`)
		require.Equal(t, http.StatusOK, status, body)
	}
	return d
}

// comparable404 — поля ответа 404, по которым US-207 сравнивает ответы
// (traceId и instance различаются у любых двух запросов).
func comparable404(t *testing.T, body string) map[string]any {
	t.Helper()
	p := problemBody(t, body)
	return map[string]any{"type": p["type"], "title": p["title"], "status": p["status"], "detail": p["detail"]}
}

// US-207: «Given существуют площадки "Корпус А" и "Корпус Б", When Owner
// выдаёт пользователю роль Admin на "Корпус А", Then пользователь
// отвязывает устройства корпуса А; When он обращается к устройству
// корпуса Б по прямому идентификатору, Then ответ 404, совпадающий с
// ответом для несуществующего устройства по полям type, title, status и
// detail». Пользователь — участник без роли уровня организации (роль
// none, контракт 1.3.24): иначе роль организации открыла бы ему и корпус
// Б (FR-56 — объединение прав). Нераспределённое устройство ему тоже не
// видно (FR-10a).
//
// US-208: «Given пользователю выданы Admin на "Корпус А" и Viewer на
// "Корпус Б", When он удаляет правило на корпусе А, Then операция
// выполнена; When он удаляет правило на корпусе Б, Then ответ 403 —
// ресурс ему виден, но операция не разрешена». Права выдаёт только роль
// уровня организации с administer (Р-5): Admin площадки роли не выдаёт.
func TestServe_US207_US208_SiteRoles(t *testing.T) {
	a, base := startApp(t)
	orgID, ownerToken := createOrgWithToken(t, a, base, uuid.New())
	org := base + "/api/v1/organizations/" + orgID
	allowSites(t, a, orgID, 2)
	siteA := createSiteAPI(t, org, ownerToken, "Корпус А")
	siteB := createSiteAPI(t, org, ownerToken, "Корпус Б")
	devA1 := placedDevice(t, orgID, org, ownerToken, "US207-A1", siteA)
	devA2 := placedDevice(t, orgID, org, ownerToken, "US207-A2", siteA)
	devB := placedDevice(t, orgID, org, ownerToken, "US207-B", siteB)
	unassigned := placedDevice(t, orgID, org, ownerToken, "US207-U", "")

	engineer, token := joinWithToken(t, a, base, orgID, ownerToken, "viewer")
	status, body := bearer(t, http.MethodPatch, org+"/members/"+engineer.String(), ownerToken, `{"role":"none"}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.NotContains(t, body, `"role"`, "роли уровня организации нет")
	status, body = bearer(t, http.MethodPut, org+"/sites/"+siteA+"/members/"+engineer.String(), ownerToken, `{"role":"admin"}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"role":"admin"`)

	// US-207: устройство корпуса А — полный доступ; корпуса Б и
	// нераспределённое — 404 как у несуществующего.
	status, body = bearer(t, http.MethodGet, org+"/devices/"+devA1, token, "")
	require.Equal(t, http.StatusOK, status, body)
	status, missing := bearer(t, http.MethodGet, org+"/devices/"+uuid.NewString(), token, "")
	require.Equal(t, http.StatusNotFound, status, missing)
	for _, d := range []string{devB, unassigned} {
		status, body = bearer(t, http.MethodGet, org+"/devices/"+d, token, "")
		require.Equal(t, http.StatusNotFound, status, body)
		assert.Equal(t, comparable404(t, missing), comparable404(t, body), "ответ неотличим от несуществующего")
	}
	status, body = bearer(t, http.MethodDelete, org+"/devices/"+devA2, token, "")
	require.Equal(t, http.StatusOK, status, "Admin корпуса А отвязывает его устройство: %s", body)
	status, body = bearer(t, http.MethodDelete, org+"/devices/"+devB, token, "")
	assert.Equal(t, http.StatusNotFound, status, body)

	// Р-5: Admin площадки ролей не выдаёт — ни себе, ни на своей площадке.
	status, body = bearer(t, http.MethodPut, org+"/sites/"+siteB+"/members/"+engineer.String(), token, `{"role":"admin"}`)
	assert.Equal(t, http.StatusNotFound, status, body)
	// FR-60: роль owner на площадку — 400.
	status, body = bearer(t, http.MethodPut, org+"/sites/"+siteB+"/members/"+engineer.String(), ownerToken, `{"role":"owner"}`)
	assert.Equal(t, http.StatusBadRequest, status, body)

	// US-208: Viewer на корпусе Б; правила устройств обоих корпусов.
	status, body = bearer(t, http.MethodPut, org+"/sites/"+siteB+"/members/"+engineer.String(), ownerToken, `{"role":"viewer"}`)
	require.Equal(t, http.StatusOK, status, body)
	rule := func(device string) string {
		status, body := bearer(t, http.MethodPost, org+"/rules", ownerToken,
			`{"scope":"device","deviceId":"`+device+`","metric":"co2Ppm","operator":"gt","value":1000,"forDurationSec":0}`)
		require.Equal(t, http.StatusCreated, status, body)
		var r map[string]any
		require.NoError(t, json.Unmarshal([]byte(body), &r))
		id, _ := r["id"].(string) //nolint:errcheck // пустое значение уронит проверки ниже
		require.NotEmpty(t, id)
		return id
	}
	ruleA, ruleB := rule(devA1), rule(devB)
	status, body = bearer(t, http.MethodGet, org+"/devices/"+devB, token, "")
	assert.Equal(t, http.StatusOK, status, "Viewer корпуса Б видит его устройство: %s", body)
	status, body = bearer(t, http.MethodDelete, org+"/rules/"+ruleA, token, "")
	assert.Equal(t, http.StatusNoContent, status, body)
	status, body = bearer(t, http.MethodDelete, org+"/rules/"+ruleB, token, "")
	require.Equal(t, http.StatusForbidden, status, body)
	assert.Equal(t, "https://api.alveola.ru/problems/forbidden", problemBody(t, body)["type"])

	// Роли видны в GET /me (только для отображения) и в перечне площадки.
	status, body = bearer(t, http.MethodGet, base+"/api/v1/me", token, "")
	require.Equal(t, http.StatusOK, status, body)
	var me struct {
		OrgRole    *string `json:"orgRole"`
		SiteGrants []struct {
			SiteID   string `json:"siteId"`
			SiteName string `json:"siteName"`
			Role     string `json:"role"`
		} `json:"siteGrants"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &me))
	assert.Nil(t, me.OrgRole)
	require.Len(t, me.SiteGrants, 2)
	roles := map[string]string{}
	for _, g := range me.SiteGrants {
		roles[g.SiteName] = g.Role
	}
	assert.Equal(t, map[string]string{"Корпус А": "admin", "Корпус Б": "viewer"}, roles)
	status, body = bearer(t, http.MethodGet, org+"/sites/"+siteA+"/members", token, "")
	require.Equal(t, http.StatusOK, status, "Admin площадки видит роли своей площадки: %s", body)
	assert.Contains(t, body, engineer.String())

	// Отзыв роли — доступ к корпусу А закрывается со следующего запроса.
	status, body = bearer(t, http.MethodDelete, org+"/sites/"+siteA+"/members/"+engineer.String(), ownerToken, "")
	require.Equal(t, http.StatusNoContent, status, body)
	status, _ = bearer(t, http.MethodGet, org+"/devices/"+devA1, token, "")
	assert.Equal(t, http.StatusNotFound, status)
}
