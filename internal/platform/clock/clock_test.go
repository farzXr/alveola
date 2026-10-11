package clock

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestSystem_NowIsUTC(t *testing.T) {
	t.Parallel()
	before := time.Now()
	now := System{}.Now()
	assert.Equal(t, time.UTC, now.Location())
	assert.False(t, now.Before(before.Truncate(time.Second)))
}

func TestFake_StandsStillUntilAdvanced(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.FixedZone("MSK", 3*60*60))
	f := NewFake(start)

	assert.Equal(t, time.UTC, f.Now().Location(), "время в UTC")
	assert.True(t, f.Now().Equal(start))
	assert.Equal(t, f.Now(), f.Now(), "время не идёт само")

	f.Advance(90 * time.Second)
	assert.True(t, f.Now().Equal(start.Add(90*time.Second)))

	f.Advance(-time.Minute)
	assert.True(t, f.Now().Equal(start.Add(30*time.Second)), "сдвиг назад допустим")

	later := start.Add(24 * time.Hour)
	f.Set(later)
	assert.True(t, f.Now().Equal(later))
}

// Проверяемый код читает время из своих горутин; гонка обнаруживается
// детектором состязаний (make test запускает go test -race).
func TestFake_ConcurrentUse(t *testing.T) {
	t.Parallel()
	f := NewFake(time.Unix(0, 0))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				f.Advance(time.Millisecond)
				_ = f.Now()
			}
		})
	}
	wg.Wait()
	assert.Equal(t, time.Unix(0, 0).Add(800*time.Millisecond).UTC(), f.Now())
}
