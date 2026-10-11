//go:build integration

package broker_test

import (
	"os"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/runtime/adapter/broker"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// HTTP API EMQX 5.8.6 (R1.2.3): у топика без подписчика публикация
// отвечает 202 с кодом 16 — «не доставлено»; после подписки устройства по
// mTLS — 200, и устройство получает тело команды (QoS 1, без retain).
func TestPublisher_DeliveredOnlyToSubscribedDevice(t *testing.T) {
	t.Parallel()
	b := testkit.EMQX(t)
	p, err := broker.New(broker.Config{URL: b.DashboardURL, Key: b.APIKey, Secret: b.APISecret})
	require.NoError(t, err)
	device := uuid.NewString()
	topic := "devices/" + device + "/commands"

	delivered, err := p.Publish(t.Context(), topic, []byte(`{"command_id":"x"}`))
	require.NoError(t, err)
	assert.False(t, delivered, "подписчика нет")

	got := make(chan []byte, 1)
	c := paho.NewClient(paho.ClientConfig{Conn: b.DialDevice(t, device), OnPublishReceived: []func(paho.PublishReceived) (bool, error){
		func(pr paho.PublishReceived) (bool, error) {
			got <- pr.Packet.Payload
			return true, nil
		},
	}})
	ack, err := c.Connect(t.Context(), &paho.Connect{ClientID: device, CleanStart: true, KeepAlive: 30})
	require.NoError(t, err)
	require.Zero(t, ack.ReasonCode)
	t.Cleanup(func() { _ = c.Disconnect(&paho.Disconnect{}) }) //nolint:errcheck // тест
	sub, err := c.Subscribe(t.Context(), &paho.Subscribe{Subscriptions: []paho.SubscribeOptions{{Topic: topic, QoS: 1}}})
	require.NoError(t, err)
	require.Equal(t, []byte{1}, sub.Reasons, "ACL: устройство подписывается на свои команды")

	delivered, err = p.Publish(t.Context(), topic, []byte(`{"command_id":"y"}`))
	require.NoError(t, err)
	assert.True(t, delivered)
	select {
	case body := <-got:
		assert.JSONEq(t, `{"command_id":"y"}`, string(body))
	case <-time.After(10 * time.Second):
		t.Fatal("команда не доставлена устройству")
	}

	bad, err := broker.New(broker.Config{URL: b.DashboardURL, Key: b.APIKey, Secret: "wrong"})
	require.NoError(t, err)
	_, err = bad.Publish(t.Context(), topic, []byte(`{}`))
	require.Error(t, err, "неверный ключ API — ошибка, а не «не доставлено»")
}
