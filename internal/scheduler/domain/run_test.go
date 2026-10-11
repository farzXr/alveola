package domain

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// Суточное расписание — по московскому времени (UTC+3), а не по UTC и не
// по зоне процесса: 05:00 МСК — 02:00 UTC.
func TestDaily_NextInMoscow(t *testing.T) {
	t.Parallel()
	d := Daily{Hour: 5, Minute: 0}
	for _, tc := range []struct {
		name    string
		current time.Time
		want    time.Time
	}{
		{"до запуска — в тот же день", time.Date(2026, 10, 6, 1, 0, 0, 0, time.UTC), time.Date(2026, 10, 6, 2, 0, 0, 0, time.UTC)},
		{"ровно в момент запуска — на следующий день", time.Date(2026, 10, 6, 2, 0, 0, 0, time.UTC), time.Date(2026, 10, 7, 2, 0, 0, 0, time.UTC)},
		{"после запуска — на следующий день", time.Date(2026, 10, 6, 15, 30, 0, 0, time.UTC), time.Date(2026, 10, 7, 2, 0, 0, 0, time.UTC)},
		// 22:30 UTC — уже 01:30 следующих суток по Москве.
		{"сутки по Москве начинаются раньше UTC", time.Date(2026, 10, 6, 22, 30, 0, 0, time.UTC), time.Date(2026, 10, 7, 2, 0, 0, 0, time.UTC)},
		{"конец года", time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 2, 0, 0, 0, time.UTC)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, d.Next(tc.current))
		})
	}
	assert.Equal(t, 24*time.Hour, d.Period())
}

func TestSchedules_Valid(t *testing.T) {
	t.Parallel()
	assert.True(t, Daily{Hour: 0, Minute: 0}.Valid())
	assert.True(t, Daily{Hour: 23, Minute: 59}.Valid())
	assert.False(t, Daily{Hour: 24}.Valid())
	assert.False(t, Daily{Minute: 60}.Valid())
	assert.False(t, Daily{Hour: -1}.Valid())

	e := Every(15 * time.Minute)
	assert.True(t, e.Valid())
	assert.False(t, Every(0).Valid())
	assert.Equal(t, 15*time.Minute, e.Period())
	now := time.Date(2026, 10, 6, 1, 0, 0, 0, time.UTC)
	assert.Equal(t, now.Add(15*time.Minute), e.Next(now))
}
