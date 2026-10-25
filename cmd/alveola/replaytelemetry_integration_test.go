//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/msgbus"
	"alveola/internal/telemetry/ingestion/adapter/chsink"
	ingestionport "alveola/internal/telemetry/ingestion/port"
)

// TC-RPO-01 (12-deployment-plan.md, раздел 4.1; R2.1.3): ClickHouse
// восстановлен из копии, снятой в момент snapshot, — в нём показания до
// копии и одно, записанное во время копии (подтверждено позже snapshot,
// но в копию попало). alveola data replay-telemetry --since snapshot
// повторяет события, запись которых приёмник подтвердил не раньше
// snapshot: показаний после копии хватает до полного набора, повтор
// попавшего в копию не удваивает агрегатов (пересчёт заменой партиции),
// незавершённые и отказавшие доставки не повторяются. Повторный запуск
// ничего не меняет.
func TestData_ReplayTelemetry_TC_RPO_01(t *testing.T) {
	a := setEnv(t)
	ctx := context.Background()
	require.NoError(t, run(ctx, []string{"migrate", "clickhouse", "up"}, io.Discard))

	tenant, device := uuid.New(), uuid.New()
	snapshot := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	pgConn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, pgConn.Close(context.Background())) }()
	chConn, err := clickhouse.Open(&clickhouse.Options{
		Addr: []string{os.Getenv("ALVEOLA_CH__ADDR")},
		Auth: clickhouse.Auth{Database: os.Getenv("ALVEOLA_CH__DATABASE"),
			Username: os.Getenv("ALVEOLA_CH__USER"), Password: os.Getenv("ALVEOLA_CH__PASSWORD")},
	})
	require.NoError(t, err)
	defer func() { assert.NoError(t, chConn.Close()) }()

	// event — событие telemetry.validated в ingestion.outbox (опубликовано)
	// и его доставка приёмнику ClickHouse; inCopy — показание уже в
	// восстановленном ClickHouse.
	type event struct {
		observed time.Time
		co2      float32
		status   string
		finished time.Time
		inCopy   bool
	}
	oct := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	sep := time.Date(2026, 9, 30, 23, 30, 0, 0, time.UTC)
	events := []event{
		{observed: oct, co2: 500, status: "PROCESSED", finished: snapshot.Add(-2 * time.Hour), inCopy: true},
		{observed: oct.Add(time.Minute), co2: 520, status: "PROCESSED", finished: snapshot.Add(-time.Hour), inCopy: true},
		{observed: oct.Add(2 * time.Minute), co2: 540, status: "PROCESSED", finished: snapshot.Add(time.Second), inCopy: true},
		{observed: oct.Add(3 * time.Minute), co2: 560, status: "PROCESSED", finished: snapshot.Add(time.Minute)},
		// Показание из буфера устройства — партиция прошлого месяца.
		{observed: sep, co2: 700, status: "PROCESSED", finished: snapshot.Add(2 * time.Minute)},
		{observed: oct.Add(4 * time.Minute), co2: 580, status: "PENDING"},
		{observed: oct.Add(5 * time.Minute), co2: 600, status: "FAILED", finished: snapshot.Add(3 * time.Minute)},
	}
	for _, e := range events {
		id := uuid.Must(uuid.NewV7())
		body, err := json.Marshal(ingestionport.TelemetryValidated{
			TenantID: tenant, DeviceID: device, ObservedAt: msgbus.Millis{Time: e.observed},
			CO2PPM: e.co2, TemperatureC: 22, HumidityPct: 45, AQI: 50,
			AQIDominantMetric: ingestionport.MetricCO2PPM, AQIFormulaVersion: 2, RetentionDays: 3650,
		})
		require.NoError(t, err)
		key := msgbus.PartitionKey(tenant, device)
		_, err = pgConn.Exec(t.Context(), `
			INSERT INTO ingestion.outbox (id, tenant_id, relation_key, kind, topic, event_type, payload, created_at, published_at)
			VALUES ($1, $2, $3, 'DOMAIN_EVENT', $4, $5, $6, $7, $7)`,
			id, tenant, key, ingestionport.TopicTelemetryValidated, ingestionport.EventTypeTelemetryValidated,
			body, e.observed)
		require.NoError(t, err)
		var finished *time.Time
		if e.status != "PENDING" {
			finished = &e.finished
		}
		_, err = pgConn.Exec(t.Context(), `
			INSERT INTO platform.bus_deliveries (consumer, event_id, topic, partition_key, status, finished_at)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			chsink.Consumer, id, ingestionport.TopicTelemetryValidated, key, e.status, finished)
		require.NoError(t, err)
		if e.inCopy {
			// Строка копии — без маркера дедупликации события: в
			// восстановленном ClickHouse журнала дедупликации нет.
			require.NoError(t, chConn.Exec(t.Context(), `
				INSERT INTO readings_dist (tenant_id, device_id, observed_at, co2_ppm, temperature_c, humidity_pct, aqi,
				                           aqi_dominant_metric, aqi_formula_version, retention_days)
				VALUES (?, ?, ?, ?, 22, 45, 50, 'CO2_PPM', 2, 3650)`, tenant, device, e.observed, e.co2))
		}
	}

	type totals struct{ readings, hourly, daily uint64 }
	state := func() totals {
		var s totals
		require.NoError(t, chConn.QueryRow(t.Context(), `
			SELECT (SELECT count() FROM readings_dist FINAL WHERE tenant_id = $1),
			       (SELECT countMerge(samples) FROM readings_hourly_dist WHERE tenant_id = $1),
			       (SELECT countMerge(samples) FROM readings_daily_dist WHERE tenant_id = $1)`, tenant).
			Scan(&s.readings, &s.hourly, &s.daily))
		return s
	}
	require.Equal(t, totals{3, 3, 3}, state(), "восстановленная копия")

	for range 2 {
		var out strings.Builder
		require.NoError(t, run(ctx, []string{"data", "replay-telemetry", "--since", snapshot.Format(time.RFC3339)}, &out))
		assert.Equal(t, "3", field(t, out.String(), "delivered"))
		assert.Equal(t, "3", field(t, out.String(), "replayed"))
		assert.Equal(t, "0", field(t, out.String(), "missing"))
		assert.Equal(t, "[202609 202610]", field(t, out.String(), "rebuilt_months"))
		// Пять подтверждённых показаний; агрегаты — по одному на показание,
		// хотя одно из повторённых уже было в копии.
		assert.Equal(t, totals{5, 5, 5}, state())
	}
	var co2 float64
	require.NoError(t, chConn.QueryRow(t.Context(), `SELECT avgMerge(co2_avg) FROM readings_hourly_dist
		WHERE tenant_id = ? AND hour = ?`, tenant, oct).Scan(&co2))
	assert.InDelta(t, 530, co2, 0.001, "среднее часа — по четырём показаниям, без удвоенного")
}
