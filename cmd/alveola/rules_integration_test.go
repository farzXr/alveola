//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// apiCall — запрос с токеном, ключом идемпотентности и необязательным
// If-Match; возвращает код, заголовки и тело.
func apiCall(t *testing.T, method, rawURL, token, body, ifMatch string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, rawURL, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	if method != http.MethodGet {
		req.Header.Set("Idempotency-Key", uuid.NewString())
	}
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // тест
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, string(raw)
}

// registerDevice — устройство организации orgID служебной регистрацией
// (R0.3.2) и пароль MQTT для него (alveola device token).
func registerDevice(t *testing.T, orgID, serial string) (deviceID, password string) {
	t.Helper()
	ctx := context.Background()
	var out strings.Builder
	require.NoError(t, run(ctx, []string{"device", "register", "--tenant", orgID, "--serial", serial}, &out))
	deviceID = field(t, out.String(), "device_id")
	out.Reset()
	require.NoError(t, run(ctx, []string{"device", "token", "--id", deviceID}, &out))
	return deviceID, field(t, out.String(), "password")
}

// adminWithCO2Rule — участник ADMIN организации служебного создания
// tenantID (у такой организации владельца нет, поэтому строка
// tenants.users — прямой записью; право device.manage проверяется по роли
// участника, R0.4.3) и правило устройства deviceID «CO₂ > 1000 ppm» со
// срабатыванием на первом показании, созданное им через клиентский API
// (R0.7.1). Возвращает токен участника.
func adminWithCO2Rule(t *testing.T, a addrs, tenantID, deviceID string) string {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	user := uuid.New()
	_, err = conn.Exec(t.Context(), `
		INSERT INTO tenants.users (user_id, tenant_id, idp_subject_id, email, org_role, status)
		VALUES ($1, $2, $3, $4, 'ADMIN', 'ACTIVE')`, user, tenantID, user.String(), user.String()+"@example.test")
	require.NoError(t, err)
	token := a.idp.Token(t, user, uuid.MustParse(tenantID))
	status, _, body := apiCall(t, http.MethodPost, "http://"+a.public+"/api/v1/organizations/"+tenantID+"/rules", token,
		`{"scope":"device","deviceId":"`+deviceID+`","metric":"co2Ppm","operator":"gt","value":1000,"forDurationSec":0}`, "")
	require.Equal(t, http.StatusCreated, status, body)
	return token
}

