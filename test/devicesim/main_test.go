package main

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// FR-18 (R0.10.8): команда devicesim принимает интервал показаний только
// из диапазона устройства — от 10 с до 1 ч; отказ — до подключения к
// брокеру.
func TestRun_IntervalWithinFR18(t *testing.T) {
	t.Parallel()
	for _, interval := range []string{"9s", "1h0m1s"} {
		err := run([]string{"-device", uuid.NewString(), "-serial", "ALV-0001", "-interval", interval})
		require.Error(t, err, interval)
		assert.Contains(t, err.Error(), "FR-18", interval)
	}
}
