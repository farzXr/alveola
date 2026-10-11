//go:build integration

package sim_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"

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

// telemetryOf подписывается на показания устройства device слушателем
// сервисов брокера и возвращает принятые тела.
func telemetryOf(t *testing.T, b testkit.EMQXBroker, device string) func() []sim.Telemetry {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", b.InternalAddr)
	require.NoError(t, err)
	var (
		mu  sync.Mutex
		got []sim.Telemetry
	)
	c := paho.NewClient(paho.ClientConfig{Conn: conn, OnPublishReceived: []func(paho.PublishReceived) (bool, error){
		func(pr paho.PublishReceived) (bool, error) {
			if pr.Packet.Topic != "devices/"+device+"/telemetry" {
				return true, nil
			}
			var tm sim.Telemetry
			if json.Unmarshal(pr.Packet.Payload, &tm) == nil {
				mu.Lock()
				got = append(got, tm)
				mu.Unlock()
			}
			return true, nil
		},
	}})
	ack, err := c.Connect(t.Context(), &paho.Connect{ClientID: "sim-test-" + uuid.NewString(), CleanStart: true, KeepAlive: 30,
		UsernameFlag: true, Username: b.ServiceUsername, PasswordFlag: true, Password: []byte(b.ServicePassword)})
	require.NoError(t, err)
	require.Zero(t, ack.ReasonCode)
	t.Cleanup(func() { _ = c.Disconnect(&paho.Disconnect{}) }) //nolint:errcheck // тест
	_, err = c.Subscribe(t.Context(), &paho.Subscribe{Subscriptions: []paho.SubscribeOptions{{Topic: "devices/+/telemetry", QoS: 1}}})
	require.NoError(t, err)
	return func() []sim.Telemetry {
		mu.Lock()
		defer mu.Unlock()
		return append([]sim.Telemetry(nil), got...)
	}
}

// FR-18b, US-404 (симулятор): брокер разрывает сессию устройства (как при
// потере связи); показания, пришедшиеся на перерыв, копятся в буфере и
// после повторного подключения досылаются с отметкой «из буфера» и
// временем измерения — раньше момента досылки.
func TestRun_BuffersDuringOutage(t *testing.T) {
	t.Parallel()
	b := testkit.EMQX(t)
	device := uuid.New()
	received := telemetryOf(t, b, device.String())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan sim.Stats, 1)
	go func() {
		st, _ := sim.Run(ctx, sim.Config{ //nolint:errcheck // симулятор останавливается отменой
			BrokerURL: b.BrokerURL, DeviceID: device, TLS: b.DeviceTLS(t, device.String()),
			Interval: 1500 * time.Millisecond, HeartbeatInterval: time.Hour, DrainInterval: 1500 * time.Millisecond,
			Logger: slog.New(slog.DiscardHandler),
		})
		done <- st
	}()
	require.Eventually(t, func() bool { return len(received()) >= 2 }, 20*time.Second, 200*time.Millisecond)

	// Разрыв сессии через HTTP API брокера; симулятор переподключается
	// через 2 с, показания этого окна — в буфер.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, b.DashboardURL+"/api/v5/clients/"+device.String(), nil)
	require.NoError(t, err)
	req.SetBasicAuth(b.APIKey, b.APISecret)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusNoContent, resp.StatusCode)

	var buffered []sim.Telemetry
	require.Eventually(t, func() bool {
		buffered = buffered[:0]
		for _, tm := range received() {
			if tm.Buffered {
				buffered = append(buffered, tm)
			}
		}
		return len(buffered) >= 1
	}, 40*time.Second, 300*time.Millisecond, "показания перерыва досланы из буфера")
	for _, tm := range buffered {
		assert.Less(t, tm.MeasuredAt, time.Now().UnixMilli(), "время измерения — в прошлом")
	}
	cancel()
	st := <-done
	assert.GreaterOrEqual(t, st.Buffered, len(buffered))
	assert.Zero(t, st.Dropped, "за короткий перерыв ничего не вытеснено")
}
