//go:build integration

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// US-206: «Given у организации есть устройства, When Owner создаёт
// площадку "Корпус А" и закрепляет за ней устройства, Then устройства
// отображаются в её составе; When Owner пытается удалить площадку с
// закреплёнными устройствами, Then операция отклонена с перечнем
// устройств» (FR-53, FR-54, FR-59). Заодно — предел площадок пробного
// тарифа (одна, FR-11a): вторая площадка — 429 quota-exceeded; после
// открепления устройств площадка удаляется.
func TestServe_US206_SitesWithDevices(t *testing.T) {
	a, base := startApp(t)
	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	status, body := bearer(t, http.MethodGet, base+"/api/v1/me", token, "")
	require.Equal(t, http.StatusOK, status, body)
	org := base + "/api/v1/organizations/" + orgID

	status, body = bearer(t, http.MethodPost, org+"/sites", token, `{"name":"Корпус А","description":"Главное здание"}`)
	require.Equal(t, http.StatusCreated, status, body)
	var site map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &site))
	siteID, _ := site["siteId"].(string) //nolint:errcheck // пустое значение уронит проверки ниже
	require.NotEmpty(t, siteID)

	devices := []string{registerDevice(t, orgID, "US206-1"), registerDevice(t, orgID, "US206-2")}
	for _, d := range devices {
		status, body = bearer(t, http.MethodPut, org+"/devices/"+d+"/site", token, `{"siteId":"`+siteID+`"}`)
		require.Equal(t, http.StatusOK, status, body)
		assert.Contains(t, body, `"siteId":"`+siteID+`"`)
	}

	// Устройства — в составе площадки: число на карточке и перечне,
	// перечень устройств с фильтром по площадке. Число считает проекция
	// device.binding.changed (R2.5.5): оно появляется с событием.
	var list struct {
		Items []struct {
			SiteID      string `json:"siteId"`
			Name        string `json:"name"`
			DeviceCount int    `json:"deviceCount"`
		} `json:"items"`
	}
	require.Eventually(t, func() bool {
		status, body = bearer(t, http.MethodGet, org+"/sites", token, "")
		require.Equal(t, http.StatusOK, status, body)
		require.NoError(t, json.Unmarshal([]byte(body), &list))
		return len(list.Items) == 1 && list.Items[0].DeviceCount == 2
	}, 10*time.Second, 100*time.Millisecond, "число устройств площадки по событию привязки")
	require.Len(t, list.Items, 1)
	assert.Equal(t, "Корпус А", list.Items[0].Name)
	assert.Equal(t, 2, list.Items[0].DeviceCount)
	status, body = bearer(t, http.MethodGet, org+"/devices?siteIds="+siteID, token, "")
	require.Equal(t, http.StatusOK, status, body)
	for _, d := range devices {
		assert.Contains(t, body, d)
	}

	// Удаление площадки с устройствами — 409 с перечнем устройств.
	status, body = bearer(t, http.MethodDelete, org+"/sites/"+siteID, token, "")
	require.Equal(t, http.StatusConflict, status, body)
	var conflict struct {
		Type               string `json:"type"`
		BlockingReferences []struct {
			ResourceType string `json:"resourceType"`
			ResourceID   string `json:"resourceId"`
		} `json:"blockingReferences"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &conflict))
	assert.Equal(t, "https://api.alveola.ru/problems/site-not-empty", conflict.Type)
	var blocking []string
	for _, r := range conflict.BlockingReferences {
		assert.Equal(t, "device", r.ResourceType)
		blocking = append(blocking, r.ResourceID)
	}
	assert.ElementsMatch(t, devices, blocking)

	// Предел площадок пробного тарифа — одна.
	status, body = bearer(t, http.MethodPost, org+"/sites", token, `{"name":"Корпус Б"}`)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Contains(t, body, `"resource":"sites"`)

	// Переименование с версией.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, org+"/sites/"+siteID, nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	etag := resp.Header.Get("ETag")
	require.NoError(t, resp.Body.Close())
	require.NotEmpty(t, etag)
	status, body = patchIfMatch(t, org+"/sites/"+siteID, token, etag, `{"name":"Корпус А1"}`)
	require.Equal(t, http.StatusOK, status, body)
	status, body = patchIfMatch(t, org+"/sites/"+siteID, token, etag, `{"name":"Корпус А2"}`)
	assert.Equal(t, http.StatusPreconditionFailed, status, "версия устарела: %s", body)

	// После открепления устройств площадка удаляется.
	for _, d := range devices {
		status, body = bearer(t, http.MethodDelete, org+"/devices/"+d+"/site", token, "")
		require.Equal(t, http.StatusOK, status, body)
		assert.Contains(t, body, `"siteId":null`)
	}
	status, body = bearer(t, http.MethodDelete, org+"/sites/"+siteID, token, "")
	require.Equal(t, http.StatusNoContent, status, body)
	status, _ = bearer(t, http.MethodGet, org+"/sites/"+siteID, token, "")
	assert.Equal(t, http.StatusNotFound, status)
}

// patchIfMatch — PATCH с If-Match и ключом идемпотентности.
func patchIfMatch(t *testing.T, url, token, ifMatch, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPatch, url, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", uuid.NewString())
	req.Header.Set("If-Match", ifMatch)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // тест
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(raw)
}
