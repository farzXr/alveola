// Package aqi — сводный индекс качества воздуха в помещении
// (06-data-contracts.md, раздел 5; C4 L4 10b/06-aqi-calculator.puml;
// решение Р-4 и FR-20: индекс рассчитывается здесь и нигде больше).
//
// Метод — кусочно-линейная интерполяция US EPA по ОТКЛОНЕНИЮ от
// комфортного значения (раздел 5.2), точки перелома — раздел 5.3.
// Методика версионирована (раздел 5.4): каждое показание несёт номер
// версии, по которой посчитан его индекс, версия выбирается по
// observed_at показания, а не по времени расчёта, и исторические данные
// не пересчитываются.
//
// Расчёт — чистая функция без состояния: таблицы версий заданы в коде,
// проверяются при старте процесса (Check) и не меняются в течение его
// жизни.
package aqi

import (
	"errors"
	"fmt"
	"math"
	"time"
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

// Max — верхняя граница шкалы.
const Max = 500

// Segment — диапазон [Low, High) величины x и соответствующий ему
// диапазон индекса [ILow, IHigh] (06, раздел 5.2). High = +Inf —
// последний диапазон, открытый справа: индекс в нём постоянен и равен
// IHigh.
type Segment struct {
	Low, High   float64
	ILow, IHigh float64
}

// Scale — точки перелома одной метрики. Comfort — комфортное значение
// двусторонней метрики (x = |C − Comfort|); у односторонней (CO₂) —
// NaN, и x = C.
type Scale struct {
	Metric   Metric
	Comfort  float64
	Segments []Segment
}

// x — величина, по которой ищется диапазон (06, раздел 5.2, таблица
// направлений).
func (s Scale) x(c float64) float64 {
	if math.IsNaN(s.Comfort) {
		return c
	}
	return math.Abs(c - s.Comfort)
}

// Version — версия методики: номер, момент вступления в силу и шкалы
// трёх метрик в порядке приоритета при равенстве под-индексов
// (CO2_PPM > TEMPERATURE_C > HUMIDITY_PCT, раздел 5.2).
type Version struct {
	Number int32
	// EffectiveFrom — с какого observed_at показания действует версия.
	EffectiveFrom time.Time
	// Continuous — версия обязана быть непрерывной на границах
	// диапазонов (свойство fuzz-теста, раздел 5.3). Версия 1 этому
	// свойству не удовлетворяет по построению (см. versions).
	Continuous bool
	Scales     [3]Scale
}

// Result — индекс показания.
type Result struct {
	// AQI — сводный индекс 0..500.
	AQI int32
	// Dominant — метрика с наибольшим под-индексом.
	Dominant Metric
	// FormulaVersion — версия методики.
	FormulaVersion int32
}

// Наибольшее отклонение, допустимое проверкой схемы показания
// (domain.Reading.Validate, R0.6.1): температура −40…85 °C при комфорте
// 22 °C, влажность 0…100 % при комфорте 50 %. Значения повторены, а не
// вычислены из пределов проверки: шкала — часть контракта методики (06,
// раздел 5.4), и изменение пределов проверки не должно молча менять
// индекс уже выпущенной версии. Совпадение проверяет тест
// TestVersion2_OpenRangeEndsAtSchemaLimit: при расхождении нужна новая
// версия методики.
const (
	maxTemperatureDeviation = 63 // max(22 − (−40), 85 − 22)
	maxHumidityDeviation    = 50 // max(50 − 0, 100 − 50)
)

// versions — версии методики по возрастанию номера и момента вступления
// в силу.
//
// Версия 1 (R0.3.4) — буквальное прочтение раздела 5.2: последний
// диапазон температуры [10, ∞) и влажности [30, ∞) «даёт постоянное
// значение I_high». На границе x = 10 °C индекс скачком переходит от 200
// к 300, на x = 30 п. п. — от 150 к 200, что противоречит свойству
// «непрерывен на границах диапазонов» того же документа (раздел 5.3).
// Версия сохранена: ею посчитаны показания, записанные до R0.6.2, и
// показание с observed_at раньше вступления версии 2 при переигрывании
// получает тот же индекс, что при первой обработке (раздел 5.2, третье
// правило).
//
// Версия 2 (R0.6.2) — решение противоречия: последний диапазон
// интерполируется от x_low до НАИБОЛЬШЕГО ОТКЛОНЕНИЯ, ДОПУСТИМОГО
// ПРОВЕРКОЙ СХЕМЫ, и постоянен за ним. Так таблица 5.3 уже записывает
// CO₂: «[5000, ∞) — 300–500, при x ≥ 40000 — 500», где 40000 ppm —
// верхний предел измерения; то же правило для температуры (63 °C
// отклонения — граница −40…85 °C) и влажности (50 п. п. — граница
// 0…100 %). Точки перелома и диапазоны индекса не меняются, шкала
// непрерывна и монотонна, а постоянный участок «I_high» остаётся за
// пределом измерения, то есть недостижим для принятого показания.
// Отклонённые варианты: постоянное I_low на открытом диапазоне (подпись
// «200–300» стала бы ложной — индекс температуры не превышал бы 200) и
// продолжение наклона предыдущего диапазона (вводит точки перелома,
// которых нет в документе). Решение передано в R0.10.6 для правки 06,
// раздел 5.2.
var versions = []Version{
	{
		Number:        1,
		EffectiveFrom: time.Unix(0, 0).UTC(),
		Continuous:    false,
		Scales: [3]Scale{
			{Metric: MetricCO2PPM, Comfort: math.NaN(), Segments: []Segment{
				{0, 800, 0, 50},
				{800, 1000, 50, 100},
				{1000, 1400, 100, 150},
				{1400, 2000, 150, 200},
				{2000, 5000, 200, 300},
				{5000, 40000, 300, 500},
				{40000, math.Inf(1), 500, 500},
			}},
			{Metric: MetricTemperatureC, Comfort: 22, Segments: []Segment{
				{0, 2, 0, 50},
				{2, 4, 50, 100},
				{4, 6, 100, 150},
				{6, 10, 150, 200},
				{10, math.Inf(1), 300, 300},
			}},
			{Metric: MetricHumidityPct, Comfort: 50, Segments: []Segment{
				{0, 10, 0, 50},
				{10, 20, 50, 100},
				{20, 30, 100, 150},
				{30, math.Inf(1), 200, 200},
			}},
		},
	},
	{
		Number: 2,
		// Начало суток выпуска R0.6.2 (UTC): показания с более ранним
		// observed_at считаются по версии 1 и при переигрывании.
		EffectiveFrom: time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC),
		Continuous:    true,
		Scales: [3]Scale{
			{Metric: MetricCO2PPM, Comfort: math.NaN(), Segments: []Segment{
				{0, 800, 0, 50},
				{800, 1000, 50, 100},
				{1000, 1400, 100, 150},
				{1400, 2000, 150, 200},
				{2000, 5000, 200, 300},
				{5000, 40000, 300, 500},
				{40000, math.Inf(1), 500, 500},
			}},
			{Metric: MetricTemperatureC, Comfort: 22, Segments: []Segment{
				{0, 2, 0, 50},
				{2, 4, 50, 100},
				{4, 6, 100, 150},
				{6, 10, 150, 200},
				{10, maxTemperatureDeviation, 200, 300},
				{maxTemperatureDeviation, math.Inf(1), 300, 300},
			}},
			{Metric: MetricHumidityPct, Comfort: 50, Segments: []Segment{
				{0, 10, 0, 50},
				{10, 20, 50, 100},
				{20, 30, 100, 150},
				{30, maxHumidityDeviation, 150, 200},
				{maxHumidityDeviation, math.Inf(1), 200, 200},
			}},
		},
	},
}

