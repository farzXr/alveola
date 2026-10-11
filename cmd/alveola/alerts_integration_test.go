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
	deviceID := registerDevice(t, orgID, "US502-1")
	unboundID := registerDevice(t, orgID, "US502-2")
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

	publish := deviceClient(t, deviceID)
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
	publishUnbound := deviceClient(t, unboundID)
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

// US-602: «Given тревога активна, When Operator нажимает «Подтвердить»,
// Then тревога помечена acknowledged, событие доходит до Notifications и
// запланированные напоминания по ней отменяются». Сквозь процесс serve:
// тревога по правилу с периодом напоминания 300 с — задание напоминания
// запланировано; подтверждение (200) — состояние acknowledged с
// подтвердившим, задание отменено, AlertStateChanged доставлен
// потребителю notification.alerts; повтор — 200 с той же тревогой;
// другая организация подтвердить не может (404, как несуществующую).
func TestServe_US602_AcknowledgeAlert(t *testing.T) {
	a, base := startApp(t)
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, io.Discard))
	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	org := base + "/api/v1/organizations/" + orgID
	status, _, body := apiCall(t, http.MethodGet, org+"/devices", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	deviceID := registerDevice(t, orgID, "US602-1")
	time.Sleep(2 * time.Second) // подписчик MQTT подключается в фоне
	status, _, body = apiCall(t, http.MethodPost, org+"/rules", token,
		`{"scope":"device","deviceId":"`+deviceID+`","metric":"co2Ppm","operator":"gt","value":1000,"forDurationSec":0,"repeatIntervalSec":300}`, "")
	require.Equal(t, http.StatusCreated, status, body)

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	publish := deviceClient(t, deviceID)
	require.Equal(t, byte(0), publish(`{"co2_ppm":1500,"temperature_c":22,"humidity_pct":45}`))
	var alertID, jobState string
	require.Eventually(t, func() bool {
		return conn.QueryRow(t.Context(), `
			SELECT a.alert_id::text, j.state::text FROM rules.alerts a
			JOIN rules.river_job j ON j.args->>'alert_id' = a.alert_id::text
			WHERE a.device_id = $1 AND j.kind = 'monitoring_alert_repeat'`, deviceID).Scan(&alertID, &jobState) == nil
	}, 20*time.Second, 200*time.Millisecond, "тревога и запланированное напоминание")
	assert.Equal(t, "scheduled", jobState)

	ack := org + "/alerts/" + alertID + "/ack"
	status, _, body = apiCall(t, http.MethodPost, ack, token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"state":"acknowledged"`)
	assert.Contains(t, body, `"acknowledgedByUserId":"`+owner.String()+`"`)
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT state::text FROM rules.river_job WHERE kind = 'monitoring_alert_repeat' AND args->>'alert_id' = $1`,
		alertID).Scan(&jobState))
	assert.Equal(t, "cancelled", jobState, "запланированное напоминание отменено")
	require.Eventually(t, func() bool {
		var n int
		return conn.QueryRow(t.Context(), `
			SELECT count(*) FROM platform.bus_deliveries d JOIN rules.outbox o ON o.id = d.event_id
			WHERE d.consumer = 'notification.alerts' AND d.status = 'PROCESSED'
			  AND o.event_type = 'alveola.alert.v1.AlertStateChanged' AND o.relation_key = $1`, alertID).Scan(&n) == nil && n == 1
	}, 20*time.Second, 200*time.Millisecond, "AlertStateChanged доставлен потребителю Notifications")
	// Notifications запомнил подтверждение (SeqGuard, R0.8.4): переигранное
	// «сработала» с меньшим номером оповещения не даст.
	var progress string
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT p.state || ':' || (p.last_seq = a.seq)::text FROM notifications.alert_progress p
		JOIN rules.alerts a ON a.alert_id = p.alert_id WHERE p.alert_id = $1`, alertID).Scan(&progress))
	assert.Equal(t, "ACKNOWLEDGED:true", progress, "последний обработанный номер — номер события подтверждения")

	status, _, body = apiCall(t, http.MethodPost, ack, token, "", "")
	require.Equal(t, http.StatusOK, status, "повторное подтверждение: %s", body)
	assert.Contains(t, body, `"acknowledgedByUserId":"`+owner.String()+`"`)

	otherID, otherToken := createOrgWithToken(t, a, base, uuid.New())
	other := base + "/api/v1/organizations/" + otherID + "/alerts/"
	fs, _, foreign := apiCall(t, http.MethodPost, other+alertID+"/ack", otherToken, "", "")
	ms, _, missing := apiCall(t, http.MethodPost, other+uuid.NewString()+"/ack", otherToken, "", "")
	require.Equal(t, http.StatusNotFound, fs, foreign)
	require.Equal(t, http.StatusNotFound, ms, missing)
	assert.Equal(t, problemBody(t, missing), problemBody(t, foreign))
}

// US-506: «Given тревога открыта, When Operator закрывает её с
// комментарием, Then тревога переходит в закрытое состояние, а состояние
// оценки правила сбрасывается — при продолжающемся нарушении создаётся
// новая тревога». Сквозь процесс serve: тревога по правилу с
// напоминанием через 300 с; закрытие без комментария — 400, с коротким —
// 422; с комментарием — 200, resolved с основанием manual, закрывшим и
// комментарием, задание напоминания отменено, состояния оценки нет,
// AlertStateChanged доставлен Notifications; карточка отдаёт закрывшего и
// комментарий; повторное закрытие — 409. Следующее показание выше порога
// — новая тревога (TC-FR22d-01).
func TestServe_US506_ManualResolve(t *testing.T) {
	a, base := startApp(t)
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, io.Discard))
	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	org := base + "/api/v1/organizations/" + orgID
	status, _, body := apiCall(t, http.MethodGet, org+"/devices", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	deviceID := registerDevice(t, orgID, "US506-1")
	time.Sleep(2 * time.Second) // подписчик MQTT подключается в фоне
	status, _, body = apiCall(t, http.MethodPost, org+"/rules", token,
		`{"scope":"device","deviceId":"`+deviceID+`","metric":"co2Ppm","operator":"gt","value":1000,"forDurationSec":0,"repeatIntervalSec":300}`, "")
	require.Equal(t, http.StatusCreated, status, body)

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	publish := deviceClient(t, deviceID)
	require.Equal(t, byte(0), publish(`{"co2_ppm":1500,"temperature_c":22,"humidity_pct":45}`))
	var alertID string
	require.Eventually(t, func() bool {
		return conn.QueryRow(t.Context(), `
			SELECT a.alert_id::text FROM rules.alerts a
			JOIN rules.river_job j ON j.args->>'alert_id' = a.alert_id::text
			WHERE a.device_id = $1 AND j.kind = 'monitoring_alert_repeat'`, deviceID).Scan(&alertID) == nil
	}, 20*time.Second, 200*time.Millisecond, "тревога и запланированное напоминание")

	resolve := org + "/alerts/" + alertID + "/resolve"
	status, _, body = apiCall(t, http.MethodPost, resolve, token, `{}`, "")
	require.Equal(t, http.StatusUnprocessableEntity, status, "без комментария: %s", body)
	status, _, body = apiCall(t, http.MethodPost, resolve, token, `{"comment":"ок"}`, "")
	require.Equal(t, http.StatusUnprocessableEntity, status, "комментарий короче трёх символов: %s", body)
	status, _, body = apiCall(t, http.MethodPost, resolve, token, `{"comment":"Помещение выведено из эксплуатации"}`, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"state":"resolved"`)
	assert.Contains(t, body, `"resolution":"manual"`)
	assert.Contains(t, body, `"resolvedByUserId":"`+owner.String()+`"`)
	assert.Contains(t, body, `"resolutionComment":"Помещение выведено из эксплуатации"`)

	var jobState string
	var states int
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT state::text FROM rules.river_job WHERE kind = 'monitoring_alert_repeat' AND args->>'alert_id' = $1`,
		alertID).Scan(&jobState))
	assert.Equal(t, "cancelled", jobState, "запланированное напоминание отменено")
	require.NoError(t, conn.QueryRow(t.Context(), `SELECT count(*) FROM rules.rule_eval_state WHERE device_id = $1`,
		deviceID).Scan(&states))
	assert.Zero(t, states, "состояние оценки правила сброшено")
	require.Eventually(t, func() bool {
		var n int
		return conn.QueryRow(t.Context(), `
			SELECT count(*) FROM platform.bus_deliveries d JOIN rules.outbox o ON o.id = d.event_id
			WHERE d.consumer = 'notification.alerts' AND d.status = 'PROCESSED'
			  AND o.event_type = 'alveola.alert.v1.AlertStateChanged' AND o.relation_key = $1`, alertID).Scan(&n) == nil && n == 1
	}, 20*time.Second, 200*time.Millisecond, "AlertStateChanged доставлен потребителю Notifications")

	status, _, body = apiCall(t, http.MethodGet, org+"/alerts/"+alertID, token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"resolutionComment":"Помещение выведено из эксплуатации"`)
	status, _, body = apiCall(t, http.MethodPost, resolve, token, `{"comment":"Повторное закрытие"}`, "")
	require.Equal(t, http.StatusConflict, status, body)

	require.Equal(t, byte(0), publish(`{"co2_ppm":1500,"temperature_c":22,"humidity_pct":45}`))
	require.Eventually(t, func() bool {
		var n int
		return conn.QueryRow(t.Context(), `
			SELECT count(*) FROM rules.alerts WHERE device_id = $1 AND state = 'FIRING' AND alert_id <> $2`,
			deviceID, alertID).Scan(&n) == nil && n == 1
	}, 20*time.Second, 200*time.Millisecond, "продолжающееся нарушение после ручного закрытия — новая тревога")
}

