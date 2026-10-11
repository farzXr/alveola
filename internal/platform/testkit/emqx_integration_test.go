//go:build integration

package testkit_test

import (
	"net"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// Брокер запущен с конфигурацией deploy/emqx: устройство с операционным
// сертификатом PKI теста (R1.1.4) публикует в свой топик телеметрии,
// подписчик сервисного слушателя получает сообщение по общей подписке.
// Пример служит образцом для тестов конвейера приёма.
func TestEMQX_PublishSubscribe(t *testing.T) {
	t.Parallel()
	broker := testkit.EMQX(t)

	received := make(chan *paho.Publish, 1)
	service := connectMQTT(t, dialTCP(t, broker.InternalAddr), "testkit-subscriber",
		broker.ServiceUsername, []byte(broker.ServicePassword), func(pr paho.PublishReceived) (bool, error) {
			received <- pr.Packet
			return true, nil
		})
	_, err := service.Subscribe(t.Context(), &paho.Subscribe{
		Subscriptions: []paho.SubscribeOptions{{Topic: "$share/testkit/devices/+/telemetry", QoS: 1}},
	})
	require.NoError(t, err)

	deviceID := uuid.NewString()
	device := connectMQTT(t, broker.DialDevice(t, deviceID), deviceID, "", nil, nil)
	topic := "devices/" + deviceID + "/telemetry"
	_, err = device.Publish(t.Context(), &paho.Publish{Topic: topic, QoS: 1, Payload: []byte(`{"co2_ppm":640}`)})
	require.NoError(t, err)

	select {
	case msg := <-received:
		require.Equal(t, topic, msg.Topic)
		require.JSONEq(t, `{"co2_ppm":640}`, string(msg.Payload))
	case <-time.After(10 * time.Second):
		t.Fatal("сообщение не доставлено подписчику за 10 с")
	}
}

func dialTCP(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", addr)
	require.NoError(t, err)
	return conn
}

// connectMQTT — CONNECT поверх conn; username пусто — без имени и пароля
// (устройство с сертификатом).
func connectMQTT(t *testing.T, conn net.Conn, clientID, username string, password []byte, onPublish func(paho.PublishReceived) (bool, error)) *paho.Client {
	t.Helper()
	cfg := paho.ClientConfig{Conn: conn}
	if onPublish != nil {
		cfg.OnPublishReceived = []func(paho.PublishReceived) (bool, error){onPublish}
	}
	c := paho.NewClient(cfg)
	cp := &paho.Connect{ClientID: clientID, CleanStart: true, KeepAlive: 30}
	if username != "" {
		cp.UsernameFlag, cp.Username, cp.PasswordFlag, cp.Password = true, username, true, password
	}
	ack, err := c.Connect(t.Context(), cp)
	require.NoError(t, err)
	require.Equal(t, byte(0), ack.ReasonCode, "CONNACK: подключение принято")
	t.Cleanup(func() { assert.NoError(t, c.Disconnect(&paho.Disconnect{ReasonCode: 0})) })
	return c
}
