package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Metric — метрика правила; значения — alveola.common.v1.Metric без
// префикса.
type Metric string

// Метрики.
const (
	MetricCO2PPM       Metric = "CO2_PPM"
	MetricTemperatureC Metric = "TEMPERATURE_C"
	MetricHumidityPct  Metric = "HUMIDITY_PCT"
	MetricAQI          Metric = "AQI"
)

// Operator — оператор сравнения; значения —
// alveola.common.v1.ComparisonOperator без префикса.
type Operator string

// Операторы.
const (
	OperatorGT  Operator = "GT"
	OperatorGTE Operator = "GTE"
	OperatorLT  Operator = "LT"
	OperatorLTE Operator = "LTE"
)

// Severity — критичность; значения — alveola.common.v1.Severity без
// префикса.
type Severity string

// Критичности.
const (
	SeverityInfo     Severity = "INFO"
	SeverityWarning  Severity = "WARNING"
	SeverityCritical Severity = "CRITICAL"
)

// Scope — уровень применения правила (RuleScope, FR-21c).
type Scope string

// Уровни применения.
const (
	ScopeDevice Scope = "DEVICE"
	ScopeSite   Scope = "SITE"
)

// Значения параметров правила по умолчанию и их границы
// (monitoring_rules.proto, ThresholdRule; FR-21a; OpenAPI
// ThresholdRuleCommon).
const (
	// DefaultForDuration — выдержка, если она не задана.
	DefaultForDuration = 60 * time.Second
	// DefaultRepeatInterval — период напоминания, если он не задан.
	DefaultRepeatInterval = 900 * time.Second
	// DefaultSeverity — критичность, если она не задана. Контракт
	// умолчания не называет; «предупреждение» — уровень, с которым
	// правило не поднимает ночную тревогу без явного решения
	// администратора.
	DefaultSeverity = SeverityWarning
	// MaxForDuration — наибольшая выдержка (forDurationSec, maximum
	// 86400).
	MaxForDuration = 24 * time.Hour
	// MinRepeatInterval — наименьший ненулевой период напоминания
	// (10c/11-repeat-scheduler.puml, intervalRule): меньшие значения не
	// добавляют сведений, но умножают расход квоты оповещений. Ноль
	// отключает напоминания.
	MinRepeatInterval = 5 * time.Minute
)

// ErrRuleNotFound — правила нет, оно удалено или принадлежит другой
// организации (неразличимо, FR-51).
var ErrRuleNotFound = errors.New("monitoring: правило не найдено")

// Rule — пороговое правило (строка rules.rules; ThresholdRule).
type Rule struct {
	ID       uuid.UUID
	TenantID uuid.UUID
	Scope    Scope
	DeviceID uuid.UUID // при Scope = DEVICE
	SiteID   uuid.UUID // при Scope = SITE
	Metric   Metric
	Operator Operator
	Value    float64
	// Hysteresis — порог возврата; nil — не задан, действует умолчание
	// по оператору (HysteresisOrDefault).
	Hysteresis  *float64
	ForDuration time.Duration
	// RepeatInterval — период напоминания (R0.7.4); 0 — без напоминаний.
	RepeatInterval time.Duration
	Severity       Severity
	Enabled        bool
	CreatedAt      time.Time
	UpdatedAt      time.Time
	// EffectiveSiteID — площадка, в области действия которой правило видно
	// (FR-57, R1.3.7): у правила площадки — она сама, у правила устройства
	// — текущая площадка устройства (проекция rules.device_sites);
	// uuid.Nil — устройство нераспределено. Не хранится в правиле, а
	// вычисляется при чтении.
	EffectiveSiteID uuid.UUID
}

// Breach сообщает, нарушает ли значение v порог правила
// (10c/07-threshold-evaluator.puml, breachLogic).
func (r Rule) Breach(v float64) bool {
	switch r.Operator {
	case OperatorGT:
		return v > r.Value
	case OperatorGTE:
		return v >= r.Value
	case OperatorLT:
		return v < r.Value
	case OperatorLTE:
		return v <= r.Value
	default:
		return false
	}
}

// HysteresisOrDefault — порог возврата: заданный либо умолчание,
// зависящее от оператора (10c/07, hysteresisDefault): для GT и GTE —
// Value − 0,05 × |Value|, для LT и LTE — Value + 0,05 × |Value|.
func (r Rule) HysteresisOrDefault() float64 {
	if r.Hysteresis != nil {
		return *r.Hysteresis
	}
	delta := 0.05 * math.Abs(r.Value)
	if r.Operator == OperatorLT || r.Operator == OperatorLTE {
		return r.Value + delta
	}
	return r.Value - delta
}

