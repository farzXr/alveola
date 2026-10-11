//go:build integration

package repo

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

// AL-AUDIT-FAIL (R1.7.3): отказ записи в журнал — приращение счётчика
// alveola_audit_write_failures; успешная запись счётчик не трогает.
func TestAuditRepo_FailuresMetric(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	failures := func() int64 {
		var rm metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(t.Context(), &rm))
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				if m.Name == FailuresMetric {
					sum, ok := m.Data.(metricdata.Sum[int64])
					require.True(t, ok)
					return sum.DataPoints[0].Value
				}
			}
		}
		return 0
	}

	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 2})
	require.NoError(t, err)
	repo, err := NewAuditRepo(pool).WithMetrics(mp)
	require.NoError(t, err)
	require.NoError(t, repo.Append(t.Context(), entry(uuid.New())))
	assert.Equal(t, int64(0), failures())

	closePool() // база недоступна процессу: пул закрыт
	require.Error(t, repo.Append(t.Context(), entry(uuid.New())))
	assert.Equal(t, int64(1), failures())
}
