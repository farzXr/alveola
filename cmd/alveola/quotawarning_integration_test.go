//go:build integration

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// R1.6.5 (FR-12; 14-pricing-model.md, раздел 4) сквозь процесс serve:
// «Owner получает письмо при достижении 80 % предела устройств, правил
// или пользователей». Пробный тариф — 3 правила на устройство: первые два
// письма не дают (67 %), третье правило — 3 из 3 — переводит занятое
// через порог: владелец получает одно письмо с ресурсом, занятым и
// пределом (событие rules.outbox → notification.quota → Mailpit).
func TestServe_QuotaWarningEmail(t *testing.T) {
	a, base := startApp(t)
	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	org := base + "/api/v1/organizations/" + orgID
	// Первый запрос с подтверждённым адресом переводит организацию из
	// PENDING_VERIFICATION в пробный период (R0.4.3): иначе устройства не
	// принимаются.
	status, _, body := apiCall(t, http.MethodGet, org+"/devices", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	deviceID := registerDevice(t, orgID, "R165-1")
	for i := range 3 {
		status, _, body := apiCall(t, http.MethodPost, org+"/rules", token,
			`{"scope":"device","deviceId":"`+deviceID+`","metric":"co2Ppm","operator":"gt","value":`+[]string{"1000", "1200", "1500"}[i]+`}`, "")
		require.Equal(t, http.StatusCreated, status, body)
	}
	to := owner.String() + "@example.test"
	msgs := a.mail.WaitFor(t, to, 1, 30*time.Second)
	require.Len(t, msgs, 1)
	assert.Equal(t, "[Alveola] «Гимназия № 1»: занято 3 из 3 — правила на устройство", msgs[0].Subject)
	text, err := a.mail.Text(t.Context(), msgs[0].ID)
	require.NoError(t, err)
	assert.Contains(t, text, "Устройство: "+deviceID)
	time.Sleep(2 * time.Second) // второе письмо, если бы оно было, успело бы прийти
	again, err := a.mail.Search(t.Context(), "to:"+to)
	require.NoError(t, err)
	assert.Len(t, again, 1, "одно письмо на одно пересечение порога")
}
