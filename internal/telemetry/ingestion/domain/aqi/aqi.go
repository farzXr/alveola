// Package aqi — сводный индекс качества воздуха в помещении
// (06-data-contracts.md, раздел 5; C4 L4 10b/06-aqi-calculator.puml;
// решение Р-4: индекс рассчитывается здесь и нигде больше).
//
// Метод — кусочно-линейная интерполяция US EPA по ОТКЛОНЕНИЮ от
// комфортного значения, точки перелома — раздел 5.3, версия методики 1.
// Расчёт — чистая функция без состояния.
//
// Объём R0.3.4 — расчёт по версии 1. Выбор версии по effectiveFrom и
// observed_at, проверка непротиворечивости таблиц при старте и
// fuzz-тесты свойств (монотонность по x, границы шкалы 0..500) — задача
// R0.6.2.
package aqi

import (
	"math"
)

// Metric — метрика, доминирующая в индексе; значения — Avro-перечисление
// Metric (06-data-contracts.md, раздел 3.2).
type Metric string

// Метрики.
const (
	MetricUnknown      Metric = "UNKNOWN"
	MetricCO2PPM       Metric = "CO2_PPM"
	MetricTemperatureC Metric = "TEMPERATURE_C"
	MetricHumidityPct  Metric = "HUMIDITY_PCT"
)

// FormulaVersion — версия методики расчёта (06, раздел 5.4): записывается
// в каждое показание и входит в ключ группировки агрегатов.
const FormulaVersion = 1

// Max — верхняя граница шкалы.
const Max = 500

// segment — диапазон [Low, High) отклонения x и соответствующий ему
// диапазон индекса [ILow, IHigh]. High = +Inf — последний диапазон,
// открытый справа: индекс в нём постоянен и равен IHigh (06, раздел 5.2).
type segment struct {
	Low, High   float64
	ILow, IHigh float64
}

// Точки перелома версии 1 (06-data-contracts.md, раздел 5.3).
//
// CO₂: последний диапазон таблицы «[5000, ∞) — 300–500, при x ≥ 40000 —
// 500» записан двумя: интерполяция до 40000 ppm и постоянное значение 500
// дальше.
//
// Температура и влажность: последний диапазон таблицы открыт справа и по
// правилу раздела 5.2 даёт постоянное значение I_high (300 и 200). Это
// правило расходится со свойством непрерывности на границах из того же
// раздела (на x = 10 °C и x = 30 п. п. индекс скачком переходит к I_high);
// реализация следует явному правилу, расхождение передано в R0.6.2 для
// согласования методики.
var (
	co2Segments = []segment{
		{0, 800, 0, 50},
		{800, 1000, 50, 100},
		{1000, 1400, 100, 150},
		{1400, 2000, 150, 200},
		{2000, 5000, 200, 300},
		{5000, 40000, 300, 500},
		{40000, math.Inf(1), 500, 500},
	}
	temperatureSegments = []segment{
		{0, 2, 0, 50},
		{2, 4, 50, 100},
		{4, 6, 100, 150},
		{6, 10, 150, 200},
		{10, math.Inf(1), 200, 300},
	}
	humiditySegments = []segment{
		{0, 10, 0, 50},
		{10, 20, 50, 100},
		{20, 30, 100, 150},
		{30, math.Inf(1), 150, 200},
	}
)

// Комфортные значения двусторонних метрик (06, раздел 5.2).
const (
	comfortTemperatureC = 22
	comfortHumidityPct  = 50
)

// Result — индекс показания.
type Result struct {
	// AQI — сводный индекс 0..500.
	AQI int32
	// Dominant — метрика с наибольшим под-индексом.
	Dominant Metric
	// FormulaVersion — версия методики.
	FormulaVersion int32
}

// Calculate рассчитывает индекс по трём метрикам показания.
//
// Правила раздела 5.2: сводный индекс — максимум под-индексов; округление
// до целого (половина вверх) — ПОСЛЕ максимума и ограничения шкалой;
// равенство под-индексов разрешается приоритетом CO2_PPM > TEMPERATURE_C >
// HUMIDITY_PCT.
func Calculate(co2PPM, temperatureC, humidityPct float64) Result {
	candidates := []struct {
		metric Metric
		index  float64
	}{
		{MetricCO2PPM, subIndex(co2Segments, co2PPM)},
		{MetricTemperatureC, subIndex(temperatureSegments, math.Abs(temperatureC-comfortTemperatureC))},
		{MetricHumidityPct, subIndex(humiditySegments, math.Abs(humidityPct-comfortHumidityPct))},
	}
	best := candidates[0]
	for _, c := range candidates[1:] {
		// Строгое «больше»: при равенстве остаётся метрика с большим
		// приоритетом (порядок в candidates).
		if c.index > best.index {
			best = c
		}
	}
	value := math.Round(math.Min(math.Max(best.index, 0), Max))
	return Result{AQI: int32(value), Dominant: best.metric, FormulaVersion: FormulaVersion}
}

// subIndex — под-индекс отклонения x: диапазон ищется среди полуоткрытых
// интервалов [Low, High), поэтому любому x соответствует ровно один.
// Отрицательное отклонение (CO₂ ниже нуля — неисправный датчик, такое
// показание отвергает проверка схемы, R0.6.1) относится к первому
// диапазону.
func subIndex(segments []segment, x float64) float64 {
	if x < 0 {
		x = 0
	}
	for _, s := range segments {
		if x >= s.High {
			continue
		}
		if math.IsInf(s.High, 1) {
			return s.IHigh
		}
		return s.ILow + (s.IHigh-s.ILow)*(x-s.Low)/(s.High-s.Low)
	}
	return segments[len(segments)-1].IHigh
}