// R0.7.7 сквозь процесс serve: отвязка устройства через клиентский API
// (R0.5.4) — Device Runtime публикует device.status.changed (OFFLINE,
// DEVICE_UNBOUND), и Monitoring & Rules закрывает открытую тревогу
// устройства по правилу основанием DEVICE_UNBOUND — тревога не остаётся
// открытой навсегда и не напоминает об устройстве, которого в
// организации больше нет. Задание напоминания отменено.
func TestServe_DeviceUnbindClosesAlerts(t *testing.T) {
	a, base := startApp(t)
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, io.Discard))
	orgID, token := createOrgWithToken(t, a, base, uuid.New())
	org := base + "/api/v1/organizations/" + orgID
	status, _, body := apiCall(t, http.MethodGet, org+"/devices", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	deviceID := registerDevice(t, orgID, "R077-1")
	time.Sleep(2 * time.Second) // подписчик MQTT подключается в фоне
	status, _, body = apiCall(t, http.MethodPost, org+"/rules", token,
		`{"scope":"device","deviceId":"`+deviceID+`","metric":"co2Ppm","operator":"gt","value":1000,"forDurationSec":0}`, "")
	require.Equal(t, http.StatusCreated, status, body)
	publish := deviceClient(t, deviceID)
	require.Equal(t, byte(0), publish(`{"co2_ppm":1500,"temperature_c":22,"humidity_pct":45}`))

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	var alertID string
	require.Eventually(t, func() bool {
		return conn.QueryRow(t.Context(), `SELECT alert_id::text FROM rules.alerts WHERE device_id = $1 AND state = 'FIRING'`,
			deviceID).Scan(&alertID) == nil
	}, 20*time.Second, 200*time.Millisecond, "тревога по правилу")

	status, _, body = apiCall(t, http.MethodDelete, org+"/devices/"+deviceID, token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	require.Eventually(t, func() bool {
		var state, resolution string
		return conn.QueryRow(t.Context(), `SELECT state, coalesce(resolution, '') FROM rules.alerts WHERE alert_id = $1`,
			alertID).Scan(&state, &resolution) == nil && state == "RESOLVED" && resolution == "DEVICE_UNBOUND"
	}, 20*time.Second, 200*time.Millisecond, "тревога отвязанного устройства закрыта")
	var jobState string
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT state::text FROM rules.river_job WHERE kind = 'monitoring_alert_repeat' AND args->>'alert_id' = $1`,
		alertID).Scan(&jobState))
	assert.Equal(t, "cancelled", jobState)
}
