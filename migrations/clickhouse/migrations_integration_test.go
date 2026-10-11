//go:build integration

package clickhouse_test

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
	chmigrations "alveola/migrations/clickhouse"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// up создаёт таблицу readings с колонками 06-data-contracts.md, раздел
// 4.4, TTL по retention_days, часовые и суточные агрегаты с
// представлениями (R0.6.5); повторный up ничего не делает; status
// называет миграции; down снимает их по одной — последней удаляется
// таблица показаний.
func TestRun_UpStatusDown(t *testing.T) {
	t.Parallel()
	db := testkit.ClickHouse(t)
	var out bytes.Buffer
	require.NoError(t, chmigrations.Run(t.Context(), db.Options(), chmigrations.CommandUp, &out))
	assert.Contains(t, out.String(), "0030401_telemetry_readings.sql")
	assert.Contains(t, out.String(), "0060501_telemetry_retention_aggregates.sql")

	conn, err := clickhouse.Open(db.Options())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close()) })
	rows, err := conn.Query(t.Context(), `
		SELECT name, type FROM system.columns
		WHERE database = currentDatabase() AND table = 'readings' ORDER BY position`)
	require.NoError(t, err)
	var columns []string
	for rows.Next() {
		var name, typ string
		require.NoError(t, rows.Scan(&name, &typ))
		columns = append(columns, name+" "+typ)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{
		"tenant_id UUID",
		"device_id UUID",
		"site_id Nullable(UUID)",
		"room LowCardinality(Nullable(String))",
		"observed_at DateTime64(3, 'UTC')",
		"measured_at Nullable(DateTime64(3, 'UTC'))",
		"co2_ppm Float32",
		"temperature_c Float32",
		"humidity_pct Float32",
		"aqi UInt16",
		"aqi_dominant_metric Enum8('UNKNOWN' = 0, 'CO2_PPM' = 1, 'TEMPERATURE_C' = 2, 'HUMIDITY_PCT' = 3)",
		"aqi_formula_version UInt8",
		"retention_days UInt16",
		"buffered UInt8",
	}, columns)

	table := func(name string) (engine, sortingKey, full string) {
		t.Helper()
		require.NoError(t, conn.QueryRow(t.Context(), `
			SELECT engine, sorting_key, engine_full FROM system.tables
			WHERE database = currentDatabase() AND name = ?`, name).Scan(&engine, &sortingKey, &full))
		return engine, sortingKey, full
	}
	engine, key, full := table("readings")
	assert.Equal(t, "ReplacingMergeTree", engine)
	assert.Equal(t, "tenant_id, device_id, observed_at", key)
	assert.Contains(t, full, "TTL toDateTime(observed_at) + toIntervalDay(retention_days)")
	engine, key, full = table("readings_hourly")
	assert.Equal(t, "AggregatingMergeTree", engine)
	assert.Equal(t, "tenant_id, device_id, aqi_formula_version, hour", key, "версия методики — в ключе группировки")
	assert.Contains(t, full, "TTL hour + toIntervalDay(retention_days)")
	engine, key, full = table("readings_daily")
	assert.Equal(t, "AggregatingMergeTree", engine)
	assert.Equal(t, "tenant_id, device_id, aqi_formula_version, day", key)
	assert.Contains(t, full, "TTL day + toIntervalDay(retention_days)")
	for _, mv := range []string{"readings_hourly_mv", "readings_daily_mv"} {
		engine, _, _ = table(mv)
		assert.Equal(t, "MaterializedView", engine, mv)
	}

	out.Reset()
	require.NoError(t, chmigrations.Run(t.Context(), db.Options(), chmigrations.CommandUp, &out))
	assert.Contains(t, out.String(), "новых миграций ClickHouse нет")

	out.Reset()
	require.NoError(t, chmigrations.Run(t.Context(), db.Options(), chmigrations.CommandStatus, &out))
	assert.Contains(t, out.String(), "0030401_telemetry_readings.sql")
	assert.Contains(t, out.String(), "0060501_telemetry_retention_aggregates.sql")
	assert.NotContains(t, out.String(), "не применена")

	exists := func(name string) bool {
		t.Helper()
		var n uint8
		require.NoError(t, conn.QueryRow(t.Context(), `EXISTS TABLE `+name).Scan(&n))
		return n == 1
	}
	require.NoError(t, chmigrations.Run(t.Context(), db.Options(), chmigrations.CommandDown, &out))
	assert.False(t, exists("readings_hourly"), "down 0060501 удаляет агрегаты")
	assert.False(t, exists("readings_daily_mv"))
	_, _, full = table("readings")
	assert.NotContains(t, full, "TTL", "down 0060501 снимает TTL показаний")
	require.NoError(t, chmigrations.Run(t.Context(), db.Options(), chmigrations.CommandDown, &out))
	assert.False(t, exists("readings"), "down 0030401 удаляет таблицу")
}

// Отсутствующая база создаётся: таблица версий живёт в ней.
func TestRun_CreatesDatabase(t *testing.T) {
	t.Parallel()
	db := testkit.ClickHouse(t)
	opts := db.Options()
	opts.Auth.Database = db.Database + "_new"
	t.Cleanup(func() {
		admin := db.Options()
		conn, err := clickhouse.Open(admin)
		require.NoError(t, err)
		// t.Context() в Cleanup уже отменён.
		assert.NoError(t, conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+opts.Auth.Database+" SYNC"))
		assert.NoError(t, conn.Close())
	})
	require.NoError(t, chmigrations.Run(t.Context(), opts, chmigrations.CommandUp, &bytes.Buffer{}))

	err := chmigrations.Run(t.Context(), db.Options(), "redo", &bytes.Buffer{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `неизвестная команда миграций "redo"`)
}
