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
)

// ruleItems — правила ответа listRules: идентификатор → effectiveSiteId.
func ruleItems(t *testing.T, body string) map[string]string {
	t.Helper()
	var list struct {
		Items []struct {
			ID              string  `json:"id"`
			EffectiveSiteID *string `json:"effectiveSiteId"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list), body)
	out := map[string]string{}
	for _, r := range list.Items {
		site := ""
		if r.EffectiveSiteID != nil {
			site = *r.EffectiveSiteID
		}
		out[r.ID] = site
	}
	return out
}

// FR-57 (R1.3.7): правило наследует площадку устройства — effectiveSiteId
// правила устройства равен текущей площадке устройства, и перечень
// правил сужается по ней на сервере: участнику с ролью только на
// площадке А видны правила устройств А, а запрос площадки Б отдаёт пустой
// перечень, а не правила Б. Перенос устройства на Б (событие
// device.binding.changed) уводит его правило из области действия А.
func TestServe_FR57_RulesInheritDeviceSite(t *testing.T) {
	a, base := startApp(t)
	orgID, ownerToken := createOrgWithToken(t, a, base, uuid.New())
	org := base + "/api/v1/organizations/" + orgID
	allowSites(t, a, orgID, 2)
	siteA := createSiteAPI(t, org, ownerToken, "Корпус А")
	siteB := createSiteAPI(t, org, ownerToken, "Корпус Б")
	devA := placedDevice(t, orgID, org, ownerToken, "FR57-A", siteA)
	devB := placedDevice(t, orgID, org, ownerToken, "FR57-B", siteB)
	rule := func(device string) string {
		status, body := bearer(t, http.MethodPost, org+"/rules", ownerToken,
			`{"scope":"device","deviceId":"`+device+`","metric":"co2Ppm","operator":"gt","value":1000}`)
		require.Equal(t, http.StatusCreated, status, body)
		var r map[string]any
		require.NoError(t, json.Unmarshal([]byte(body), &r))
		assert.NotNil(t, r["effectiveSiteId"], "площадка правила — площадка устройства: %s", body)
		id, _ := r["id"].(string) //nolint:errcheck // пустое значение уронит проверки ниже
		return id
	}
	ruleA, ruleB := rule(devA), rule(devB)

	engineer, token := joinWithToken(t, a, base, orgID, ownerToken, "viewer")
	status, body := bearer(t, http.MethodPatch, org+"/members/"+engineer.String(), ownerToken, `{"role":"none"}`)
	require.Equal(t, http.StatusOK, status, body)
	status, body = bearer(t, http.MethodPut, org+"/sites/"+siteA+"/members/"+engineer.String(), ownerToken, `{"role":"viewer"}`)
	require.Equal(t, http.StatusOK, status, body)

	status, body = bearer(t, http.MethodGet, org+"/rules", token, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, map[string]string{ruleA: siteA}, ruleItems(t, body), "только правила площадки А")
	status, body = bearer(t, http.MethodGet, org+"/rules?siteIds="+siteB, token, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Empty(t, ruleItems(t, body), "отбор чужой площадки — пусто, а не её правила")
	status, body = bearer(t, http.MethodGet, org+"/rules?siteIds="+siteB, ownerToken, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, map[string]string{ruleB: siteB}, ruleItems(t, body), "владельцу — отбор как в запросе")
	status, body = bearer(t, http.MethodGet, org+"/alerts", token, "")
	assert.Equal(t, http.StatusOK, status, "журнал тревог доступен роли площадки: %s", body)
	status, body = bearer(t, http.MethodGet, org+"/notifications/log", token, "")
	assert.Equal(t, http.StatusOK, status, "журнал доставки доступен роли площадки: %s", body)

	// Перенос устройства А на Б — правило уходит из области действия А.
	status, body = bearer(t, http.MethodPut, org+"/devices/"+devA+"/site", ownerToken, `{"siteId":"`+siteB+`"}`)
	require.Equal(t, http.StatusOK, status, body)
	require.Eventually(t, func() bool {
		_, body := bearer(t, http.MethodGet, org+"/rules", token, "")
		return len(ruleItems(t, body)) == 0
	}, 15*time.Second, 100*time.Millisecond, "правило перенесённого устройства осталось в области действия А")
	status, body = bearer(t, http.MethodGet, org+"/rules/"+ruleA, ownerToken, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"effectiveSiteId":"`+siteB+`"`)
}
