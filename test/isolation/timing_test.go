//go:build isolation

package isolation

import (
	"fmt"
	"math"
	"slices"
	"time"
)

// Сравнение времени ответа «чужой ресурс» и «несуществующий ресурс»
// (10-test-strategy.md, раздел 5, шаг 4: защита от тайминг-атаки —
// операция «ресурс найден, но чужой» обычно выполняет больше работы).
//
// Метод — парные замеры и критерий знаков:
//
//   - запросы идут парами (чужой, несуществующий) в случайном порядке
//     внутри пары, пара за парой: медленный дрейф среды (сборка мусора,
//     соседние контейнеры CI, прогрев кэшей) действует на оба запроса
//     пары одинаково и в разности d = t(чужой) − t(несуществующий)
//     взаимно вычитается;
//   - статистика сдвига — медиана разностей: выбросы (пауза планировщика
//     на 50 мс в одном запросе) её не сдвигают, тогда как среднее
//     испортил бы один такой выброс;
//   - значимость — критерий знаков (доля d > 0 при нулевой гипотезе
//     равна ½), он не предполагает никакой формы распределения времени
//     ответа, а у времени ответа тяжёлый правый хвост, и t-критерий здесь
//     неприменим.
//
// Различимость признаётся, только если выполнены ОБА условия: сдвиг
// значим (p < 0,001) И медиана разностей больше практического порога —
// большего из 0,5 мс и 20 % медианы времени ответа для несуществующего
// ресурса. Порог выбран так:
//
//   - его превышает регрессия того рода, от которой защищает шаг 4, —
//     лишний запрос к базе или иная работа только для найденного ресурса:
//     один обмен с PostgreSQL в контейнере стоит 0,5–2 мс;
//   - ниже него остаются различия в микросекунды, неустранимые и в
//     правильной реализации: найденная строка читается со страницы кучи
//     и отбрасывается политикой RLS, отсутствующая — нет. Их значимость
//     при сотнях пар достижима, но через сеть, TLS и балансировщик с
//     джиттером в миллисекунды они не извлекаются за реалистичное число
//     запросов; требование «сопоставимое время ответа» шага 4 о них, а не
//     о равенстве до микросекунды;
//   - относительная часть (20 %) не даёт порогу стать строже шума на
//     медленной машине CI, где каждый ответ занимает десятки миллисекунд.
//
// Одно лишь «значимо» роняло бы набор на микросекундных различиях, одно
// лишь «больше порога» — на случайном выбросе медианы при малой выборке;
// чувствительность и устойчивость к шуму детектора проверяет
// TestTimingDetector на синтетических выборках.
const (
	timingAlpha       = 0.001
	timingAbsFloor    = 500 * time.Microsecond
	timingRelFloor    = 0.20
	timingPairs       = 150
	timingWarmupPairs = 20
)

// timingVerdict — итог сравнения двух парных выборок.
type timingVerdict struct {
	MedianDiff  time.Duration // медиана t(чужой) − t(несуществующий)
	Threshold   time.Duration // практический порог
	P           float64       // двусторонний p критерия знаков
	Positive, N int           // число d > 0 и число ненулевых d
}

// Distinguishable — время ответа выдаёт существование ресурса.
func (v timingVerdict) Distinguishable() bool {
	return v.P < timingAlpha && absDuration(v.MedianDiff) > v.Threshold
}

func (v timingVerdict) String() string {
	return fmt.Sprintf("медиана разности %v (порог %v), критерий знаков: %d из %d положительны, p = %.2g",
		v.MedianDiff, v.Threshold, v.Positive, v.N, v.P)
}

// compareTimings сравнивает парные выборки: foreign[i] и missing[i]
// измерены в одной паре.
func compareTimings(foreign, missing []time.Duration) timingVerdict {
	n := min(len(foreign), len(missing))
	diffs := make([]time.Duration, n)
	var v timingVerdict
	for i := range n {
		diffs[i] = foreign[i] - missing[i]
		switch {
		case diffs[i] > 0:
			v.Positive++
			v.N++
		case diffs[i] < 0:
			v.N++
		}
	}
	v.MedianDiff = median(diffs)
	v.Threshold = max(timingAbsFloor, time.Duration(timingRelFloor*float64(median(missing[:n]))))
	v.P = signTestP(v.Positive, v.N)
	return v
}

// signTestP — двусторонний p критерия знаков: k положительных из n при
// вероятности ½, нормальное приближение с поправкой на непрерывность
// (n ≥ 100 в наборе, приближение точно до третьего знака).
func signTestP(k, n int) float64 {
	if n == 0 {
		return 1
	}
	z := (math.Abs(float64(k)-float64(n)/2) - 0.5) / math.Sqrt(float64(n)/4)
	if z < 0 {
		return 1
	}
	return math.Erfc(z / math.Sqrt2)
}

func median(xs []time.Duration) time.Duration {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}
