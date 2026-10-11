package domain

import (
	"testing"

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
