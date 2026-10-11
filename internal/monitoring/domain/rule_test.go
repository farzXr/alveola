package domain

import (
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

func TestRule_Breach(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		op   Operator
		v    float64
		want bool
	}{
		{OperatorGT, 1000, false}, {OperatorGT, 1000.1, true},
		{OperatorGTE, 1000, true}, {OperatorGTE, 999.9, false},
		{OperatorLT, 1000, false}, {OperatorLT, 999.9, true},
		{OperatorLTE, 1000, true}, {OperatorLTE, 1000.1, false},
		{Operator("EQ"), 1000, false},
	} {
		assert.Equal(t, tc.want, Rule{Operator: tc.op, Value: 1000}.Breach(tc.v), "%s %v", tc.op, tc.v)
	}
}

// Умолчание гистерезиса зависит от оператора (10c/07): для порога 1000
// ppm — 950, а не 50; ноль — законное заданное значение.
func TestRule_HysteresisDefault(t *testing.T) {
	t.Parallel()
	assert.InDelta(t, 950, Rule{Operator: OperatorGT, Value: 1000}.HysteresisOrDefault(), 1e-9)
	assert.InDelta(t, 950, Rule{Operator: OperatorGTE, Value: 1000}.HysteresisOrDefault(), 1e-9)
	assert.InDelta(t, 21, Rule{Operator: OperatorLT, Value: 20}.HysteresisOrDefault(), 1e-9)
	assert.InDelta(t, -9.5, Rule{Operator: OperatorLT, Value: -10}.HysteresisOrDefault(), 1e-9,
		"отрицательный порог: −10 + 0,05 × |−10| = −9,5 — возврат выше порога")

	zero := 0.0
	assert.InDelta(t, 0, Rule{Operator: OperatorLT, Value: 0, Hysteresis: &zero}.HysteresisOrDefault(), 0)
}

func TestRule_Recovered(t *testing.T) {
	t.Parallel()
	gt := Rule{Operator: OperatorGT, Value: 1000}
	assert.False(t, gt.Recovered(960))
	assert.True(t, gt.Recovered(950))
	lt := Rule{Operator: OperatorLT, Value: 20}
	assert.False(t, lt.Recovered(20.5))
	assert.True(t, lt.Recovered(21))
}

// Инварианты правила (FR-21a; 00-domain-model.puml, hysteresisInvariant):
// направление гистерезиса задано для ВСЕХ операторов, выдержка — от 0
// до суток, период напоминания — 0 либо не меньше 5 минут.
func TestRule_Validate(t *testing.T) {
	t.Parallel()
	valid := Rule{Metric: MetricCO2PPM, Operator: OperatorGT, Value: 1000, ForDuration: DefaultForDuration,
		RepeatInterval: DefaultRepeatInterval, Severity: SeverityWarning}
	assert.Empty(t, valid.Validate())
	fields := func(r Rule) []string {
		var out []string
		for _, v := range r.Validate() {
			out = append(out, v.Field)
		}
		return out
	}
	h := func(v float64) *float64 { return &v }

	for _, tc := range []struct {
		name string
		mut  func(*Rule)
		want []string
	}{
		{"гистерезис выше порога при gt", func(r *Rule) { r.Hysteresis = h(1001) }, []string{"hysteresisValue"}},
		{"гистерезис на пороге — законно", func(r *Rule) { r.Hysteresis = h(1000) }, nil},
		{"гистерезис ниже порога при lt", func(r *Rule) { r.Operator, r.Value, r.Hysteresis = OperatorLT, 18, h(17) },
			[]string{"hysteresisValue"}},
		{"ноль — законный гистерезис при lt", func(r *Rule) { r.Operator, r.Value, r.Hysteresis = OperatorLTE, -5, h(0) }, nil},
		{"неизвестные перечисления", func(r *Rule) { r.Metric, r.Operator, r.Severity = "PM25", "EQ", "HIGH" },
			[]string{"metric", "operator", "severity"}},
		{"неконечный порог", func(r *Rule) { r.Value = math.Inf(1) }, []string{"value"}},
		{"выдержка 0 — законна", func(r *Rule) { r.ForDuration = 0 }, nil},
		{"выдержка больше суток", func(r *Rule) { r.ForDuration = 24*time.Hour + time.Second }, []string{"forDurationSec"}},
		{"выдержка не в целых секундах", func(r *Rule) { r.ForDuration = 1500 * time.Millisecond }, []string{"forDurationSec"}},
		{"период 0 — без напоминаний", func(r *Rule) { r.RepeatInterval = 0 }, nil},
		{"период меньше 5 минут", func(r *Rule) { r.RepeatInterval = 299 * time.Second }, []string{"repeatIntervalSec"}},
		{"период ровно 5 минут", func(r *Rule) { r.RepeatInterval = MinRepeatInterval }, nil},
	} {
		r := valid
		tc.mut(&r)
		assert.Equal(t, tc.want, fields(r), tc.name)
	}
}

// Версия правила — по содержимому: меняется с любым изменяемым полем и
// не зависит от времени изменения; гистерезис «не задан» и «0» —
// разные версии.
func TestRule_ETag(t *testing.T) {
	t.Parallel()
	zero := 0.0
	r := Rule{ID: uuid.New(), Scope: ScopeDevice, DeviceID: uuid.New(), Metric: MetricTemperatureC, Operator: OperatorLT,
		Value: 18, ForDuration: time.Minute, RepeatInterval: 15 * time.Minute, Severity: SeverityWarning, Enabled: true,
		UpdatedAt: time.Now()}
	etag := r.ETag()
	assert.Regexp(t, `^"[0-9a-f]{32}"$`, etag)
	later := r
	later.UpdatedAt = r.UpdatedAt.Add(time.Hour)
	assert.Equal(t, etag, later.ETag(), "время изменения в версию не входит")
	for _, mut := range []func(*Rule){
		func(r *Rule) { r.Value = 18.5 },
		func(r *Rule) { r.Hysteresis = &zero },
		func(r *Rule) { r.Operator = OperatorLTE },
		func(r *Rule) { r.ForDuration = 0 },
		func(r *Rule) { r.RepeatInterval = 0 },
		func(r *Rule) { r.Severity = SeverityCritical },
		func(r *Rule) { r.Enabled = false },
	} {
		changed := r
		mut(&changed)
		assert.NotEqual(t, etag, changed.ETag())
	}
}
