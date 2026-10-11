package domain

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TC-FR25a-01: показание старше трёх интервалов передачи помечено как
// устаревшее; ровно три интервала — ещё текущее; интервал неизвестен —
// 30 с по умолчанию (FR-18).
func TestIsStale_TC_FR25a_01(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	assert.False(t, IsStale(now.Add(-90*time.Second), now, 30*time.Second), "ровно три интервала")
	assert.True(t, IsStale(now.Add(-91*time.Second), now, 30*time.Second))
	assert.False(t, IsStale(now.Add(-2*time.Hour), now, time.Hour), "интервал 1 ч — порог 3 ч")
	assert.True(t, IsStale(now.Add(-91*time.Second), now, 0), "по умолчанию 30 с")
	assert.False(t, IsStale(now.Add(time.Second), now, 30*time.Second), "часы устройства впереди — не устарело")
}
