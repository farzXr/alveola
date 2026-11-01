package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/msgbus/kafka"
)

func TestParseReplay(t *testing.T) {
	t.Parallel()
	window := []string{"--topic", "telemetry.raw.v1", "--from", "2026-11-01T10:00:00Z", "--to", "2026-11-01T14:00:00+03:00"}

	o, err := parseReplay(window)
	require.NoError(t, err)
	assert.Equal(t, "telemetry.raw.v1", o.Topic)
	assert.False(t, o.Apply, "без --apply — только подсчёт")
	assert.Equal(t, kafka.DefaultReplayRate, o.Rate)
	assert.Equal(t, time.Hour, o.To.Sub(o.From), "часовой пояс учтён")

	o, err = parseReplay([]string{"--topic", "t", "--from", "2026-11-01T10:00:00Z", "--to", "2026-11-01T11:00:00Z",
		"--consumer", "monitoring.readings", "--rate", "5", "--apply"})
	require.NoError(t, err)
	assert.True(t, o.Apply)
	assert.Equal(t, 5, o.Rate)
	assert.Equal(t, "monitoring.readings", o.Consumer)

	for name, args := range map[string][]string{
		"нет топика":    {"--from", "2026-11-01T10:00:00Z", "--to", "2026-11-01T11:00:00Z"},
		"нет окна":      {"--topic", "t"},
		"нет конца":     {"--topic", "t", "--from", "2026-11-01T10:00:00Z"},
		"плохая дата":   {"--topic", "t", "--from", "вчера", "--to", "2026-11-01T11:00:00Z"},
		"окно наоборот": {"--topic", "t", "--from", "2026-11-01T11:00:00Z", "--to", "2026-11-01T10:00:00Z"},
		"скорость":      {"--topic", "t", "--from", "2026-11-01T10:00:00Z", "--to", "2026-11-01T11:00:00Z", "--rate", "0"},
		"чужой флаг":    {"--queue", "t"},
	} {
		_, err := parseReplay(args)
		assert.Error(t, err, name)
	}
}

func TestDLQ_RequiresReplaySubcommand(t *testing.T) {
	t.Parallel()
	assert.ErrorContains(t, dlq(t.Context(), nil, nil), "использование")
	assert.ErrorContains(t, dlq(t.Context(), []string{"show"}, nil), "использование")
}
