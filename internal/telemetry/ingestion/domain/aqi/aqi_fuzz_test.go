package aqi

import (
	"math"
	"testing"
	"time"
)

// Fuzz-тесты свойств методики (10-test-strategy.md: «fuzz-тесты —
// монотонность под-индексов и границы шкалы 0..500»; 06-data-contracts.md,
// раздел 5.3, «Проверяемое свойство для фаззинга»).
//
// Формулировка свойства — по x, а не по измеренному значению: для
// двусторонних метрик под-индекс по измеренному значению убывает при
// росте от 16 к 20 °C, и тест «рост значения не уменьшает под-индекс» для
// них ложен. Поэтому каждая цель переводит x в измеренное значение
// (C = комфорт + x) и проверяет под-индекс как функцию x.
//
// В make test (шаг 3 CI) цели выполняются на начальном наборе: точках
// перелома и значениях вне шкалы — как обычные тесты. Поиск новых входов
// — make fuzz (FUZZTIME на цель), тоже шаг 3 CI. Найденный отказ Go
// записывает в testdata/fuzz/<цель>/ — файл коммитится и становится
// регрессионным входом.

// value — измеренное значение, которому соответствует отклонение x.
func value(s Scale, x float64) float64 {
	if math.IsNaN(s.Comfort) {
		return x
	}
	return s.Comfort + x
}

// lipschitz — наибольший наклон шкалы: |I(x2) − I(x1)| ≤ L·|x2 − x1| у
// непрерывной кусочно-линейной функции, в том числе на границах
// диапазонов.
func lipschitz(s Scale) float64 {
	var l float64
	for _, seg := range s.Segments {
		if !math.IsInf(seg.High, 1) {
			l = math.Max(l, (seg.IHigh-seg.ILow)/(seg.High-seg.Low))
		}
	}
	return l
}

// seedBreakpoints — начальный набор: каждая граница каждой шкалы каждой
// версии, точки чуть левее границ, середины диапазонов и значения вне
// шкалы.
func seedBreakpoints(add func(metric uint8, x float64)) {
	for _, v := range versions {
		for m, s := range v.Scales {
			for _, seg := range s.Segments {
				add(uint8(m), seg.Low)
				// Левее границы на 1e-7, а не на один шаг float64: x
				// переводится в измеренное значение (22 + x), и сдвиг на
				// шаг у 10 °C округляется обратно в границу.
				add(uint8(m), seg.Low-1e-7)
				if !math.IsInf(seg.High, 1) {
					add(uint8(m), (seg.Low+seg.High)/2)
				}
			}
			add(uint8(m), 1e6)
			add(uint8(m), -1)
		}
	}
}

func finite(xs ...float64) bool {
	for _, x := range xs {
		if math.IsNaN(x) || math.IsInf(x, 0) || math.Abs(x) > 1e12 {
			return false
		}
	}
	return true
}

// Под-индекс монотонно не убывает при росте x — в каждой версии.
func FuzzSubIndex_MonotoneInX(f *testing.F) {
	seedBreakpoints(func(m uint8, x float64) { f.Add(m, x, x+0.001) })
	f.Add(uint8(1), 9.999, 10.0)
	f.Add(uint8(2), 29.999, 30.0)
	f.Fuzz(func(t *testing.T, metric uint8, x1, x2 float64) {
		if !finite(x1, x2) {
			return
		}
		x1, x2 = math.Abs(x1), math.Abs(x2)
		if x1 > x2 {
			x1, x2 = x2, x1
		}
		for _, v := range versions {
			s := v.Scales[int(metric)%len(v.Scales)]
			i1, i2 := s.SubIndex(value(s, x1)), s.SubIndex(value(s, x2))
			if i1 > i2 {
				t.Fatalf("версия %d, %s: I(%v) = %v > I(%v) = %v", v.Number, s.Metric, x1, i1, x2, i2)
			}
		}
	})
}

