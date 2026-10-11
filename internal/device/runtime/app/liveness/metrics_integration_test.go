//go:build integration

package liveness_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"alveola/internal/device/runtime/app/liveness"
	"alveola/internal/device/runtime/domain"
)

// detection — гистограмма задержки обнаружения из считывателя метрик
// (nil — наблюдений не было).
func detection(t *testing.T, reader *sdkmetric.ManualReader) *metricdata.HistogramDataPoint[float64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == liveness.DetectionMetric {
				h, ok := m.Data.(metricdata.Histogram[float64])
				require.True(t, ok)
				require.Len(t, h.DataPoints, 1)
				return &h.DataPoints[0]
			}
		}
	}
	return nil
}

// Невозврат после штатного отключения (R1.2.5) — тревога, но не задержка
// обнаружения: её срок — окно обслуживания, а не порог признака живости.
func TestSweeper_DetectionHistogramSkipsMaintenance(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	reader := sdkmetric.NewManualReader()
	_, err := e.sweeper.WithMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	require.NoError(t, err)
	ctx := t.Context()
	device := e.tenants.A.DeviceIDs[0]
	_, err = e.sweeper.SweepOnce(ctx)
	require.NoError(t, err)
	require.NoError(t, e.tracker.OnPresence(ctx, device, domain.PresenceConnected, e.clock.Now()))
	off := e.clock.Now()
	require.NoError(t, e.tracker.OnPresence(ctx, device, domain.PresenceDisconnectedClean, off))
	e.sweepUntil(t, off.Add(domain.MaintenanceWindow+domain.SweepInterval))

	evs := e.events(t, device)
	require.NotEmpty(t, evs)
	assert.Equal(t, "NOT_RETURNED_AFTER_MAINTENANCE", evs[len(evs)-1].Reason)
	assert.Nil(t, detection(t, reader), "невозврат после обслуживания — не наблюдение")
}

// AL-OFFLINE-DETECT (R1.7.3): каждое обнаруженное молчание устройства —
// наблюдение гистограммы задержки обнаружения (от последнего признака
// живости до перехода); засеянное из реестра устройство без признака
// живости наблюдения не даёт.
func TestSweeper_DetectionHistogram(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	reader := sdkmetric.NewManualReader()
	_, err := e.sweeper.WithMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	require.NoError(t, err)
	ctx := t.Context()
	device := e.tenants.A.DeviceIDs[0]
	_, err = e.sweeper.SweepOnce(ctx) // засев: устройства обеих организаций
	require.NoError(t, err)
	e.clock.Advance(2 * domain.SweepInterval)
	last := e.clock.Now()
	require.NoError(t, e.tracker.OnHeartbeat(ctx, device, last))
	e.sweepUntil(t, last.Add(domain.DetectionBudget))
	require.Len(t, e.events(t, e.tenants.B.DeviceIDs[0]), 1, "засеянное устройство B тоже перешло в «нет связи»")

	p := detection(t, reader)
	require.NotNil(t, p, "гистограмма задержки обнаружения")
	assert.Equal(t, uint64(1), p.Count, "только устройство с признаком живости")
	assert.GreaterOrEqual(t, p.Sum, domain.HeartbeatTimeout.Seconds())
	assert.LessOrEqual(t, p.Sum, domain.DetectionBudget.Seconds())
}
