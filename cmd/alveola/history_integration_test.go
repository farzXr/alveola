//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// US-902 (серверная часть): показания, принятые от устройства, видны в
// истории за выбранный период — сырые точки и часовые агрегаты (среднее,
// максимум, число показаний) через клиентский API; окно сырых шире 24 ч —
// 400 с допустимым разрешением; чужое устройство — 404.
func TestServe_US902_TelemetryHistory(t *testing.T) {
	a := setEnv(t)
	ctx := context.Background()
	var out strings.Builder
	require.NoError(t, run(ctx, []string{"migrate", "clickhouse", "up"}, &out))
	out.Reset()
	require.NoError(t, run(ctx, []string{"tenant", "create", "--name", "Офис"}, &out))
	tenantID := field(t, out.String(), "tenant_id")
	out.Reset()
	require.NoError(t, run(ctx, []string{"device", "register", "--tenant", tenantID, "--serial", "ALV-HIST-1"}, &out))
	deviceID := field(t, out.String(), "device_id")
	out.Reset()
	require.NoError(t, run(ctx, []string{"device", "token", "--id", deviceID}, &out))
	password := field(t, out.String(), "password")

	done := startRun(t, a)
	defer func() {
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(20 * time.Second):
			t.Error("приложение не остановилось")
		}
	}()
	time.Sleep(2 * time.Second)

	start := time.Now().UTC()
	publish := deviceClient(t, deviceID, password)
	require.Equal(t, byte(0), publish(`{"co2_ppm":800,"temperature_c":22,"humidity_pct":45}`))
	time.Sleep(1100 * time.Millisecond)
	require.Equal(t, byte(0), publish(`{"co2_ppm":1200,"temperature_c":22,"humidity_pct":45}`))

	chConn, err := clickhouse.Open(&clickhouse.Options{
		Addr: []string{os.Getenv("ALVEOLA_CH__ADDR")},
		Auth: clickhouse.Auth{Database: os.Getenv("ALVEOLA_CH__DATABASE"),
			Username: os.Getenv("ALVEOLA_CH__USER"), Password: os.Getenv("ALVEOLA_CH__PASSWORD")},
	})
	require.NoError(t, err)
	defer func() { assert.NoError(t, chConn.Close()) }()
	require.Eventually(t, func() bool {
		var n uint64
		return chConn.QueryRow(t.Context(), `SELECT count() FROM readings WHERE device_id = toUUID(?)`, deviceID).
			Scan(&n) == nil && n == 2
	}, 20*time.Second, 200*time.Millisecond, "показания записаны")

	pgConn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, pgConn.Close(context.Background())) }()
	user := uuid.New()
	_, err = pgConn.Exec(t.Context(), `
		INSERT INTO tenants.users (user_id, tenant_id, idp_subject_id, email, org_role, status)
		VALUES ($1, $2, $3, 'viewer@example.test', 'VIEWER', 'ACTIVE')`, user, tenantID, user.String())
	require.NoError(t, err)
	token := a.idp.Token(t, user, uuid.MustParse(tenantID))
	type point struct {
		CO2Ppm  json.RawMessage `json:"co2Ppm"`
		AQI     json.RawMessage `json:"aqi"`
		Samples int             `json:"samples"`
	}
	type body struct {
		Points             []point `json:"points"`
		AqiFormulaVersions []int   `json:"aqiFormulaVersions"`
		AllowedResolution  string  `json:"allowedResolution"`
	}
	history := func(device string, from, to time.Time, resolution string) (int, body) {
		q := url.Values{"from": {from.Format(time.RFC3339Nano)}, "to": {to.Format(time.RFC3339Nano)}, "resolution": {resolution}}
		status, raw := bearer(t, http.MethodGet, "http://"+a.public+"/api/v1/organizations/"+tenantID+"/devices/"+device+
			"/telemetry/history?"+q.Encode(), token, "")
		var b body
		require.NoError(t, json.Unmarshal([]byte(raw), &b), raw)
		return status, b
	}

	from, to := start.Add(-time.Minute), time.Now().UTC().Add(time.Minute)
	status, raw := history(deviceID, from, to, "raw")
	require.Equal(t, http.StatusOK, status)
	require.Len(t, raw.Points, 2)
	assert.JSONEq(t, `800`, string(raw.Points[0].CO2Ppm))
	assert.JSONEq(t, `50`, string(raw.Points[0].AQI), "800 ppm — граница [800, 1000) → 50")
	assert.Equal(t, []int{2}, raw.AqiFormulaVersions)

	status, hourly := history(deviceID, from, to, "hour")
	require.Equal(t, http.StatusOK, status)
	samples := 0
	for _, p := range hourly.Points {
		samples += p.Samples
		var v struct{ Avg, Max *float64 }
		require.NoError(t, json.Unmarshal(p.CO2Ppm, &v))
		assert.NotNil(t, v.Avg, "агрегат — среднее")
		assert.NotNil(t, v.Max, "и максимум")
	}
	assert.Equal(t, 2, samples, "часовые агрегаты — число показаний")

	status, problem := history(deviceID, to.Add(-25*time.Hour), to, "raw")
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "hour", problem.AllowedResolution)

	status, _ = history(uuid.NewString(), from, to, "raw")
	assert.Equal(t, http.StatusNotFound, status, "чужое или несуществующее устройство")
}
