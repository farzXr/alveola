package sim_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"alveola/test/devicesim/sim"
)

// Порог ротации — как у прошивки (R1.1.7) и точки входа (R1.1.6): 14
// суток до истечения включительно.
func TestRotationDue(t *testing.T) {
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	assert.False(t, sim.RotationDue(now.Add(15*24*time.Hour), now))
	assert.True(t, sim.RotationDue(now.Add(14*24*time.Hour), now))
	assert.True(t, sim.RotationDue(now.Add(time.Hour), now))
	assert.True(t, sim.RotationDue(now.Add(-time.Hour), now), "истёкший — тоже «пора» (точка входа ответит 401)")
}
