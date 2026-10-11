package domain

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

// NFR-PERF-3: обнаружение складывается из порога и периода обхода, и их
// сумма не превышает 90 с; порог больше двух периодов признака живости
// (FR-18a: 30 с) — один пропущенный признак потерей связи не считается.
func TestThresholds_NFR_PERF3(t *testing.T) {
	t.Parallel()
	assert.LessOrEqual(t, HeartbeatTimeout+SweepInterval, DetectionBudget)
	assert.Greater(t, HeartbeatTimeout.Seconds(), 2*30.0)
}

// Шард устройства постоянен и в пределах ShardCount; устройства
// распределяются по всем шардам.
func TestShardOf(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	assert.Equal(t, ShardOf(id), ShardOf(id))
	seen := map[int]bool{}
	for range 2000 {
		s := ShardOf(uuid.New())
		assert.True(t, s >= 0 && s < ShardCount)
		seen[s] = true
	}
	assert.Len(t, seen, ShardCount)
}
