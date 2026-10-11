package domain

import (
	"math"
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
