package aqi

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Значения по точкам перелома 06-data-contracts.md, раздел 5.3: границы
// диапазонов, середины и открытые справа диапазоны.
func TestCalculate_Breakpoints(t *testing.T) {
	t.Parallel()
	// Температура 22 °C и влажность 50 % — нулевые под-индексы: результат
	// определяет CO₂.
	for co2, want := range map[float64]int32{
		0:     0,
		400:   25,
		800:   50, // граница принадлежит следующему диапазону: [800, 1000)
		900:   75,
		1000:  100,
		1200:  125,
		1400:  150,
		2000:  200,
		3500:  250,
		5000:  300,
		22500: 400,
		40000: 500,
		90000: 500, // дальше 40000 ppm — постоянно 500
	} {
		r := Calculate(co2, 22, 50)
		assert.Equal(t, want, r.AQI, "CO₂ %v ppm", co2)
		assert.Equal(t, MetricCO2PPM, r.Dominant, "CO₂ %v ppm", co2)
		assert.Equal(t, int32(1), r.FormulaVersion)
	}
}

// Двусторонние метрики считаются по |C − комфорт| — одинаково для
// отклонения в обе стороны.
func TestCalculate_TwoSidedMetrics(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		temperature, humidity float64
		want                  int32
		dominant              Metric
	}{
		{20, 50, 50, MetricTemperatureC},  // x = 2 — начало [2, 4)
		{24, 50, 50, MetricTemperatureC},  // симметрично
		{17, 50, 125, MetricTemperatureC}, // x = 5
		{27, 50, 125, MetricTemperatureC},
		{-5, 50, 300, MetricTemperatureC}, // x = 27, открытый диапазон: I_high
		{22, 35, 75, MetricHumidityPct},   // x = 15
		{22, 65, 75, MetricHumidityPct},
		{22, 95, 200, MetricHumidityPct}, // x = 45, открытый диапазон: I_high
	} {
		r := Calculate(400, tc.temperature, tc.humidity)
		assert.Equal(t, tc.want, r.AQI, "%v °C, %v %%", tc.temperature, tc.humidity)
		assert.Equal(t, tc.dominant, r.Dominant, "%v °C, %v %%", tc.temperature, tc.humidity)
	}
}

// Равенство под-индексов — приоритет CO2_PPM > TEMPERATURE_C >
// HUMIDITY_PCT; округление — после максимума (06, раздел 5.2).
func TestCalculate_TieAndRounding(t *testing.T) {
	t.Parallel()
	r := Calculate(800, 20, 40) // все три под-индекса = 50
	assert.Equal(t, int32(50), r.AQI)
	assert.Equal(t, MetricCO2PPM, r.Dominant)

	r = Calculate(0, 20, 40) // температура и влажность = 50
	assert.Equal(t, MetricTemperatureC, r.Dominant)

	// 801 ppm → 50,25 → 50; температура 20,01 °C (x = 1,99) → 49,75 → 50:
	// доминирует CO₂ по неокруглённому значению, а не по округлённому.
	r = Calculate(801, 20.01, 50)
	assert.Equal(t, int32(50), r.AQI)
	assert.Equal(t, MetricCO2PPM, r.Dominant)

	// Половина — вверх: 810 ppm → 52,5 → 53.
	assert.Equal(t, int32(53), Calculate(810, 22, 50).AQI)
}

// Отрицательная концентрация (неисправный датчик) не даёт индекса ниже
// нуля.
func TestCalculate_NegativeClampsToFirstRange(t *testing.T) {
	t.Parallel()
	assert.Equal(t, int32(0), Calculate(-100, 22, 50).AQI)
}
