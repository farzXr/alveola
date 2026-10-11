package domain

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"time"
)

// Resolution — разрешение истории (alveola.aggregation.v1.Resolution без
// префикса).
type Resolution string

// Разрешения.
const (
	ResolutionRaw  Resolution = "RAW"
	ResolutionHour Resolution = "HOUR"
	ResolutionDay  Resolution = "DAY"
)

// Пределы запроса истории (OpenAPI, getTelemetryHistory; 06-data-contracts.md,
// раздел 4.4, «Что читает каждый уровень»).
const (
	// MaxRawWindow — наибольшая ширина окна сырых показаний: «сырые
	// показания доступны за любой период в пределах срока хранения, но
	// одним запросом — не более чем за 24 часа».
	MaxRawWindow = 24 * time.Hour
	// MaxHourWindow — наибольшая ширина окна часовых агрегатов: 90 суток.
	MaxHourWindow = 90 * 24 * time.Hour
	// DefaultMaxPoints — предел числа точек по умолчанию.
	DefaultMaxPoints = 5000
	// MaxMaxPoints — наибольшее значение параметра maxPoints.
	MaxMaxPoints = 20000
)

// AggregateValue — среднее и максимум метрики в интервале (сообщение
// AggregateValue).
type AggregateValue struct {
	Avg float64
	Max float64
}

// AggregatePoint — точка агрегата (сообщение AggregatePoint): отдельный
// тип, а не RawPoint с необязательными полями (aggregation.proto).
type AggregatePoint struct {
	// BucketStart — начало часа либо суток (UTC).
	BucketStart  time.Time
	CO2PPM       AggregateValue
	TemperatureC AggregateValue
	HumidityPct  AggregateValue
	AQI          AggregateValue
	// Samples — число показаний в интервале: без него час с одним
	// показанием выглядит так же, как час со ста двадцатью.
	Samples           int64
	AQIFormulaVersion int32
}

// Step — длительность интервала агрегата разрешения r; у сырых — 0.
func (r Resolution) Step() time.Duration {
	switch r {
	case ResolutionHour:
		return time.Hour
	case ResolutionDay:
		return 24 * time.Hour
	case ResolutionRaw:
		return 0
	default:
		return 0
	}
}

// coarser — следующее, более грубое разрешение; у суточного — нет.
func (r Resolution) coarser() (Resolution, bool) {
	switch r {
	case ResolutionRaw:
		return ResolutionHour, true
	case ResolutionHour:
		return ResolutionDay, true
	case ResolutionDay:
		return "", false
	default:
		return "", false
	}
}

// ErrWindowTooWide — окно или число точек превышают допустимые для
// разрешения. Разрешение НЕ понижается молча (FR-25; aggregation.proto,
// GetHistory): клиент получает отказ с допустимым разрешением и шириной
// окна и перезапрашивает.
var ErrWindowTooWide = errors.New("aggregation: окно истории шире допустимого")

// WindowTooWide — подробности отказа: допустимое разрешение для
// запрошенного окна и наибольшая ширина окна запрошенного разрешения.
type WindowTooWide struct {
	Requested Resolution
	// Allowed — наиболее подробное разрешение, при котором запрошенное
	// окно укладывается в пределы.
	Allowed Resolution
	// MaxWindow — наибольшая ширина окна для запрошенного разрешения при
	// этом maxPoints.
	MaxWindow time.Duration
}

func (e *WindowTooWide) Error() string {
	return fmt.Sprintf("%s: разрешение %s — окно не шире %s, допустимое для этого окна — %s",
		ErrWindowTooWide, e.Requested, e.MaxWindow, e.Allowed)
}

func (e *WindowTooWide) Unwrap() error { return ErrWindowTooWide }

// Buckets — число интервалов разрешения r в окне [from, to): верхняя
// граница числа точек агрегата одной версии методики.
func Buckets(r Resolution, from, to time.Time) int64 {
	step := r.Step()
	if step == 0 || !from.Before(to) {
		return 0
	}
	start := from.Truncate(step)
	return int64(math.Ceil(float64(to.Sub(start)) / float64(step)))
}

// MaxWindow — наибольшая ширина окна разрешения r при пределе maxPoints:
// сырые — 24 ч; часовые — 90 суток и не больше maxPoints часов; суточные —
// maxPoints суток (у суточных своего предела ширины нет: окно ограничено
// сроком хранения, и запрос глубже срока не отвергается, а получает
// availableFrom).
func MaxWindow(r Resolution, maxPoints int) time.Duration {
	switch r {
	case ResolutionRaw:
		return MaxRawWindow
	case ResolutionHour:
		return min(MaxHourWindow, time.Duration(maxPoints)*time.Hour)
	case ResolutionDay:
		return time.Duration(maxPoints) * 24 * time.Hour
	default:
		return time.Duration(maxPoints) * 24 * time.Hour
	}
}

// fits — укладывается ли окно ширины width (агрегатов в effective —
// buckets) в пределы разрешения r.
func fits(r Resolution, width time.Duration, buckets func(Resolution) int64, maxPoints int) bool {
	switch r {
	case ResolutionRaw:
		return width <= MaxRawWindow
	case ResolutionHour:
		return width <= MaxHourWindow && buckets(r) <= int64(maxPoints)
	case ResolutionDay:
		return buckets(r) <= int64(maxPoints)
	default:
		return buckets(r) <= int64(maxPoints)
	}
}

// CheckWindow проверяет окно запроса [from, to) разрешения r: ширина —
// по запрошенному окну (контракт: «для raw ширина окна (to − from) не
// более 24 часов»), число интервалов агрегата — по фактически доступному
// [effectiveFrom, to). Отказ — *WindowTooWide с допустимым разрешением.
// Число сырых точек заранее неизвестно: его проверяет чтение
// (TooManyRawPoints).
func CheckWindow(r Resolution, from, to, effectiveFrom time.Time, maxPoints int) error {
	buckets := func(res Resolution) int64 { return Buckets(res, effectiveFrom, to) }
	width := to.Sub(from)
	if fits(r, width, buckets, maxPoints) {
		return nil
	}
	return &WindowTooWide{Requested: r, Allowed: allowed(r, width, buckets, maxPoints), MaxWindow: MaxWindow(r, maxPoints)}
}

// allowed — наиболее подробное разрешение грубее r, в которое окно
// укладывается; если ни одно — самое грубое.
func allowed(r Resolution, width time.Duration, buckets func(Resolution) int64, maxPoints int) Resolution {
	for res, ok := r.coarser(); ok; res, ok = res.coarser() {
		if fits(res, width, buckets, maxPoints) || res == ResolutionDay {
			return res
		}
	}
	return ResolutionDay
}

// TooManyRawPoints — отказ по числу сырых точек: в окне шириной width
// count показаний при пределе maxPoints. Допустимая ширина — доля окна,
// в которую при той же частоте помещается maxPoints точек.
func TooManyRawPoints(width time.Duration, count int64, maxPoints int) error {
	maxWindow := time.Duration(float64(width) * float64(maxPoints) / float64(count)).Truncate(time.Second)
	return &WindowTooWide{Requested: ResolutionRaw, Allowed: ResolutionHour, MaxWindow: maxWindow}
}

// FormulaVersions — версии методики, встреченные в точках, по
// возрастанию (aqi_formula_versions; 06, раздел 5.4). Пустой ряд — пустой
// перечень: версий в пустом окне нет.
func FormulaVersions(versions []int32) []int32 {
	out := slices.Clone(versions)
	slices.Sort(out)
	return slices.Compact(out)
}
