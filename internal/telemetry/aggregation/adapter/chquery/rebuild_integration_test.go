//go:build integration

package chquery_test

import (
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/telemetry/aggregation/adapter/chquery"
)

// aggregate — состояние агрегата организации за период.
type aggregate struct {
	samples uint64
	co2Avg  float64
	co2Max  float32
}

func aggregateOf(t *testing.T, conn driver.Conn, table, column string, tenant uuid.UUID, period time.Time) aggregate {
	t.Helper()
	var a aggregate
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT countMerge(samples), avgMerge(co2_avg), maxMerge(co2_max)
		FROM `+table+`_dist WHERE tenant_id = ? AND `+column+` = ?`, tenant, period).
		Scan(&a.samples, &a.co2Avg, &a.co2Max))
	return a
}

// TC-RPO-01, пересчёт агрегатов (12-deployment-plan.md, раздел 4.1;
// 06-data-contracts.md, раздел 4.4): показания, бывшие в копии и
// повторённые после восстановления, readings схлопывает, а агрегаты
// складывают — samples удваивается. RebuildAggregates считает партиции
// повторённых месяцев заново из показаний; партиции вне перечня не
// меняются.
func TestRebuildAggregates_TC_RPO_01_ReplacesDoubledPartitions(t *testing.T) {
	t.Parallel()
	conn := newConn(t)
	tenant, device := uuid.New(), uuid.New()
	dec := time.Date(2025, 12, 15, 10, 20, 0, 0, time.UTC)
	jan := time.Date(2026, 1, 10, 7, 5, 0, 0, time.UTC)
	feb := time.Date(2026, 2, 3, 23, 40, 0, 0, time.UTC)
	rs := []reading{
		{tenant: tenant, device: device, at: dec, co2: 500, retention: 3650},
		{tenant: tenant, device: device, at: jan, co2: 600, retention: 3650},
		{tenant: tenant, device: device, at: jan.Add(time.Minute), co2: 800, retention: 3650},
		{tenant: tenant, device: device, at: feb, co2: 900, retention: 3650},
	}
	write(t, conn, rs...)
	// Повтор тех же показаний после восстановления: блок другой вставки
	// (в копии — свой маркер дедупликации), отсечения нет.
	repeat := clickhouse.Context(t.Context(), clickhouse.WithSettings(clickhouse.Settings{"insert_deduplicate": 0}))
	for _, r := range rs {
		require.NoError(t, conn.Exec(repeat, `
			INSERT INTO readings (tenant_id, device_id, observed_at, co2_ppm, temperature_c, humidity_pct, aqi,
			                      aqi_dominant_metric, aqi_formula_version, retention_days)
			VALUES (?, ?, ?, ?, 22, 45, 50, 'CO2_PPM', 2, ?)`, r.tenant, r.device, r.at, r.co2, r.retention))
	}
	hour := func(at time.Time) time.Time { return at.Truncate(time.Hour) }
	day := func(at time.Time) time.Time { return at.Truncate(24 * time.Hour) }
	require.Equal(t, uint64(4), aggregateOf(t, conn, "readings_hourly", "hour", tenant, hour(jan)).samples,
		"до пересчёта агрегаты удвоены")

	r := chquery.New(conn)
	require.NoError(t, r.RebuildAggregates(t.Context(), []int{202601, 202602}))

	assert.Equal(t, aggregate{samples: 2, co2Avg: 700, co2Max: 800},
		aggregateOf(t, conn, "readings_hourly", "hour", tenant, hour(jan)))
	assert.Equal(t, aggregate{samples: 1, co2Avg: 900, co2Max: 900},
		aggregateOf(t, conn, "readings_hourly", "hour", tenant, hour(feb)))
	assert.Equal(t, aggregate{samples: 2, co2Avg: 700, co2Max: 800},
		aggregateOf(t, conn, "readings_daily", "day", tenant, day(jan)))
	assert.Equal(t, aggregate{samples: 1, co2Avg: 900, co2Max: 900},
		aggregateOf(t, conn, "readings_daily", "day", tenant, day(feb)))
	// Декабрь 2025 — не в перечне: и часовая (месяц), и суточная (год)
	// партиции прежние.
	assert.Equal(t, uint64(2), aggregateOf(t, conn, "readings_hourly", "hour", tenant, hour(dec)).samples)
	assert.Equal(t, uint64(2), aggregateOf(t, conn, "readings_daily", "day", tenant, day(dec)).samples)

	// Таблицы пересчёта удалены; повтор пересчёта даёт то же.
	var left uint64
	require.NoError(t, conn.QueryRow(t.Context(), `SELECT count() FROM system.tables
		WHERE database = currentDatabase() AND name LIKE '%_rebuild%'`).Scan(&left))
	assert.Zero(t, left)
	require.NoError(t, r.RebuildAggregates(t.Context(), []int{202601}))
	assert.Equal(t, uint64(2), aggregateOf(t, conn, "readings_hourly", "hour", tenant, hour(jan)).samples)
	assert.Equal(t, uint64(1), aggregateOf(t, conn, "readings_daily", "day", tenant, day(feb)).samples)
}