// Versions возвращает копию перечня версий (для проверок и отчётов).
func Versions() []Version {
	out := make([]Version, len(versions))
	copy(out, versions)
	return out
}

// Current — версия, действующая для показания с observed_at = at
// (06, раздел 5.2: выбор по effectiveFrom, сравниваемому с observed_at,
// а не со временем расчёта).
func Current(at time.Time) Version {
	v := versions[0]
	for _, c := range versions[1:] {
		if !at.Before(c.EffectiveFrom) {
			v = c
		}
	}
	return v
}

// Latest — последняя версия методики.
func Latest() Version { return versions[len(versions)-1] }

// Calculate рассчитывает индекс показания с опорным временем observedAt
// по версии, действующей на этот момент.
func Calculate(observedAt time.Time, co2PPM, temperatureC, humidityPct float64) Result {
	return Current(observedAt).Calculate(co2PPM, temperatureC, humidityPct)
}

// Calculate рассчитывает индекс по этой версии.
//
// Правила раздела 5.2: сводный индекс — максимум под-индексов; округление
// до целого (половина вверх) — ПОСЛЕ максимума и ограничения шкалой;
// равенство под-индексов разрешается приоритетом CO2_PPM > TEMPERATURE_C >
// HUMIDITY_PCT (порядок Scales).
func (v Version) Calculate(co2PPM, temperatureC, humidityPct float64) Result {
	values := [3]float64{co2PPM, temperatureC, humidityPct}
	best, bestIndex := 0, math.Inf(-1)
	for i, s := range v.Scales {
		// Строгое «больше»: при равенстве остаётся метрика с большим
		// приоритетом.
		if idx := s.SubIndex(values[i]); idx > bestIndex {
			best, bestIndex = i, idx
		}
	}
	value := math.Round(math.Min(math.Max(bestIndex, 0), Max))
	return Result{AQI: int32(value), Dominant: v.Scales[best].Metric, FormulaVersion: v.Number}
}

