package report_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"alveola/internal/platform/clock"
	"alveola/internal/scheduler/app/report"
	"alveola/internal/scheduler/app/report/mocks"
	"alveola/internal/scheduler/domain"
)

var started = time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)

// gauges — значения наблюдаемых показателей по заданию.
func gauges(t *testing.T, r *sdkmetric.ManualReader, name string) map[string]float64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, r.Collect(context.Background(), &rm))
	out := map[string]float64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			g, ok := m.Data.(metricdata.Gauge[float64])
			require.True(t, ok, "%s — не измеритель", name)
			for _, dp := range g.DataPoints {
				job, _ := dp.Attributes.Value("task")
				out[job.AsString()] = dp.Value
			}
		}
	}
	return out
}

// Время последнего успеха — из таблицы прогонов; задание без успеха —
// момент первого прогона; без прогонов — момент запуска процесса
// (absenceIsAlert: «никогда не выполнялось» тоже оповещение). Период —
// всегда.
func TestReporter_LastSuccessBaseline(t *testing.T) {
	t.Parallel()
	reader := sdkmetric.NewManualReader()
	runs := mocks.NewRunReader(t)
	success := started.Add(-3 * time.Hour)
	first := started.Add(-time.Hour)
	runs.EXPECT().Summaries(mock.Anything, []string{"a", "b", "c"}).Return(map[string]report.Summary{
		"a": {LastSuccess: success, FirstStarted: started.Add(-48 * time.Hour)},
		"b": {FirstStarted: first},
	}, nil).Once()

	_, err := report.New(runs, []report.Job{{Name: "a", Period: time.Hour}, {Name: "b", Period: 24 * time.Hour}, {Name: "c", Period: time.Minute}},
		clock.NewFake(started), sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	got := gauges(t, reader, report.LastSuccessMetric)
	assert.Equal(t, map[string]float64{
		"a": float64(success.Unix()), "b": float64(first.Unix()), "c": float64(started.Unix()),
	}, got)
}

// Сводка не читается — время успеха пропадает, период остаётся: правило
// оповещения считает такое задание пропущенным.
func TestReporter_ReadFailureDropsLastSuccess(t *testing.T) {
	t.Parallel()
	reader := sdkmetric.NewManualReader()
	runs := mocks.NewRunReader(t)
	runs.EXPECT().Summaries(mock.Anything, []string{"a"}).Return(nil, errors.New("нет соединения")).Once()
	_, err := report.New(runs, []report.Job{{Name: "a", Period: time.Hour}}, clock.NewFake(started),
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	names := map[string]bool{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			names[m.Name] = true
		}
	}
	assert.True(t, names[report.PeriodMetric])
	assert.False(t, names[report.LastSuccessMetric])
}

// Исход прогона — счётчик с метками задания и исхода.
func TestReporter_Observe(t *testing.T) {
	t.Parallel()
	reader := sdkmetric.NewManualReader()
	r, err := report.New(mocks.NewRunReader(t), nil, clock.NewFake(started),
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	r.Observe(t.Context(), "outbox-cleanup", domain.OutcomeSucceeded, 2*time.Second)
	r.Observe(t.Context(), "outbox-cleanup", domain.OutcomeFailed, time.Second)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	counts := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != report.RunsMetric {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok, "%s — не счётчик", report.RunsMetric)
			for _, dp := range sum.DataPoints {
				outcome, _ := dp.Attributes.Value("outcome")
				counts[outcome.AsString()] = dp.Value
			}
		}
	}
	assert.Equal(t, map[string]int64{"SUCCEEDED": 1, "FAILED": 1}, counts)
}
