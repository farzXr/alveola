//go:build integration

package sim_test

import (
	"context"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/app/token"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/testkit"
	"alveola/test/devicesim/sim"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// Симулятор с токеном тестового контура подключается к слушателю
// устройств брокера (deploy/emqx), публикует показания и признак живости
// в свои топики, и брокер их принимает; с чужим токеном — не
// подключается.
func TestRun_AgainstBroker(t *testing.T) {
	t.Parallel()
	b := testkit.EMQX(t)
	issuer, err := token.New([]byte(b.DeviceTokenSecret), time.Hour, clock.System{})
	require.NoError(t, err)
	device := uuid.New()
	tok, err := issuer.Issue(device)
	require.NoError(t, err)
	logger := slog.New(slog.DiscardHandler)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	stats, err := sim.Run(ctx, sim.Config{
		BrokerURL: b.BrokerURL, DeviceID: device, Token: tok.Value,
		Interval: time.Second, HeartbeatInterval: time.Second,
		Scenario: sim.ScenarioExceed, Count: 3, Logger: logger,
	})
	require.NoError(t, err)
	assert.Equal(t, 3, stats.Telemetry)
	assert.GreaterOrEqual(t, stats.Heartbeats, 1)

	other, err := issuer.Issue(uuid.New())
	require.NoError(t, err)
	short, cancelShort := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelShort()
	_, err = sim.Run(short, sim.Config{
		BrokerURL: b.BrokerURL, DeviceID: device, Token: other.Value, Count: 1, Logger: logger,
	})
	require.Error(t, err, "токен другого устройства (subject ≠ client_id) брокер отвергает")
}
