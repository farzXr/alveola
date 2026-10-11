package domain

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var t0 = time.Date(2026, 10, 1, 10, 30, 0, 0, time.UTC)

// Интервалы окна считаются от начала первого интервала: час,
// частично попавший в окно, — точка.
func TestBuckets(t *testing.T) {
	t.Parallel()
	assert.Equal(t, int64(24), Buckets(ResolutionHour, t0.Truncate(time.Hour), t0.Truncate(time.Hour).Add(24*time.Hour)))
	assert.Equal(t, int64(2), Buckets(ResolutionHour, t0, t0.Add(time.Hour)), "10:30–11:30 — часы 10 и 11")
	assert.Equal(t, int64(31), Buckets(ResolutionDay, t0, t0.Add(30*24*time.Hour)))
	assert.Zero(t, Buckets(ResolutionRaw, t0, t0.Add(time.Hour)), "у сырых интервалов нет")
	assert.Zero(t, Buckets(ResolutionHour, t0, t0), "пустое окно")
}

// TC-FR25-01 (правило): сырые — окно до 24 ч, шире — отказ с допустимым
// разрешением hour, а не молчаливое понижение; часовые — до 90 суток и
// не больше maxPoints часов; суточные — не больше maxPoints суток.
func TestCheckWindow(t *testing.T) {
	t.Parallel()
	ok := func(r Resolution, width time.Duration, maxPoints int) {
		t.Helper()
		assert.NoError(t, CheckWindow(r, t0, t0.Add(width), t0, maxPoints), "%s %s", r, width)
	}
	tooWide := func(r Resolution, width time.Duration, maxPoints int, allowed Resolution, maxWindow time.Duration) {
		t.Helper()
		err := CheckWindow(r, t0, t0.Add(width), t0, maxPoints)
		require.ErrorIs(t, err, ErrWindowTooWide, "%s %s", r, width)
		var w *WindowTooWide
		require.True(t, errors.As(err, &w))
		assert.Equal(t, WindowTooWide{Requested: r, Allowed: allowed, MaxWindow: maxWindow}, *w, "%s %s", r, width)
	}
	ok(ResolutionRaw, 24*time.Hour, DefaultMaxPoints)
	tooWide(ResolutionRaw, 24*time.Hour+time.Second, DefaultMaxPoints, ResolutionHour, 24*time.Hour)
	tooWide(ResolutionRaw, 120*24*time.Hour, DefaultMaxPoints, ResolutionDay, 24*time.Hour)
	ok(ResolutionHour, 90*24*time.Hour, DefaultMaxPoints)
	tooWide(ResolutionHour, 91*24*time.Hour, DefaultMaxPoints, ResolutionDay, 90*24*time.Hour)
	tooWide(ResolutionHour, 48*time.Hour, 24, ResolutionDay, 24*time.Hour)
	ok(ResolutionDay, 365*24*time.Hour, DefaultMaxPoints)
	tooWide(ResolutionDay, 31*24*time.Hour, 30, ResolutionDay, 30*24*time.Hour)

	// Число интервалов — по доступному окну: начало старше срока хранения
	// не расходует maxPoints.
	assert.NoError(t, CheckWindow(ResolutionHour, t0, t0.Add(48*time.Hour), t0.Add(36*time.Hour), 24))
}

// Число сырых точек больше maxPoints: допустимая ширина — доля окна при
// той же частоте.
func TestTooManyRawPoints(t *testing.T) {
	t.Parallel()
	err := TooManyRawPoints(24*time.Hour, 8640, 5000)
	var w *WindowTooWide
	require.True(t, errors.As(err, &w))
	assert.Equal(t, ResolutionHour, w.Allowed)
	assert.Equal(t, 13*time.Hour+53*time.Minute+20*time.Second, w.MaxWindow, "24 ч × 5000 / 8640")
}

func TestFormulaVersions(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []int32{1, 2}, FormulaVersions([]int32{2, 1, 2, 2, 1}))
	assert.Empty(t, FormulaVersions(nil), "пустой ряд — версий нет")
}
