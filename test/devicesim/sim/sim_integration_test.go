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

	"alveola/internal/platform/testkit"
	"alveola/test/devicesim/sim"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// Симулятор с операционным сертификатом подключается к слушателю
// устройств брокера (deploy/emqx, mTLS — R1.1.4), публикует показания и
// признак живости в свои топики, и брокер их принимает; с сертификатом
// другого устройства его публикации в топики device_id отклоняются (брокер
// берёт идентификатор клиента из CN), а без сертификата он не
// подключается.
func TestRun_AgainstBroker(t *testing.T) {
	t.Parallel()
	b := testkit.EMQX(t)
	device := uuid.New()
	logger := slog.New(slog.DiscardHandler)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	stats, err := sim.Run(ctx, sim.Config{
		BrokerURL: b.BrokerURL, DeviceID: device, TLS: b.DeviceTLS(t, device.String()),
		Interval: time.Second, HeartbeatInterval: time.Second,
		Scenario: sim.ScenarioExceed, Count: 3, Logger: logger,
	})
	require.NoError(t, err)
	assert.Equal(t, 3, stats.Telemetry)
	assert.GreaterOrEqual(t, stats.Heartbeats, 1)

	short, cancelShort := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancelShort()
	_, err = sim.Run(short, sim.Config{
		BrokerURL: b.BrokerURL, DeviceID: device, TLS: b.DeviceTLS(t, uuid.NewString()), Count: 1, Logger: logger,
	})
	require.ErrorIs(t, err, sim.ErrRejected, "сертификат другого устройства: публикация от имени device_id отклонена")

	_, err = sim.Run(short, sim.Config{BrokerURL: b.BrokerURL, DeviceID: device, Count: 1, Logger: logger})
	require.Error(t, err, "без сертификата симулятор не запускается")
}
