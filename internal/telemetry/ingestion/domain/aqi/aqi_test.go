package aqi

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/telemetry/ingestion/domain"
)

// now — момент, в который действует последняя версия методики.
var now = time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)

// TC-FR20-01: табличные проверки по точкам перелома и границам
// диапазонов 06-data-contracts.md, раздел 5.3, включая значения точно на
// границе и вне шкалы. Температура 22 °C и влажность 50 % дают нулевые
// под-индексы: результат определяет CO₂.
func TestCalculate_TC_FR20_01_CO2Breakpoints(t *testing.T) {
	t.Parallel()
	for co2, want := range map[float64]int32{
		0:     0,
		400:   25,
		799.9: 50, // 49,99 → 50: округление после максимума
		800:   50, // граница принадлежит следующему диапазону: [800, 1000)
		900:   75,
		1000:  100,
		1200:  125,
		1400:  150,
		1700:  175,
		2000:  200,
		3500:  250,
		5000:  300,
		22500: 400,
		40000: 500,
		90000: 500, // вне шкалы измерения: постоянно 500
		-10:   0,   // ниже нуля (проверка схемы такого не пропустит) — первый диапазон
	} {
		r := Calculate(now, co2, 22, 50)
		assert.Equal(t, want, r.AQI, "CO₂ %v ppm", co2)
		assert.Equal(t, MetricCO2PPM, r.Dominant, "CO₂ %v ppm", co2)
		assert.Equal(t, int32(2), r.FormulaVersion)
	}
}

// TC-FR20-01, двусторонние метрики: x = |C − комфорт| — одинаково для
// отклонения в обе стороны; последний диапазон версии 2 интерполируется
// до предела измерения (−40…85 °C, 0…100 %).
func TestCalculate_TC_FR20_01_TwoSidedBreakpoints(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		temperature, humidity float64
		want                  int32
		dominant              Metric
	}{
		{22, 50, 0, MetricCO2PPM},         // все под-индексы нулевые: приоритет CO₂
		{20, 50, 50, MetricTemperatureC},  // x = 2 — начало [2, 4)
		{24, 50, 50, MetricTemperatureC},  // симметрично
		{18, 50, 100, MetricTemperatureC}, // x = 4
		{26, 50, 100, MetricTemperatureC},
		{17, 50, 125, MetricTemperatureC}, // x = 5
		{16, 50, 150, MetricTemperatureC}, // x = 6
		{12, 50, 200, MetricTemperatureC}, // x = 10 — начало открытого диапазона
		{32, 50, 200, MetricTemperatureC},
		{-5, 50, 232, MetricTemperatureC},    // x = 27: 200 + 100 × (27 − 10) / (63 − 10) = 232,08…
		{85, 50, 300, MetricTemperatureC},    // x = 63 — предел датчика
		{-40, 50, 298, MetricTemperatureC},   // x = 62
		{120, 50, 300, MetricTemperatureC},   // вне шкалы измерения: постоянно 300
		{22, 40, 50, MetricHumidityPct},      // x = 10
		{22, 35, 75, MetricHumidityPct},      // x = 15
		{22, 65, 75, MetricHumidityPct},      // симметрично
		{22, 30, 100, MetricHumidityPct},     // x = 20
		{22, 20, 150, MetricHumidityPct},     // x = 30 — начало открытого диапазона
		{22, 95, 188, MetricHumidityPct},     // x = 45: 150 + 50 × 15/20 = 187,5 → 188
		{22, 0, 200, MetricHumidityPct},      // x = 50 — предел шкалы
		{22, 100, 200, MetricHumidityPct},    // x = 50
		{22, -20, 200, MetricHumidityPct},    // вне шкалы: постоянно 200
		{22, 52.5, 13, MetricHumidityPct},    // x = 2,5 → 12,5 → 13: половина вверх
		{23.5, 52.5, 38, MetricTemperatureC}, // 37,5 против 12,5
	} {
		r := Calculate(now, 0, tc.temperature, tc.humidity)
		assert.Equal(t, tc.want, r.AQI, "%v °C, %v %%", tc.temperature, tc.humidity)
		assert.Equal(t, tc.dominant, r.Dominant, "%v °C, %v %%", tc.temperature, tc.humidity)
	}
}

// Равенство под-индексов — приоритет CO2_PPM > TEMPERATURE_C >
// HUMIDITY_PCT; округление — после максимума (06, раздел 5.2).
func TestCalculate_TieAndRounding(t *testing.T) {
	t.Parallel()
	r := Calculate(now, 800, 20, 40) // все три под-индекса = 50
	assert.Equal(t, int32(50), r.AQI)
	assert.Equal(t, MetricCO2PPM, r.Dominant)

	r = Calculate(now, 0, 20, 40) // температура и влажность = 50
	assert.Equal(t, MetricTemperatureC, r.Dominant)

	// 801 ppm → 50,25 → 50; температура 20,01 °C (x = 1,99) → 49,75 → 50:
	// доминирует CO₂ по неокруглённому значению, а не по округлённому.
	r = Calculate(now, 801, 20.01, 50)
	assert.Equal(t, int32(50), r.AQI)
	assert.Equal(t, MetricCO2PPM, r.Dominant)

	// Половина — вверх: 810 ppm → 52,5 → 53.
	assert.Equal(t, int32(53), Calculate(now, 810, 22, 50).AQI)
}

