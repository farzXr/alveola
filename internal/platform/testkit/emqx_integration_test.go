//go:build integration

package testkit_test

import (
	"net"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// Брокер принимает подключение MQTT 5 и доставляет сообщение подписчику.
// Топик повторяет формат топика телеметрии устройства, чтобы пример
// служил образцом для тестов конвейера приёма.
func TestEMQX_PublishSubscribe(t *testing.T) {
	t.Parallel()
	broker := testkit.EMQX(t)

	received := make(chan *paho.Publish, 1)
	client := connectMQTT(t, broker.Addr, "testkit-subscriber", func(pr paho.PublishReceived) (bool, error) {
		received <- pr.Packet
		return true, nil
	})
	publisher := connectMQTT(t, broker.Addr, "testkit-publisher", nil)

	const topic = "devices/testkit/telemetry"
	_, err := client.Subscribe(t.Context(), &paho.Subscribe{
		Subscriptions: []paho.SubscribeOptions{{Topic: topic, QoS: 1}},
	})
	require.NoError(t, err)

	_, err = publisher.Publish(t.Context(), &paho.Publish{Topic: topic, QoS: 1, Payload: []byte(`{"co2":640}`)})
	require.NoError(t, err)

	select {
	case msg := <-received:
		require.Equal(t, topic, msg.Topic)
		require.JSONEq(t, `{"co2":640}`, string(msg.Payload))
	case <-time.After(10 * time.Second):
		t.Fatal("сообщение не доставлено подписчику за 10 с")
	}
}

func connectMQTT(t *testing.T, addr, clientID string, onPublish func(paho.PublishReceived) (bool, error)) *paho.Client {
	t.Helper()
	dialer := net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(t.Context(), "tcp", addr)
	require.NoError(t, err)

	cfg := paho.ClientConfig{Conn: conn}
	if onPublish != nil {
		cfg.OnPublishReceived = []func(paho.PublishReceived) (bool, error){onPublish}
	}
	c := paho.NewClient(cfg)
	ack, err := c.Connect(t.Context(), &paho.Connect{ClientID: clientID, CleanStart: true, KeepAlive: 30})
	require.NoError(t, err)
	require.Equal(t, byte(0), ack.ReasonCode, "CONNACK: подключение принято")
	t.Cleanup(func() { assert.NoError(t, c.Disconnect(&paho.Disconnect{ReasonCode: 0})) })
	return c
}
