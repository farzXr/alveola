package otel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"
)

// Правила, по которым экспортёр Prometheus называет ряды инструментов
// OpenTelemetry, — на них опирается scripts/check-dashboards.py (R1.7.1),
// когда выводит имена рядов из кода: единица «s» добавляет суффикс
// _seconds, счётчик — _total, если имя ими ещё не оканчивается;
// гистограмма — ряды _bucket, _sum и _count; прочие инструменты — без
// суффиксов. Если обновление экспортёра изменит правила, этот тест упадёт
// раньше, чем панели дашборда тихо опустеют.
func TestMetricsHandler_PrometheusNames(t *testing.T) {
	t.Parallel()
	tel, _ := newTelemetry(t, testConfig())
	ctx := t.Context()
	m := tel.Meter("alveola/test")

	latency, err := m.Float64Histogram("alveola_t_latency", metric.WithUnit("s"))
	require.NoError(t, err)
	latency.Record(ctx, 0.1)
	duration, err := m.Float64Histogram("alveola_t_duration_seconds", metric.WithUnit("s"))
	require.NoError(t, err)
	duration.Record(ctx, 0.1)
	events, err := m.Int64Counter("alveola_t_events")
	require.NoError(t, err)
	events.Add(ctx, 1)
	runs, err := m.Int64Counter("alveola_t_runs_total")
	require.NoError(t, err)
	runs.Add(ctx, 1)
	age, err := m.Float64Gauge("alveola_t_age", metric.WithUnit("s"))
	require.NoError(t, err)
	age.Record(ctx, 3)
	_, err = m.Int64ObservableGauge("alveola_t_at_risk", metric.WithInt64Callback(
		func(_ context.Context, o metric.Int64Observer) error { o.Observe(2); return nil }))
	require.NoError(t, err)
	_, err = m.Int64ObservableCounter("alveola_t_position", metric.WithInt64Callback(
		func(_ context.Context, o metric.Int64Observer) error { o.Observe(5); return nil }))
	require.NoError(t, err)
	_, err = m.Float64ObservableGauge("alveola_t_last_success_timestamp_seconds", metric.WithUnit("s"),
		metric.WithFloat64Callback(func(_ context.Context, o metric.Float64Observer) error { o.Observe(1); return nil }))
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/metrics", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)

	var got []string
	for _, match := range regexp.MustCompile(`(?m)^(alveola_t_\w+)\{`).FindAllStringSubmatch(rec.Body.String(), -1) {
		if !slices.Contains(got, match[1]) {
			got = append(got, match[1])
		}
	}
	slices.Sort(got)
	assert.Equal(t, []string{
		"alveola_t_age_seconds",
		"alveola_t_at_risk",
		"alveola_t_duration_seconds_bucket",
		"alveola_t_duration_seconds_count",
		"alveola_t_duration_seconds_sum",
		"alveola_t_events_total",
		"alveola_t_last_success_timestamp_seconds",
		"alveola_t_latency_seconds_bucket",
		"alveola_t_latency_seconds_count",
		"alveola_t_latency_seconds_sum",
		"alveola_t_position_total",
		"alveola_t_runs_total",
	}, got)
}