// Под-индекс лежит в [0, 500] при любом измеренном значении, включая
// значения вне шкалы измерения и NaN.
func FuzzSubIndex_Bounds(f *testing.F) {
	seedBreakpoints(func(m uint8, x float64) { f.Add(m, x) })
	f.Add(uint8(0), math.NaN())
	f.Add(uint8(1), math.Inf(-1))
	f.Add(uint8(2), math.Inf(1))
	f.Fuzz(func(t *testing.T, metric uint8, c float64) {
		for _, v := range versions {
			s := v.Scales[int(metric)%len(v.Scales)]
			if i := s.SubIndex(c); !(i >= 0 && i <= Max) {
				t.Fatalf("версия %d, %s: I(%v) = %v вне [0, %d]", v.Number, s.Metric, c, i, Max)
			}
		}
	})
}

// Под-индекс непрерывен — в том числе на границах диапазонов: изменение
// x на ε меняет индекс не больше, чем на L·ε, где L — наибольший наклон
// шкалы. Свойство обязательно для версий с Continuous = true; версия 1
// ему не удовлетворяет по построению (скачок на открытом диапазоне,
// описание versions) и здесь не проверяется.
func FuzzSubIndex_ContinuousAtBoundaries(f *testing.F) {
	seedBreakpoints(func(m uint8, x float64) { f.Add(m, x, 1e-6) })
	f.Add(uint8(1), 10.0, 1e-9)
	f.Add(uint8(2), 30.0, 1e-9)
	f.Fuzz(func(t *testing.T, metric uint8, x, eps float64) {
		if !finite(x, eps) {
			return
		}
		x, eps = math.Abs(x), math.Mod(math.Abs(eps), 10)
		for _, v := range versions {
			if !v.Continuous {
				continue
			}
			s := v.Scales[int(metric)%len(v.Scales)]
			x1, x2 := value(s, x), value(s, x+eps)
			// Перевод в измеренное значение округляет; наклон
			// сравнивается с фактическим приращением аргумента.
			d := math.Abs(x2 - x1)
			delta := math.Abs(s.SubIndex(x2) - s.SubIndex(x1))
			if delta > lipschitz(s)*d+1e-9 {
				t.Fatalf("версия %d, %s: разрыв между x = %v и x + %v: ΔI = %v > %v",
					v.Number, s.Metric, x, eps, delta, lipschitz(s)*d)
			}
		}
	})
}

// Сводный индекс — целое в [0, 500], равен округлённому максимуму
// под-индексов версии, действующей на observed_at; доминирующая метрика
// — с наибольшим под-индексом, при равенстве — по приоритету.
func FuzzCalculate_Scale(f *testing.F) {
	f.Add(int64(0), 400.0, 22.0, 50.0)
	f.Add(now.UnixMilli(), 1200.0, 22.0, 50.0)
	f.Add(now.UnixMilli(), 800.0, 20.0, 40.0)
	f.Add(now.UnixMilli(), 40000.0, 85.0, 0.0)
	f.Add(now.UnixMilli(), -5.0, -40.0, 100.0)
	f.Add(Latest().EffectiveFrom.UnixMilli()-1, 400.0, -5.0, 95.0)
	f.Fuzz(func(t *testing.T, observedMillis int64, co2, temperature, humidity float64) {
		at := time.UnixMilli(observedMillis).UTC()
		r := Calculate(at, co2, temperature, humidity)
		v := Current(at)
		if r.FormulaVersion != v.Number {
			t.Fatalf("версия %d вместо %d для %v", r.FormulaVersion, v.Number, at)
		}
		if r.AQI < 0 || r.AQI > Max {
			t.Fatalf("AQI %d вне [0, %d]", r.AQI, Max)
		}
		subs := [3]float64{v.Scales[0].SubIndex(co2), v.Scales[1].SubIndex(temperature), v.Scales[2].SubIndex(humidity)}
		best := 0
		for i := 1; i < 3; i++ {
			if subs[i] > subs[best] {
				best = i
			}
		}
		if r.Dominant != v.Scales[best].Metric {
			t.Fatalf("доминирует %s, ожидается %s (%v)", r.Dominant, v.Scales[best].Metric, subs)
		}
		if want := int32(math.Round(math.Min(math.Max(subs[best], 0), Max))); r.AQI != want {
			t.Fatalf("AQI %d, ожидается %d", r.AQI, want)
		}
	})
}
