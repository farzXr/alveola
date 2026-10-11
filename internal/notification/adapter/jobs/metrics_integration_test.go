//go:build integration

package jobs_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	notificationjobs "alveola/internal/notification/adapter/jobs"
	"alveola/internal/notification/domain"
)

// AL-NOTIF-CHANNEL (R1.7.3): каждая попытка доставки, дошедшая до
// провайдера, — исход по каналу: два транзиентных отказа и принятое
// сообщение одной тревоги, окончательный отказ другой.
func TestQueue_AttemptsMetric(t *testing.T) {
	t.Parallel()
	reader := sdkmetric.NewManualReader()
	e := newEnv(t, 0, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	retried := e.alert(domain.SeverityCritical)
	e.send.fail[retried.AlertID] = failure{times: 2}
	permanent := e.alert(domain.SeverityWarning)
	e.send.fail[permanent.AlertID] = failure{times: 100, permanent: true}
	for _, a := range []domain.AlertRef{retried, permanent} {
		require.NoError(t, e.svc.DispatchAlert(t.Context(), a))
	}
	e.run()
	require.Eventually(t, func() bool {
		return e.row(t, retried.AlertID).status == "SENT" && e.row(t, permanent.AlertID).status == "FAILED"
	}, 10*time.Second, 20*time.Millisecond)

	got := map[string]int64{}
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != notificationjobs.AttemptsMetric {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, p := range sum.DataPoints {
				ch, _ := p.Attributes.Value(attribute.Key("channel"))
				res, _ := p.Attributes.Value(attribute.Key("result"))
				got[ch.AsString()+"/"+res.AsString()] = p.Value
			}
		}
	}
	assert.Equal(t, map[string]int64{"email/sent": 1, "email/failed": 3}, got)
}