// SubIndex — под-индекс измеренного значения c: x по направлению
// метрики, диапазон — среди полуоткрытых [Low, High), поэтому любому x
// соответствует ровно один.
//
// Значения, которые проверка схемы не пропускает, обрабатываются
// предсказуемо, а не паникой: отрицательное x (CO₂ ниже нуля) относится
// к первому диапазону, NaN — к последнему («по худшему»): индекс
// неизмеримого значения не должен выглядеть хорошим.
func (s Scale) SubIndex(c float64) float64 {
	x := s.x(c)
	switch {
	case math.IsNaN(x):
		return s.Segments[len(s.Segments)-1].IHigh
	case x < 0:
		x = 0
	}
	for _, seg := range s.Segments {
		if x >= seg.High {
			continue
		}
		if math.IsInf(seg.High, 1) {
			return seg.IHigh
		}
		return seg.ILow + (seg.IHigh-seg.ILow)*(x-seg.Low)/(seg.High-seg.Low)
	}
	return s.Segments[len(s.Segments)-1].IHigh
}

// ErrInconsistent — таблица точек перелома противоречива; процесс не
// стартует (06, раздел 5.3: «молча считать AQI по противоречивой таблице
// хуже, чем не считать вовсе»).
var ErrInconsistent = errors.New("aqi: противоречивая таблица точек перелома")

// Check — проверка непротиворечивости при старте (06, раздел 5.3): версии
// упорядочены по номеру и моменту вступления; у каждой метрики диапазоны
// упорядочены и смежны (конец предыдущего равен началу следующего),
// первый начинается с нуля, последний открыт справа, диапазоны индекса
// не перекрываются (не убывают от диапазона к диапазону) и лежат в
// [0, 500]; приоритет метрик — CO2_PPM, TEMPERATURE_C, HUMIDITY_PCT.
func Check() error { return check(versions) }

func check(vs []Version) error {
	if len(vs) == 0 {
		return fmt.Errorf("%w: нет ни одной версии", ErrInconsistent)
	}
	priority := [3]Metric{MetricCO2PPM, MetricTemperatureC, MetricHumidityPct}
	for i, v := range vs {
		if i > 0 && (v.Number <= vs[i-1].Number || !v.EffectiveFrom.After(vs[i-1].EffectiveFrom)) {
			return fmt.Errorf("%w: версия %d не следует за версией %d", ErrInconsistent, v.Number, vs[i-1].Number)
		}
		for j, s := range v.Scales {
			if s.Metric != priority[j] {
				return fmt.Errorf("%w: версия %d: метрика %d — %s, ожидается %s", ErrInconsistent, v.Number, j, s.Metric, priority[j])
			}
			if err := checkScale(s); err != nil {
				return fmt.Errorf("%w: версия %d, %s: %w", ErrInconsistent, v.Number, s.Metric, err)
			}
		}
	}
	return nil
}

func checkScale(s Scale) error {
	segs := s.Segments
	if len(segs) == 0 {
		return errors.New("нет диапазонов")
	}
	if segs[0].Low != 0 {
		return errors.New("первый диапазон начинается не с нуля")
	}
	if last := segs[len(segs)-1]; !math.IsInf(last.High, 1) || last.ILow != last.IHigh {
		return errors.New("последний диапазон не открыт справа или индекс в нём не постоянен")
	}
	for k, seg := range segs {
		if !(seg.Low < seg.High) {
			return fmt.Errorf("диапазон %d пуст или перевёрнут", k)
		}
		if !(seg.ILow >= 0 && seg.ILow <= seg.IHigh && seg.IHigh <= Max) {
			return fmt.Errorf("диапазон индекса %d вне [0, %d] или перевёрнут", k, Max)
		}
		if k == 0 {
			continue
		}
		prev := segs[k-1]
		if prev.High != seg.Low {
			return fmt.Errorf("диапазоны %d и %d не смежны", k-1, k)
		}
		if seg.ILow < prev.IHigh {
			return fmt.Errorf("диапазоны индекса %d и %d перекрываются", k-1, k)
		}
	}
	return nil
}
