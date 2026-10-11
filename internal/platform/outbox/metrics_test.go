package outbox

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// Имена метрик в Prometheus — 00-conventions.md, раздел 13: экспортёр
// добавляет единицу и суффикс счётчика к именам инструментов.
func TestMetrics_PrometheusNames(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	exp, err := otelprom.New(otelprom.WithRegisterer(reg))
	require.NoError(t, err)
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(exp))

	m, err := newMetrics(mp)
	require.NoError(t, err)
	ctx := context.Background()
	m.pendingAge.Record(ctx, 1, m.attrs("testkit", "any"))
	m.latency.Record(ctx, 0.2, m.attrs("testkit", "any"))
	m.failures.Add(ctx, 1, m.attrs("testkit", "any"))
	r, err := NewReconciler(ReconcilerOptions{MeterProvider: mp})
	require.NoError(t, err)
	r.drift.Add(ctx, 1)

	families, err := reg.Gather()
	require.NoError(t, err)
	names := map[string]bool{}
	for _, f := range families {
		names[f.GetName()] = true
	}
	for _, want := range []string{
		"alveola_outbox_pending_age_seconds",
		"alveola_outbox_publish_latency_seconds",
		"alveola_outbox_failures_total",
		"alveola_outbox_drift_total",
	} {
		assert.True(t, names[want], "нет метрики %s", want)
	}
}

// counterValue — сумма значений счётчика name по всем меткам.
func counterValue(t *testing.T, reader *sdkmetric.ManualReader, name string) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	var total int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok, "%s — не счётчик", name)
			for _, dp := range sum.DataPoints {
				total += dp.Value
			}
		}
	}
	return total
}
