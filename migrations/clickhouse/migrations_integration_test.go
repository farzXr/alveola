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
// 4.4; повторный up ничего не делает; status называет миграцию; down
// удаляет таблицу.
func TestRun_UpStatusDown(t *testing.T) {
	t.Parallel()
	db := testkit.ClickHouse(t)
	var out bytes.Buffer
	require.NoError(t, chmigrations.Run(t.Context(), db.Options(), chmigrations.CommandUp, &out))
	assert.Contains(t, out.String(), "0030401_telemetry_readings.sql")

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

	var engine, sortingKey string
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT engine, sorting_key FROM system.tables
		WHERE database = currentDatabase() AND name = 'readings'`).Scan(&engine, &sortingKey))
	assert.Equal(t, "ReplacingMergeTree", engine)
	assert.Equal(t, "tenant_id, device_id, observed_at", sortingKey)

	out.Reset()
	require.NoError(t, chmigrations.Run(t.Context(), db.Options(), chmigrations.CommandUp, &out))
	assert.Contains(t, out.String(), "новых миграций ClickHouse нет")

	out.Reset()
	require.NoError(t, chmigrations.Run(t.Context(), db.Options(), chmigrations.CommandStatus, &out))
	assert.Contains(t, out.String(), "0030401_telemetry_readings.sql")
	assert.NotContains(t, out.String(), "не применена")

	require.NoError(t, chmigrations.Run(t.Context(), db.Options(), chmigrations.CommandDown, &out))
	var exists uint8
	require.NoError(t, conn.QueryRow(t.Context(), `EXISTS TABLE readings`).Scan(&exists))
	assert.Zero(t, exists, "down удаляет таблицу")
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
