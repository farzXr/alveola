//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// usageWarning — элемент warnings ответа getUsage.
type usageWarning struct {
	Resource  string  `json:"resource"`
	Current   int     `json:"current"`
	Limit     int     `json:"limit"`
	Exhausted bool    `json:"exhausted"`
	Util      float64 `json:"utilization"`
}

// US-202 и US-214 (отображение): организация пробного тарифа — 5
// устройств, 3 пользователя. Четыре привязанных устройства — 80 % предела:
// предупреждение без блокировки (пятое устройство регистрируется);
// владелец и два участника — предел пользователей достигнут (exhausted).
// Отчёт видит любая роль организации (наблюдатель — тоже).
func TestServe_US202_UsageDisplay(t *testing.T) {
	a, base := startApp(t)
	owner := uuid.New()
	orgID, ownerToken := createOrgWithToken(t, a, base, owner)
	// Первый запрос владельца с подтверждённым адресом переводит
	// организацию в пробный период (R0.4.3): до него она устройств не
	// принимает.
	joinWithToken(t, a, base, orgID, ownerToken, "viewer")
	_, viewerToken := joinWithToken(t, a, base, orgID, ownerToken, "viewer")
	for i := range 4 {
		require.NoError(t, run(context.Background(), []string{"device", "register",
			"--tenant", orgID, "--serial", fmt.Sprintf("US202-%d", i)}, io.Discard))
	}
	usage := base + "/api/v1/organizations/" + orgID + "/usage"

	var report struct {
		Plan        string         `json:"plan"`
		DeviceCount int            `json:"deviceCount"`
		DeviceLimit int            `json:"deviceLimit"`
		UserCount   int            `json:"userCount"`
		UserLimit   int            `json:"userLimit"`
		SiteCount   int            `json:"siteCount"`
		SiteLimit   int            `json:"siteLimit"`
		Retention   int            `json:"historyRetentionDays"`
		Warnings    []usageWarning `json:"warnings"`
	}
	// Занятое устройствами считает проекция device.binding.changed
	// (R2.5.5): отчёт видит устройство с событием.
	var status int
	var body string
	require.Eventually(t, func() bool {
		status, body = bearer(t, http.MethodGet, usage, viewerToken, "")
		require.Equal(t, http.StatusOK, status, body)
		require.NoError(t, json.Unmarshal([]byte(body), &report))
		return report.DeviceCount == 4
	}, 10*time.Second, 100*time.Millisecond, "занятое устройствами по событию привязки")
	assert.Equal(t, "trial", report.Plan)
	assert.Equal(t, [2]int{4, 5}, [2]int{report.DeviceCount, report.DeviceLimit})
	assert.Equal(t, [2]int{3, 3}, [2]int{report.UserCount, report.UserLimit})
	assert.Equal(t, [2]int{0, 1}, [2]int{report.SiteCount, report.SiteLimit})
	assert.Equal(t, 14, report.Retention)
	assert.Equal(t, []usageWarning{
		{Resource: "devices", Current: 4, Limit: 5, Exhausted: false, Util: 0.8},
		{Resource: "users", Current: 3, Limit: 3, Exhausted: true, Util: 1},
	}, report.Warnings)

	// Предупреждение не блокирует: пятое устройство регистрируется.
	require.NoError(t, run(context.Background(), []string{"device", "register",
		"--tenant", orgID, "--serial", "US202-5"}, io.Discard))
	require.Eventually(t, func() bool {
		status, body = bearer(t, http.MethodGet, usage, ownerToken, "")
		require.Equal(t, http.StatusOK, status, body)
		require.NoError(t, json.Unmarshal([]byte(body), &report))
		return report.DeviceCount == 5
	}, 10*time.Second, 100*time.Millisecond, "пятое устройство в отчёте")
	assert.Equal(t, usageWarning{Resource: "devices", Current: 5, Limit: 5, Exhausted: true, Util: 1}, report.Warnings[0])
}
