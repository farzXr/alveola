//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// activityItem — запись журнала действий организации в ответе
// listActivityLog.
type activityItem struct {
	ActorType        string    `json:"actorType"`
	ActorID          string    `json:"actorId"`
	ActorDisplayName *string   `json:"actorDisplayName"`
	Action           string    `json:"action"`
	TargetType       string    `json:"targetType"`
	TargetID         string    `json:"targetId"`
	ReasonCode       *string   `json:"reasonCode"`
	OccurredAt       time.Time `json:"occurredAt"`
}

// US-705, TC-FR35a-01…03: «Given организация на тарифе с журналом
// действий, When Owner открывает его, Then видны действия участников и
// автоматики с указанием актора, объекта и времени; действия сотрудников
// платформы в этот журнал не входят». Сквозь процесс serve: владелец
// приглашает участника, назначает ему роль, заказывает выгрузку данных,
// создаёт правило, подтверждает тревогу по нему и удаляет правило —
// открытую тревогу закрывает автоматика (RULE_DELETED); сотрудник
// платформы блокирует и разблокирует организацию. В журнале — шесть
// действий владельца и закрытие тревоги автоматикой, новые первыми; ни
// одной записи сотрудника; отбор по виду действия; участнику с ролью
// operator журнал недоступен (403), на тарифе Basic — 403
// plan-feature-unavailable; запись журнала хранится по сроку тарифа.
func TestServe_US705_ActivityLog(t *testing.T) {
	a, base := startApp(t)
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, io.Discard))
	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	setPlan(t, a, orgID, "PRO")
	org := base + "/api/v1/organizations/" + orgID

	member, memberToken := joinWithToken(t, a, base, orgID, token, "viewer")
	status, body := bearer(t, http.MethodPatch, org+"/members/"+member.String(), token, `{"role":"operator"}`)
	require.Equal(t, http.StatusOK, status, body)
	status, _, body = apiCall(t, http.MethodPost, org+"/data-requests", token, `{"kind":"export"}`, "")
	require.Equal(t, http.StatusAccepted, status, body)

	deviceID := registerDevice(t, orgID, "US705-1")
	time.Sleep(2 * time.Second) // подписчик MQTT подключается в фоне
	status, h, body := apiCall(t, http.MethodPost, org+"/rules", token,
		`{"scope":"device","deviceId":"`+deviceID+`","metric":"co2Ppm","operator":"gt","value":1000,"forDurationSec":0}`, "")
	require.Equal(t, http.StatusCreated, status, body)
	ruleURL := base + h.Get("Location")
	require.Equal(t, byte(0), deviceClient(t, deviceID)(`{"co2_ppm":1500,"temperature_c":22,"humidity_pct":45}`))

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	var alertID string
	require.Eventually(t, func() bool {
		return conn.QueryRow(t.Context(), `SELECT alert_id::text FROM rules.alerts WHERE device_id = $1`, deviceID).
			Scan(&alertID) == nil
	}, 20*time.Second, 200*time.Millisecond, "тревога по правилу")
	status, _, body = apiCall(t, http.MethodPost, org+"/alerts/"+alertID+"/ack", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	status, _, body = apiCall(t, http.MethodDelete, ruleURL, token, "", "")
	require.Equal(t, http.StatusNoContent, status, body)

	// Действия сотрудника платформы — в журнале операторов, не здесь.
	staff := a.idp.StaffToken(t, uuid.NewString())
	console := "http://" + a.support + "/api/v1/support/organizations/" + orgID
	status, body = bearer(t, http.MethodPost, console+"/block", staff, `{"reason":"проверка журнала организации"}`)
	require.Equal(t, http.StatusOK, status, body)
	status, body = bearer(t, http.MethodPost, console+"/unblock", staff, `{"reason":"проверка завершена"}`)
	require.Equal(t, http.StatusOK, status, body)

	want := []string{"member.invited", "role.granted", "data_export.requested", "rule.created", "alert.acknowledged",
		"rule.deleted", "alert.resolved"}
	var page struct {
		Items []activityItem `json:"items"`
	}
	require.Eventually(t, func() bool {
		status, _, body = apiCall(t, http.MethodGet, org+"/audit-log", token, "", "")
		return status == http.StatusOK && json.Unmarshal([]byte(body), &page) == nil && len(page.Items) == len(want)
	}, 30*time.Second, 300*time.Millisecond, "журнал организации: %d %s", status, body)

	got := map[string]activityItem{}
	for i, e := range page.Items {
		got[e.Action] = e
		if i > 0 {
			// Время, а не строки: RFC 3339 в JSON без хвостовых нулей
			// дробной части («.98Z» короче «.989Z») строками не сравнивается.
			assert.False(t, page.Items[i-1].OccurredAt.Before(e.OccurredAt), "новые записи первыми")
		}
		assert.False(t, e.OccurredAt.IsZero())
	}
	for _, action := range want {
		e, ok := got[action]
		require.True(t, ok, "в журнале нет %s: %s", action, body)
		if action == "alert.resolved" {
			assert.Equal(t, "system", e.ActorType, "закрытие тревоги удалённого правила — автоматика")
			assert.Equal(t, "monitoring", e.ActorID)
			require.NotNil(t, e.ReasonCode)
			assert.Equal(t, "RULE_DELETED", *e.ReasonCode)
			continue
		}
		assert.Equal(t, "user", e.ActorType, action)
		assert.Equal(t, owner.String(), e.ActorID, "субъект — владелец: %s", action)
	}
	assert.Equal(t, "member", got["role.granted"].TargetType)
	assert.Equal(t, member.String(), got["role.granted"].TargetID)
	assert.Equal(t, "invitation", got["member.invited"].TargetType)
	assert.Equal(t, "data_request", got["data_export.requested"].TargetType)
	assert.Equal(t, "alert", got["alert.acknowledged"].TargetType)
	assert.Equal(t, alertID, got["alert.acknowledged"].TargetID)
	assert.NotContains(t, body, "platformOperator")

	status, _, body = apiCall(t, http.MethodGet, org+"/audit-log?action=rule.created", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	require.NoError(t, json.Unmarshal([]byte(body), &page))
	require.Len(t, page.Items, 1)
	assert.Equal(t, "rule.created", page.Items[0].Action)

	// Журнал — только владельцу (SA/10).
	status, _, body = apiCall(t, http.MethodGet, org+"/audit-log", memberToken, "", "")
	assert.Equal(t, http.StatusForbidden, status, body)

	// Срок хранения — срок истории тарифа на момент записи (пробный).
	var days float64
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT min(extract(epoch FROM expires_at - occurred_at) / 86400) FROM audit.activity_log WHERE tenant_id = $1`,
		orgID).Scan(&days))
	assert.Positive(t, days)

	// Тариф без журнала — 403 plan-feature-unavailable. Состояние
	// организации Gateway кэширует (tenantctx, 5 минут); блокировка и
	// снятие блокировки сотрудником кэш сбрасывают.
	setPlan(t, a, orgID, "BASIC")
	status, body = bearer(t, http.MethodPost, console+"/block", staff, `{"reason":"смена тарифа в тесте"}`)
	require.Equal(t, http.StatusOK, status, body)
	status, body = bearer(t, http.MethodPost, console+"/unblock", staff, `{"reason":"смена тарифа в тесте"}`)
	require.Equal(t, http.StatusOK, status, body)
	status, _, body = apiCall(t, http.MethodGet, org+"/audit-log", token, "", "")
	assert.Equal(t, http.StatusForbidden, status, body)
	assert.Contains(t, body, "plan-feature-unavailable")
}
