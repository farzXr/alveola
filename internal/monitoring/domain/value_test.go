package domain

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Значение показания — число, которое прислало устройство, а не
// расширенное двоичное float32: 22.4 остаётся 22.4, и правило «≥ 22.4»
// срабатывает на показании 22.4.
func TestFromFloat32(t *testing.T) {
	t.Parallel()
	assert.NotEqual(t, 22.4, float64(float32(22.4)), "прямое расширение даёт хвост")
	for _, v := range []float64{22.4, 0.1, -12.7, 1200, 45.55, 0, 16777216} {
		assert.Equal(t, v, FromFloat32(float32(v)), "%v", v)
	}
	assert.True(t, math.IsNaN(FromFloat32(float32(math.NaN()))))
	assert.True(t, math.IsInf(FromFloat32(float32(math.Inf(1))), 1))

	gte := Rule{Operator: OperatorGTE, Value: 22.4}
	assert.False(t, gte.Breach(float64(float32(22.4))), "с хвостом порог не достигнут — дефект")
	assert.True(t, gte.Breach(FromFloat32(22.4)))
}
