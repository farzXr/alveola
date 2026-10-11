//go:build integration

package testkit_test

import (
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// Тест получает собственную базу ClickHouse: запись и чтение работают,
// а таблица не видна из базы другого теста.
func TestClickHouse_DatabasePerTest(t *testing.T) {
	t.Parallel()
	first := testkit.ClickHouse(t)
	second := testkit.ClickHouse(t)
	require.NotEqual(t, first.Database, second.Database)

	conn, err := clickhouse.Open(first.Options())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close()) })

	require.NoError(t, conn.Exec(t.Context(), `
		CREATE TABLE readings (device_id UUID, ts DateTime64(3, 'UTC'), co2 UInt16)
		ENGINE = MergeTree ORDER BY (device_id, ts)`))
	require.NoError(t, conn.Exec(t.Context(),
		`INSERT INTO readings VALUES (generateUUIDv4(), now64(3), 640), (generateUUIDv4(), now64(3), 910)`))

	var rows uint64
	require.NoError(t, conn.QueryRow(t.Context(), `SELECT count() FROM readings`).Scan(&rows))
	assert.Equal(t, uint64(2), rows)

	other, err := clickhouse.Open(second.Options())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, other.Close()) })
	var exists uint8
	require.NoError(t, other.QueryRow(t.Context(), `EXISTS TABLE readings`).Scan(&exists))
	assert.Equal(t, uint8(0), exists, "таблица первой базы не видна во второй")
}
