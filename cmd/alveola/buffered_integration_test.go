//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bufferedReadings — показаний «из буфера» в сквозном тесте US-404. Час
// без связи при 30 с — 120 показаний; слушатель устройств принимает не
// больше одного сообщения в секунду (deploy/emqx/emqx.conf), и 120
// заняли бы две минуты. Поведение не зависит от числа: каждое показание
// проходит ту же ветку конвейера, а ёмкость буфера на 120 и больше
// проверяют тесты прошивки и симулятора.
const bufferedReadings = 20

// US-404, FR-18b сквозь serve, EMQX, конвейер приёма, ClickHouse и
// Monitoring & Rules: устройство после часа без связи досылает показания
// с отметкой «из буфера» (buffered: true, measured_at — время измерения в
// прошлом) — все сохранены (история показывает их), но ни одно не
// порождает тревоги по правилу «CO₂ > 1000» и не становится текущим
// показанием; следующее текущее показание с тем же значением тревогу
// порождает — правило работает, и буферные пропущены именно потому, что
// они из буфера.
func TestServe_US404_BufferedReadings(t *testing.T) {
	a, base := startApp(t)
	require.NoError(t, run(context.Background(), []string{"migrate", "clickhouse", "up"}, io.Discard))
	orgID, token := createOrgWithToken(t, a, base, uuid.New())
	org := base + "/api/v1/organizations/" + orgID
	status, _, body := apiCall(t, http.MethodGet, org+"/devices", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	deviceID := registerDevice(t, orgID, "US404-"+uuid.NewString()[:6])
	time.Sleep(2 * time.Second) // подписчик MQTT подключается в фоне
	status, _, body = apiCall(t, http.MethodPost, org+"/rules", token,
		`{"scope":"device","deviceId":"`+deviceID+`","metric":"co2Ppm","operator":"gt","value":1000,"forDurationSec":0}`, "")
	require.Equal(t, http.StatusCreated, status, body)

	publish := deviceClient(t, deviceID)
	start := time.Now().Add(-time.Hour)
	for i := range bufferedReadings {
		measured := start.Add(time.Duration(i) * 30 * time.Second).UnixMilli()
		require.Equal(t, byte(0), publish(`{"measured_at":`+strconv.FormatInt(measured, 10)+
			`,"co2_ppm":1500,"temperature_c":22,"humidity_pct":45,"firmware_version":"0.3.0","buffered":true}`))
	}

	q := url.Values{"from": {time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)},
		"to": {time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}, "resolution": {"raw"}}
	history := org + "/devices/" + deviceID + "/telemetry/history?" + q.Encode()
	require.Eventually(t, func() bool {
		status, _, body := apiCall(t, http.MethodGet, history, token, "", "")
		var h struct {
			Points []json.RawMessage `json:"points"`
		}
		return status == http.StatusOK && json.Unmarshal([]byte(body), &h) == nil && len(h.Points) == bufferedReadings
	}, 60*time.Second, 500*time.Millisecond, "все показания из буфера сохранены")

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	alerts := func() int {
		var n int
		require.NoError(t, conn.QueryRow(t.Context(), `SELECT count(*) FROM rules.alerts WHERE device_id = $1`, deviceID).Scan(&n))
		return n
	}
	assert.Zero(t, alerts(), "показания из буфера тревог не порождают")
	status, _, body = apiCall(t, http.MethodGet, org+"/telemetry/latest", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.NotContains(t, body, deviceID, "показание из буфера — не текущее")

	require.Equal(t, byte(0), publish(`{"co2_ppm":1500,"temperature_c":22,"humidity_pct":45,"firmware_version":"0.3.0"}`))
	require.Eventually(t, func() bool { return alerts() == 1 }, 20*time.Second, 200*time.Millisecond,
		"текущее показание с тем же значением тревогу порождает")
}