// Версия выбирается по observed_at показания, а не по времени расчёта:
// показание до вступления версии 2 при переигрывании получает индекс
// версии 1 — как при первой обработке (06, раздел 5.2).
func TestCalculate_VersionByObservedAt(t *testing.T) {
	t.Parallel()
	v2 := Latest().EffectiveFrom
	before, at := v2.Add(-time.Millisecond), v2

	// Влажность 95 % (x = 45): версия 1 — постоянное I_high = 200,
	// версия 2 — интерполяция 187,5 → 188.
	r1 := Calculate(before, 400, 22, 95)
	assert.Equal(t, int32(1), r1.FormulaVersion)
	assert.Equal(t, int32(200), r1.AQI)
	r2 := Calculate(at, 400, 22, 95)
	assert.Equal(t, int32(2), r2.FormulaVersion)
	assert.Equal(t, int32(188), r2.AQI)

	// Температура −5 °C (x = 27): версия 1 — 300, версия 2 — 232.
	assert.Equal(t, int32(300), Calculate(before, 400, -5, 50).AQI)
	assert.Equal(t, int32(232), Calculate(at, 400, -5, 50).AQI)

	// Внутри замкнутых диапазонов версии совпадают.
	for _, c := range [][3]float64{{1200, 22, 50}, {400, 17, 50}, {400, 22, 35}, {5000, 32, 20}} {
		a, b := Calculate(before, c[0], c[1], c[2]), Calculate(at, c[0], c[1], c[2])
		assert.Equal(t, a.AQI, b.AQI, "%v", c)
		assert.Equal(t, a.Dominant, b.Dominant, "%v", c)
	}
	assert.Equal(t, int32(1), Current(time.Unix(0, 0)).Number, "до всех версий — первая")
}

// Таблицы всех версий непротиворечивы (06, раздел 5.3) — иначе процесс
// не стартует.
func TestCheck_Versions(t *testing.T) {
	t.Parallel()
	require.NoError(t, Check())
	assert.Equal(t, int32(2), Latest().Number)
}

// Проверка при старте ловит каждое нарушение 06, раздел 5.3, — в том
// числе прежнюю таблицу CO₂ «800 | 801» (диапазоны не смежны).
func TestCheck_Inconsistent(t *testing.T) {
	t.Parallel()
	base := Versions()
	clone := func() []Version {
		out := make([]Version, len(base))
		for i, v := range base {
			out[i] = v
			for j := range v.Scales {
				out[i].Scales[j].Segments = append([]Segment(nil), v.Scales[j].Segments...)
			}
		}
		return out
	}
	for name, mut := range map[string]func([]Version) []Version{
		"нет версий": func([]Version) []Version { return nil },
		"«800 | 801»": func(vs []Version) []Version {
			vs[1].Scales[0].Segments[1].Low = 801
			return vs
		},
		"первый не с нуля": func(vs []Version) []Version {
			vs[1].Scales[1].Segments[0].Low = 1
			return vs
		},
		"последний закрыт": func(vs []Version) []Version {
			s := vs[1].Scales[2].Segments
			s[len(s)-1].High = 60
			return vs
		},
		"индекс перекрывается": func(vs []Version) []Version {
			vs[1].Scales[0].Segments[2].ILow = 90
			return vs
		},
		"индекс выше 500": func(vs []Version) []Version {
			vs[1].Scales[0].Segments[5].IHigh = 501
			return vs
		},
		"перевёрнутый диапазон": func(vs []Version) []Version {
			vs[1].Scales[0].Segments[0].High = 0
			return vs
		},
		"порядок метрик": func(vs []Version) []Version {
			vs[1].Scales[0], vs[1].Scales[1] = vs[1].Scales[1], vs[1].Scales[0]
			return vs
		},
		"версии не по порядку": func(vs []Version) []Version {
			vs[1].EffectiveFrom = vs[0].EffectiveFrom
			return vs
		},
	} {
		err := check(mut(clone()))
		require.ErrorIs(t, err, ErrInconsistent, name)
	}
	require.NoError(t, check(clone()), "копия без изменений непротиворечива")
}

// Открытый диапазон версии 2 начинается ровно там, где кончается
// допустимое проверкой схемы значение (R0.6.1): постоянный участок
// I_high недостижим для принятого показания. Расхождение пределов
// проверки и шкалы требует новой версии методики (06, раздел 5.4).
func TestVersion2_OpenRangeEndsAtSchemaLimit(t *testing.T) {
	t.Parallel()
	v := Latest()
	open := func(s Scale) float64 { return s.Segments[len(s.Segments)-1].Low }
	assert.InDelta(t, domain.MaxCO2PPM, open(v.Scales[0]), 0)
	assert.InDelta(t, math.Max(v.Scales[1].Comfort-domain.MinTemperatureC, domain.MaxTemperatureC-v.Scales[1].Comfort),
		open(v.Scales[1]), 0)
	assert.InDelta(t, math.Max(v.Scales[2].Comfort-domain.MinHumidityPct, domain.MaxHumidityPct-v.Scales[2].Comfort),
		open(v.Scales[2]), 0)
}

// Неизмеримое значение (NaN) не выглядит хорошим: под-индекс — верхний.
func TestSubIndex_NaN(t *testing.T) {
	t.Parallel()
	r := Calculate(now, math.NaN(), 22, 50)
	assert.Equal(t, int32(500), r.AQI)
	assert.Equal(t, MetricCO2PPM, r.Dominant)
	assert.Equal(t, int32(300), Calculate(now, 400, math.NaN(), 50).AQI)
}
