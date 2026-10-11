//go:build integration

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// Результат R1.3.3: та же операция клиентского API с authz.engine=permify
// — решение принимает движок (отношения перенёс публикатор, R1.3.2), а
// обработчики Gateway не менялись. Владелец видит своё устройство; его же
// идентификатор в чужой организации — 404, как на встроенной реализации.
func TestServe_PermifyEngineDecides(t *testing.T) {
	p := testkit.Permify(t)
	t.Setenv("ALVEOLA_AUTHZ__ENGINE", "permify")
	t.Setenv("ALVEOLA_PERMIFY__URL", p.URL)
	t.Setenv("ALVEOLA_PERMIFY__TOKEN", p.Token)
	t.Setenv("ALVEOLA_PERMIFY__TENANT", p.Tenant)
	a, base := startApp(t)
	startPublisher(t, "tenant")
	startPublisher(t, "device")

	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	status, body := bearer(t, http.MethodGet, base+"/api/v1/me", token, "")
	require.Equal(t, http.StatusOK, status, body)
	deviceID := registerDevice(t, orgID, "SN-R133-"+uuid.NewString()[:8])

	device := base + "/api/v1/organizations/" + orgID + "/devices/" + deviceID
	require.Eventually(t, func() bool {
		status, _ := bearer(t, http.MethodGet, device, token, "")
		return status == http.StatusOK
	}, 15*time.Second, 100*time.Millisecond, "владелец не получил доступ к устройству через движок")

	// Площадка (R1.3.5): отношение site:S#organization публикует
	// публикатор tenant, закрепление — device:D#site — публикатор device;
	// карточка площадки и закрепление проверяются движком.
	status, body = bearer(t, http.MethodPost, base+"/api/v1/organizations/"+orgID+"/sites", token, `{"name":"Корпус А"}`)
	require.Equal(t, http.StatusCreated, status, body)
	var site struct {
		SiteID string `json:"siteId"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &site))
	siteURL := base + "/api/v1/organizations/" + orgID + "/sites/" + site.SiteID
	require.Eventually(t, func() bool {
		status, _ := bearer(t, http.MethodGet, siteURL, token, "")
		return status == http.StatusOK
	}, 15*time.Second, 100*time.Millisecond, "площадка не стала видна через движок")
	status, body = bearer(t, http.MethodPut, device+"/site", token, `{"siteId":"`+site.SiteID+`"}`)
	require.Equal(t, http.StatusOK, status, body)

	// Роль на площадке (R1.3.6): участник без роли уровня организации
	// получает доступ к устройству площадки, когда публикатор перенесёт
	// site:S#admin@user:U, и теряет его после отзыва — сброс кэша решений
	// по событию SITE_ROLES_CHANGED.
	engineer, engineerToken := joinWithToken(t, a, base, orgID, token, "viewer")
	members := base + "/api/v1/organizations/" + orgID + "/members/" + engineer.String()
	status, body = bearer(t, http.MethodPatch, members, token, `{"role":"none"}`)
	require.Equal(t, http.StatusOK, status, body)
	grant := siteURL + "/members/" + engineer.String()
	status, body = bearer(t, http.MethodPut, grant, token, `{"role":"admin"}`)
	require.Equal(t, http.StatusOK, status, body)
	require.Eventually(t, func() bool {
		status, _ := bearer(t, http.MethodGet, device, engineerToken, "")
		return status == http.StatusOK
	}, 15*time.Second, 100*time.Millisecond, "роль на площадке не дала доступа через движок")
	status, body = bearer(t, http.MethodDelete, grant, token, "")
	require.Equal(t, http.StatusNoContent, status, body)
	require.Eventually(t, func() bool {
		status, _ := bearer(t, http.MethodGet, device, engineerToken, "")
		return status == http.StatusNotFound
	}, 30*time.Second, 200*time.Millisecond, "отзыв роли на площадке не вступил в силу")

	other := uuid.New()
	otherOrg, otherToken := createOrgWithToken(t, a, base, other)
	status, body = bearer(t, http.MethodGet, base+"/api/v1/organizations/"+otherOrg+"/devices/"+deviceID, otherToken, "")
	assert.Equal(t, http.StatusNotFound, status, "устройство чужой организации — 404: %s", body)
	status, _ = bearer(t, http.MethodGet, base+"/api/v1/organizations/"+otherOrg+"/sites/"+site.SiteID, otherToken, "")
	assert.Equal(t, http.StatusNotFound, status, "площадка чужой организации — 404")
}

// Fail-closed (R-7; authorization-model.md, раздел 6): движок недоступен —
// 503 authz-unavailable с Retry-After, а не 403/404.
func TestServe_PermifyDownIs503(t *testing.T) {
	t.Setenv("ALVEOLA_AUTHZ__ENGINE", "permify")
	t.Setenv("ALVEOLA_PERMIFY__URL", "http://127.0.0.1:1")
	t.Setenv("ALVEOLA_PERMIFY__TIMEOUT", "500ms")
	a, base := startApp(t)

	orgID, token := createOrgWithToken(t, a, base, uuid.New())
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/api/v1/organizations/"+orgID+"/devices", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // тест
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	assert.Equal(t, "5", resp.Header.Get("Retry-After"))
	var problem map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&problem))
	assert.Contains(t, problem["type"], "authz-unavailable")
}