// US-501: «Given устройство привязано, When Admin задаёт правило
// co2_ppm > 1000, Then правило сохраняется и применяется к последующей
// телеметрии». Сквозь процесс serve: владелец создаёт правило (201),
// читает его с версией (ETag), изменяет с If-Match (200) и по устаревшей
// версии (412); четвёртое правило устройства на пробном тарифе — 429
// quota-exceeded с ресурсом rules (FR-24, Р-11), отчёт об использовании
// показывает занятое правилами; другая организация правило не видит и не
// меняет (404, как несуществующее — шаг 2 набора изоляции); показание
// устройства выше порога даёт тревогу по этому правилу со снимком
// изменённой критичности; удалённое правило не читается (FR-52), а его
// открытая тревога закрыта основанием RULE_DELETED (R0.7.3).
func TestServe_US501_ThresholdRule(t *testing.T) {
	a, base := startApp(t)
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, io.Discard))
	orgID, token := createOrgWithToken(t, a, base, uuid.New())
	org := base + "/api/v1/organizations/" + orgID
	// Первый запрос владельца с подтверждённым адресом переводит
	// организацию в пробный период (R0.4.3).
	status, _, body := apiCall(t, http.MethodGet, org+"/devices", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	deviceID, password := registerDevice(t, orgID, "US501-1")
	// Подписчик MQTT подключается в фоне после старта.
	time.Sleep(2 * time.Second)

	status, h, body := apiCall(t, http.MethodPost, org+"/rules", token,
		`{"scope":"device","deviceId":"`+deviceID+`","metric":"co2Ppm","operator":"gt","value":1000,"forDurationSec":0}`, "")
	require.Equal(t, http.StatusCreated, status, body)
	var created map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	ruleID, _ := created["id"].(string) //nolint:errcheck // пустой идентификатор уронит проверки ниже
	assert.Equal(t, "/api/v1/organizations/"+orgID+"/rules/"+ruleID, h.Get("Location"))
	assert.Equal(t, float64(900), created["repeatIntervalSec"], "период по умолчанию")
	assert.Equal(t, "warning", created["severity"], "критичность по умолчанию")

	rule := org + "/rules/" + ruleID
	status, h, body = apiCall(t, http.MethodGet, rule, token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	etag := h.Get("ETag")
	require.NotEmpty(t, etag)
	status, h, body = apiCall(t, http.MethodPatch, rule, token, `{"severity":"critical"}`, etag)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"severity":"critical"`)
	assert.NotEqual(t, etag, h.Get("ETag"))
	status, _, body = apiCall(t, http.MethodPatch, rule, token, `{"value":900}`, etag)
	require.Equal(t, http.StatusPreconditionFailed, status, "изменение по устаревшей версии: %s", body)

	for _, metric := range []string{"temperatureC", "humidityPct"} {
		status, _, body = apiCall(t, http.MethodPost, org+"/rules", token,
			`{"scope":"device","deviceId":"`+deviceID+`","metric":"`+metric+`","operator":"gt","value":30}`, "")
		require.Equal(t, http.StatusCreated, status, body)
	}
	status, _, body = apiCall(t, http.MethodPost, org+"/rules", token,
		`{"scope":"device","deviceId":"`+deviceID+`","metric":"aqi","operator":"gt","value":150}`, "")
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Equal(t, map[string]any{"resource": "rules", "current": float64(3), "limit": float64(3)},
		problemBody(t, body)["quota"], "предел пробного тарифа — 3 правила на устройство")

	status, _, body = apiCall(t, http.MethodGet, org+"/usage", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"maxRulesOnSingleDevice":3`)
	assert.Contains(t, body, `"totalRuleCount":3`)

	// Другая организация: правило не видно и не меняется (404, как
	// несуществующее).
	otherID, otherToken := createOrgWithToken(t, a, base, uuid.New())
	other := base + "/api/v1/organizations/" + otherID + "/rules/"
	for _, op := range []struct{ method, body string }{
		{http.MethodGet, ""}, {http.MethodPatch, `{"value":5000}`}, {http.MethodDelete, ""},
	} {
		fs, _, foreign := apiCall(t, op.method, other+ruleID, otherToken, op.body, `"x"`)
		ms, _, missing := apiCall(t, op.method, other+uuid.NewString(), otherToken, op.body, `"x"`)
		require.Equal(t, http.StatusNotFound, fs, foreign)
		require.Equal(t, http.StatusNotFound, ms, missing)
		assert.Equal(t, problemBody(t, missing), problemBody(t, foreign), op.method)
	}

	// Правило применяется к последующей телеметрии.
	publish := deviceClient(t, deviceID, password)
	require.Equal(t, byte(0), publish(`{"co2_ppm":1200,"temperature_c":22,"humidity_pct":45}`))
	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	require.Eventually(t, func() bool {
		var n int
		return conn.QueryRow(t.Context(), `
			SELECT count(*) FROM rules.alerts
			WHERE rule_id = $1 AND state = 'FIRING' AND severity = 'CRITICAL' AND threshold = 1000 AND value = 1200`,
			ruleID).Scan(&n) == nil && n == 1
	}, 20*time.Second, 200*time.Millisecond, "тревога по правилу — со снимком изменённой критичности")

	status, _, body = apiCall(t, http.MethodDelete, rule, token, "", "")
	require.Equal(t, http.StatusNoContent, status, body)
	status, _, _ = apiCall(t, http.MethodGet, rule, token, "", "")
	assert.Equal(t, http.StatusNotFound, status, "удалённое правило не читается")
	// Открытая тревога удалённого правила закрыта основанием RULE_DELETED
	// (R0.7.3).
	status, _, body = apiCall(t, http.MethodGet, org+"/alerts?deviceId="+deviceID, token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"state":"resolved"`)
	assert.Contains(t, body, `"resolution":"ruleDeleted"`)
	status, _, body = apiCall(t, http.MethodGet, org+"/rules?deviceId="+deviceID, token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	var list struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	assert.Len(t, list.Items, 2)
}
