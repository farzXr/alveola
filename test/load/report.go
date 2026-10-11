package load

import (
	"bufio"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Histogram — гистограмма Prometheus: верхние границы корзин и
// НАКОПЛЕННЫЕ счётчики (как в формате экспозиции: корзина le="x"
// включает все меньшие). Последняя граница — +Inf.
type Histogram struct {
	Bounds []float64
	Counts []float64
	Sum    float64
	Count  float64
}

// ParseHistogram извлекает гистограмму name из текста /metrics
// (формат экспозиции Prometheus). Серии с разными метками (кроме le)
// складываются: приложение — один процесс, и нужна сумма по всем.
func ParseHistogram(text, name string) (Histogram, error) {
	buckets := map[float64]float64{}
	var h Histogram
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			continue
		}
		metric, value, ok := cutSample(line)
		if !ok {
			continue
		}
		switch {
		case strings.HasPrefix(metric, name+"_bucket{"):
			le, ok := label(metric, "le")
			if !ok {
				return Histogram{}, fmt.Errorf("load: корзина без le: %s", line)
			}
			bound := math.Inf(1)
			if le != "+Inf" {
				b, err := strconv.ParseFloat(le, 64)
				if err != nil {
					return Histogram{}, fmt.Errorf("load: граница корзины %q: %w", le, err)
				}
				bound = b
			}
			buckets[bound] += value
		case metric == name+"_sum" || strings.HasPrefix(metric, name+"_sum{"):
			h.Sum += value
		case metric == name+"_count" || strings.HasPrefix(metric, name+"_count{"):
			h.Count += value
		}
	}
	if err := sc.Err(); err != nil {
		return Histogram{}, err
	}
	if len(buckets) == 0 {
		return Histogram{}, fmt.Errorf("load: гистограммы %s нет в выводе /metrics", name)
	}
	for b := range buckets {
		h.Bounds = append(h.Bounds, b)
	}
	slices.Sort(h.Bounds)
	for _, b := range h.Bounds {
		h.Counts = append(h.Counts, buckets[b])
	}
	return h, nil
}

// cutSample делит строку образца на имя с метками и значение.
func cutSample(line string) (string, float64, bool) {
	i := strings.LastIndexByte(line, ' ')
	if i < 0 {
		return "", 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(line[i+1:]), 64)
	if err != nil {
		return "", 0, false
	}
	return strings.TrimSpace(line[:i]), v, true
}

// label — значение метки key в имени образца.
func label(metric, key string) (string, bool) {
	_, rest, ok := strings.Cut(metric, key+`="`)
	if !ok {
		return "", false
	}
	v, _, ok := strings.Cut(rest, `"`)
	return v, ok
}

// Sub — гистограмма наблюдений между снимками prev и h (счётчики
// монотонны: разность — наблюдения за испытание без прогрева и прежних
// прогонов).
func (h Histogram) Sub(prev Histogram) Histogram {
	out := Histogram{Bounds: slices.Clone(h.Bounds), Counts: make([]float64, len(h.Counts)),
		Sum: h.Sum - prev.Sum, Count: h.Count - prev.Count}
	for i, b := range h.Bounds {
		out.Counts[i] = h.Counts[i]
		if j := slices.Index(prev.Bounds, b); j >= 0 {
			out.Counts[i] -= prev.Counts[j]
		}
	}
	return out
}

// Quantile — квантиль q по корзинам так же, как histogram_quantile
// Prometheus: линейная интерполяция внутри корзины, нижняя граница первой
// корзины — 0; квантиль в корзине +Inf — верхняя конечная граница
// (точнее гистограмма не знает). Нет наблюдений — NaN.
func (h Histogram) Quantile(q float64) float64 {
	if len(h.Counts) == 0 || h.Counts[len(h.Counts)-1] <= 0 {
		return math.NaN()
	}
	total := h.Counts[len(h.Counts)-1]
	rank := q * total
	for i, c := range h.Counts {
		if c < rank {
			continue
		}
		if math.IsInf(h.Bounds[i], 1) {
			if i == 0 {
				return math.NaN()
			}
			return h.Bounds[i-1]
		}
		lower, prev := 0.0, 0.0
		if i > 0 {
			lower, prev = h.Bounds[i-1], h.Counts[i-1]
		}
		if c == prev {
			return h.Bounds[i]
		}
		return lower + (h.Bounds[i]-lower)*(rank-prev)/(c-prev)
	}
	return h.Bounds[len(h.Bounds)-1]
}

// AlignedForPeak — сколько из n устройств с интервалом interval
// публикуют в одну и ту же секунду, чтобы пик достигал peak сообщений/с
// при среднем n/interval: в «пиковую» секунду приходят k выровненных и
// (n−k)/I равномерно распределённых, k + (n−k)/I = peak, откуда
// k = (peak·I − n)/(I − 1). Профиль NFR-PERF-4: 500 устройств, 10 с, пик
// 150 → 111 выровненных.
func AlignedForPeak(n int, interval time.Duration, peak float64) int {
	i := interval.Seconds()
	if i <= 1 {
		return 0
	}
	k := int(math.Round((peak*i - float64(n)) / (i - 1)))
	return min(max(k, 0), n)
}

// Phases — сдвиг первой публикации каждого из n устройств внутри
// интервала: первые aligned — в начале интервала (синхронный всплеск,
// например после восстановления связи площадки), остальные — равномерно.
func Phases(n, aligned int, interval time.Duration) []time.Duration {
	out := make([]time.Duration, n)
	rest := n - aligned
	for i := aligned; i < n; i++ {
		out[i] = time.Duration(int64(interval) * int64(i-aligned) / int64(rest))
	}
	return out
}

// RateStats — средняя и пиковая частота событий times в окне [from, to)
// по односекундным корзинам.
func RateStats(times []time.Time, from, to time.Time) (avg, peak float64) {
	secs := int(to.Sub(from) / time.Second)
	if secs <= 0 {
		return 0, 0
	}
	buckets := make([]int, secs)
	n := 0
	for _, t := range times {
		if t.Before(from) || !t.Before(to) {
			continue
		}
		i := int(t.Sub(from) / time.Second)
		if i >= secs {
			continue
		}
		buckets[i]++
		n++
	}
	return float64(n) / float64(secs), float64(slices.Max(buckets))
}

// Percentile — квантиль q выборки методом ближайшего ранга (без
// интерполяции: для отчёта о худших случаях нужен реальный замер).
func Percentile(ds []time.Duration, q float64) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	rank := int(math.Ceil(q*float64(len(s)))) - 1
	return s[min(max(rank, 0), len(s)-1)]
}

// SumSamples — сумма значений образцов метрики name, в метках которых есть
// подстрока match (пусто — все образцы): счётчик по всем сериям либо по
// одному исходу (`result="validated"`).
func SumSamples(text, name, match string) float64 {
	var sum float64
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		metric, value, ok := cutSample(sc.Text())
		if !ok || strings.HasPrefix(metric, "#") {
			continue
		}
		base, labels, _ := strings.Cut(metric, "{")
		if base == name && strings.Contains(labels, match) {
			sum += value
		}
	}
	return sum
}