// Recovered сообщает, пересекло ли значение v порог возврата в сторону
// нормы (10c/07, recoveryLogic): для GT и GTE — опустилось не выше
// гистерезиса, для LT и LTE — поднялось не ниже.
func (r Rule) Recovered(v float64) bool {
	h := r.HysteresisOrDefault()
	if r.Operator == OperatorLT || r.Operator == OperatorLTE {
		return v >= h
	}
	return v <= h
}

// Violation — нарушенный инвариант правила: поле (имя в контракте REST,
// его показывает клиент рядом с полем формы), пояснение и
// машиночитаемый код.
type Violation struct {
	Field  string
	Detail string
	Code   string
}

// Validate проверяет инварианты правила (00-domain-model.puml,
// ThresholdRule.Validate; FR-21a) и возвращает все нарушения сразу —
// клиент показывает их одновременно, а не по одному на попытку. Пусто —
// правило допустимо. Те же инварианты закреплены CHECK-ограничениями
// rules.rules: проверка здесь даёт ответ 422 с полем, а не 500 от базы.
func (r Rule) Validate() []Violation {
	var out []Violation
	add := func(field, detail, code string) {
		out = append(out, Violation{Field: field, Detail: detail, Code: code})
	}
	switch r.Metric {
	case MetricCO2PPM, MetricTemperatureC, MetricHumidityPct, MetricAQI:
	default:
		add("metric", "неизвестная метрика", "invalid-enum")
	}
	validOperator := true
	switch r.Operator {
	case OperatorGT, OperatorGTE, OperatorLT, OperatorLTE:
	default:
		validOperator = false
		add("operator", "неизвестный оператор сравнения", "invalid-enum")
	}
	switch r.Severity {
	case SeverityInfo, SeverityWarning, SeverityCritical:
	default:
		add("severity", "неизвестная критичность", "invalid-enum")
	}
	finite := !math.IsNaN(r.Value) && !math.IsInf(r.Value, 0)
	if !finite {
		add("value", "порог должен быть конечным числом", "out-of-range")
	}
	if h := r.Hysteresis; h != nil {
		switch {
		case math.IsNaN(*h) || math.IsInf(*h, 0):
			add("hysteresisValue", "гистерезис должен быть конечным числом", "out-of-range")
		case !validOperator || !finite:
			// Направление инварианта задаёт оператор, а сравнение — порог:
			// без них проверять нечего, нарушение уже названо выше.
		case (r.Operator == OperatorGT || r.Operator == OperatorGTE) && *h > r.Value:
			add("hysteresisValue", "для операторов gt и gte гистерезис не выше порога", "out-of-range")
		case (r.Operator == OperatorLT || r.Operator == OperatorLTE) && *h < r.Value:
			add("hysteresisValue", "для операторов lt и lte гистерезис не ниже порога", "out-of-range")
		}
	}
	if r.ForDuration < 0 || r.ForDuration > MaxForDuration || r.ForDuration%time.Second != 0 {
		add("forDurationSec", "выдержка — целое число секунд от 0 до 86400", "out-of-range")
	}
	if r.RepeatInterval < 0 || (r.RepeatInterval > 0 && r.RepeatInterval < MinRepeatInterval) ||
		r.RepeatInterval > math.MaxInt32*time.Second || r.RepeatInterval%time.Second != 0 {
		add("repeatIntervalSec", "период напоминания — 0 (без напоминаний) либо целое число секунд не меньше 300", "out-of-range")
	}
	return out
}

// ETag — версия представления правила (ThresholdRule.etag; заголовок
// ETag REST): хеш всех изменяемых полей. Версия по содержимому, а не по
// времени изменения: два изменения в одну и ту же микросекунду (или при
// поддельных часах теста) дали бы одну версию, и потеря чужого
// изменения не обнаружилась бы. Возврат к прежнему содержимому даёт
// прежнюю версию — и это верно: изменение, рассчитанное на это
// содержимое, ничего чужого не затирает.
func (r Rule) ETag() string {
	h := "-"
	if r.Hysteresis != nil {
		h = strconv.FormatFloat(*r.Hysteresis, 'g', -1, 64)
	}
	fields := []string{
		r.ID.String(), string(r.Scope), r.DeviceID.String(), r.SiteID.String(), string(r.Metric),
		string(r.Operator), strconv.FormatFloat(r.Value, 'g', -1, 64), h,
		strconv.FormatInt(int64(r.ForDuration/time.Second), 10),
		strconv.FormatInt(int64(r.RepeatInterval/time.Second), 10),
		string(r.Severity), strconv.FormatBool(r.Enabled),
	}
	sum := sha256.Sum256([]byte(strings.Join(fields, "|")))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}
