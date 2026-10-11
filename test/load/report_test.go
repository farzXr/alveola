package load

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Фрагмент /metrics приложения: гистограмма с метками области OTel и
// посторонние строки.
const metricsText = `# HELP alveola_pipeline_alert_latency_seconds Сквозная задержка
# TYPE alveola_pipeline_alert_latency_seconds histogram
alveola_pipeline_alert_latency_seconds_bucket{otel_scope_name="alveola/internal/monitoring",le="0.5"} 10
alveola_pipeline_alert_latency_seconds_bucket{otel_scope_name="alveola/internal/monitoring",le="1"} 50
alveola_pipeline_alert_latency_seconds_bucket{otel_scope_name="alveola/internal/monitoring",le="2"} 90
alveola_pipeline_alert_latency_seconds_bucket{otel_scope_name="alveola/internal/monitoring",le="5"} 100
alveola_pipeline_alert_latency_seconds_bucket{otel_scope_name="alveola/internal/monitoring",le="+Inf"} 100
alveola_pipeline_alert_latency_seconds_sum{otel_scope_name="alveola/internal/monitoring"} 110.5
alveola_pipeline_alert_latency_seconds_count{otel_scope_name="alveola/internal/monitoring"} 100
alveola_other_total 7
`

// Разбор и квантиль совпадают с histogram_quantile Prometheus: P50 — в
// корзине (0,5; 1] на 40 из 40 наблюдений → 1; P95 — в корзине (2; 5]
// на 5 из 10 → 3,5; P99 → 4,7. Квантиль в корзине +Inf — верхняя
// конечная граница.
func TestHistogramQuantile(t *testing.T) {
	t.Parallel()
	h, err := ParseHistogram(metricsText, "alveola_pipeline_alert_latency_seconds")
	require.NoError(t, err)
	assert.Equal(t, []float64{0.5, 1, 2, 5, math.Inf(1)}, h.Bounds)
	assert.InDelta(t, 100, h.Count, 0)
	assert.InDelta(t, 1.0, h.Quantile(0.5), 1e-9)
	assert.InDelta(t, 3.5, h.Quantile(0.95), 1e-9)
	assert.InDelta(t, 4.7, h.Quantile(0.99), 1e-9)

	tail := Histogram{Bounds: []float64{1, 5, math.Inf(1)}, Counts: []float64{1, 2, 10}}
	assert.InDelta(t, 5, tail.Quantile(0.95), 0, "квантиль в +Inf — верхняя конечная граница")
	assert.True(t, math.IsNaN(Histogram{}.Quantile(0.95)), "без наблюдений — NaN")

	_, err = ParseHistogram(metricsText, "alveola_missing_seconds")
	require.Error(t, err)
}

// Разность снимков — наблюдения за испытание: прогрев и прежние прогоны
// не входят.
func TestHistogramSub(t *testing.T) {
	t.Parallel()
	before := Histogram{Bounds: []float64{1, 5, math.Inf(1)}, Counts: []float64{4, 5, 5}, Sum: 6, Count: 5}
	after := Histogram{Bounds: []float64{1, 5, math.Inf(1)}, Counts: []float64{6, 15, 15}, Sum: 40, Count: 15}
	d := after.Sub(before)
	assert.Equal(t, []float64{2, 10, 10}, d.Counts)
	assert.InDelta(t, 34, d.Sum, 1e-9)
	assert.InDelta(t, 10, d.Count, 1e-9)
}

// Профиль NFR-PERF-4: 500 устройств, интервал 10 с, пик 150 сообщений/с
// — 111 выровненных; в пиковую секунду 111 + 389/10 ≈ 150, в среднем —
// 50. Сдвиги остальных равномерны внутри интервала.
func TestPeakProfile(t *testing.T) {
	t.Parallel()
	k := AlignedForPeak(500, 10*time.Second, 150)
	assert.Equal(t, 111, k)
	ph := Phases(500, k, 10*time.Second)
	counts := map[int]int{}
	for _, p := range ph {
		require.GreaterOrEqual(t, p, time.Duration(0))
		require.Less(t, p, 10*time.Second)
		counts[int(p/time.Second)]++
	}
	assert.InDelta(t, 150, counts[0], 1, "пиковая секунда")
	for s := 1; s < 10; s++ {
		assert.InDelta(t, 39, counts[s], 1, "секунда %d", s)
	}
	assert.Equal(t, 0, AlignedForPeak(100, 10*time.Second, 5), "пик ниже среднего — без выравнивания")
}

// Частота по секундам: среднее по окну и максимум корзины; события вне
// окна не считаются.
func TestRateStats(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	var times []time.Time
	for s := range 10 {
		n := 5
		if s == 3 {
			n = 15
		}
		for i := range n {
			times = append(times, from.Add(time.Duration(s)*time.Second+time.Duration(i)*time.Millisecond))
		}
	}
	times = append(times, from.Add(-time.Second), from.Add(10*time.Second))
	avg, peak := RateStats(times, from, from.Add(10*time.Second))
	assert.InDelta(t, 6, avg, 1e-9)
	assert.InDelta(t, 15, peak, 0)
}

// Ближайший ранг: P95 из 20 замеров — 19-й по возрастанию.
func TestPercentile(t *testing.T) {
	t.Parallel()
	var ds []time.Duration
	for i := 20; i >= 1; i-- {
		ds = append(ds, time.Duration(i)*time.Second)
	}
	assert.Equal(t, 19*time.Second, Percentile(ds, 0.95))
	assert.Equal(t, 20*time.Second, Percentile(ds, 1))
	assert.Equal(t, time.Duration(0), Percentile(nil, 0.95))
}

// Сумма счётчика по сериям и по одному исходу.
func TestSumSamples(t *testing.T) {
	t.Parallel()
	text := `alveola_ingestion_messages_total{result="validated",otel_scope_name="x"} 120
alveola_ingestion_messages_total{result="rejected",otel_scope_name="x"} 3
alveola_ingestion_bus_position_total 123
`
	assert.InDelta(t, 123, SumSamples(text, "alveola_ingestion_messages_total", ""), 0)
	assert.InDelta(t, 120, SumSamples(text, "alveola_ingestion_messages_total", `result="validated"`), 0)
	assert.InDelta(t, 123, SumSamples(text, "alveola_ingestion_bus_position_total", ""), 0)
}
