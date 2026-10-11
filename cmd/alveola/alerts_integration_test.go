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

// US-502: «Given телеметрия нарушает активное правило и прошла валидацию
// принадлежности устройства организации, When она обработана Monitoring
// & Rules, Then публикуется событие AlertTriggered не позднее целевой
// задержки». US-508 и TC-FR22c-01: alert_id в AlertTriggered, в ответе
// API и в журнале доставки — один и тот же, его присвоил Monitoring &
// Rules. Сквозь процесс serve: правило «температура ≥ 22.4» срабатывает
// на показании 22.4 (значение float32 сравнивается десятичным числом
// устройства, R0.7.2) с одним наблюдением гистограммы задержки в
// корзине до 5 с (NFR-PERF-1); показание отвязанного устройства валидацию
// не проходит — ни события telemetry.validated, ни тревоги (FR-22).
func TestServe_US502_US508_AlertFromValidatedReading(t *testing.T) {
	a, base := startApp(t)
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, io.Discard))
	orgID, token := createOrgWithToken(t, a, base, uuid.New())
	org := base + "/api/v1/organizations/" + orgID
	status, _, body := apiCall(t, http.MethodGet, org+"/devices", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	deviceID, password := registerDevice(t, orgID, "US502-1")
	unboundID, unboundPassword := registerDevice(t, orgID, "US502-2")
	time.Sleep(2 * time.Second) // подписчик MQTT подключается в фоне

	for _, d := range []string{deviceID, unboundID} {
		status, _, body = apiCall(t, http.MethodPost, org+"/rules", token,
			`{"scope":"device","deviceId":"`+d+`","metric":"temperatureC","operator":"gte","value":22.4,"forDurationSec":0}`, "")
		require.Equal(t, http.StatusCreated, status, body)
	}
	status, _, body = apiCall(t, http.MethodDelete, org+"/devices/"+unboundID, token, "", "")
	require.Equal(t, http.StatusOK, status, "отвязка второго устройства: %s", body)

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()

	publish := deviceClient(t, deviceID, password)
	require.Equal(t, byte(0), publish(`{"co2_ppm":600,"temperature_c":22.4,"humidity_pct":45}`))
	var alertID string
	require.Eventually(t, func() bool {
		return conn.QueryRow(t.Context(), `
			SELECT payload->>'alert_id' FROM rules.outbox
			WHERE event_type = 'alveola.alert.v1.AlertTriggered' AND payload->'payload'->>'device_id' = $1
			  AND published_at IS NOT NULL`, deviceID).Scan(&alertID) == nil
	}, 20*time.Second, 200*time.Millisecond, "AlertTriggered опубликован: 22.4 ≥ 22.4")
	var value, threshold float64
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT (payload->'payload'->>'value')::float8, (payload->'payload'->>'threshold')::float8 FROM rules.outbox
		WHERE payload->>'alert_id' = $1`, alertID).Scan(&value, &threshold))
	assert.InDelta(t, 22.4, value, 0, "значение — без хвоста float32")
	assert.InDelta(t, 22.4, threshold, 0)

	// Тот же alert_id — в API (журнал и карточка) и в журнале доставки.
	status, _, body = apiCall(t, http.MethodGet, org+"/alerts?deviceId="+deviceID, token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	var list struct {
		Items []struct {
			ID    string  `json:"id"`
			Value float64 `json:"value"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Items, 1)
	assert.Equal(t, alertID, list.Items[0].ID)
	assert.InDelta(t, 22.4, list.Items[0].Value, 0)
	status, _, body = apiCall(t, http.MethodGet, org+"/alerts/"+alertID, token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"value":22.4`)
	require.Eventually(t, func() bool {
		var n int
		return conn.QueryRow(t.Context(), `
			SELECT count(*) FROM notifications.notification_deliveries WHERE alert_id = $1 AND status = 'SENT'`,
			alertID).Scan(&n) == nil && n == 1
	}, 20*time.Second, 200*time.Millisecond, "журнал доставки — с alert_id, присвоенным Monitoring & Rules")

	// Целевая задержка (NFR-PERF-1): одно наблюдение сквозной гистограммы,
	// в корзине до 5 с.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+a.ops+"/metrics", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	metrics, err := io.ReadAll(resp.Body)
	require.NoError(t, resp.Body.Close())
	require.NoError(t, err)
	assert.Regexp(t, `(?m)^alveola_pipeline_alert_latency_seconds_bucket\{[^}]*le="5"[^}]*\} 1$`, string(metrics))

	// Показание отвязанного устройства: валидацию принадлежности не
	// проходит, в поток telemetry.validated не попадает, тревоги нет.
	publishUnbound := deviceClient(t, unboundID, unboundPassword)
	require.Equal(t, byte(0), publishUnbound(`{"co2_ppm":600,"temperature_c":30,"humidity_pct":45}`))
	// Проверка — в цикле этой горутины, а не assert.Never: Never вызывает
	// условие в своей горутине и может оставить запрос на соединении в
	// полёте после возврата, а соединение pgx не допускает параллельных
	// запросов и закрывается отложенным вызовом.
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		var events, alerts int
		require.NoError(t, conn.QueryRow(t.Context(), `
			SELECT count(*) FROM ingestion.outbox WHERE payload->>'device_id' = $1`, unboundID).Scan(&events))
		require.NoError(t, conn.QueryRow(t.Context(), `
			SELECT count(*) FROM rules.alerts WHERE device_id = $1`, unboundID).Scan(&alerts))
		require.Zero(t, events+alerts, "непроверенное показание не оценивается (FR-22)")
	}
}
