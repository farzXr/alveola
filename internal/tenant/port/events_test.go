package port_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"alveola/internal/tenant/port"
)

// FR-12, R1.6.5: порог предупреждения — целочисленно, как в getUsage
// (Usage.NearLimit): при пределе 10 его пересекает восьмой объект (7 → 8),
// при пределе 5 — четвёртый (3 → 4: 80 %); выше порога и до него —
// пересечения нет; при пределе 1 первый объект — сразу 100 %.
func TestWarningCrossed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		before, limit int32
		want          bool
	}{
		{7, 10, true}, {8, 10, false}, {6, 10, false}, {3, 5, true}, {4, 5, false}, {2, 5, false},
		{0, 1, true}, {0, 0, true}, {99, 100, false}, {79, 100, true},
	} {
		assert.Equal(t, c.want, port.WarningCrossed(c.before, c.limit), "%d → %d из %d", c.before, c.before+1, c.limit)
	}
}
