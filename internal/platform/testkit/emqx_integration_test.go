//go:build integration

package testkit_test

import (
	"net"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// Брокер запущен с конфигурацией deploy/emqx: устройство с токеном
// публикует в свой топик телеметрии, подписчик сервисного слушателя
// получает сообщение по общей подписке. Пример служит образцом для
// тестов конвейера приёма.
func TestEMQX_PublishSubscribe(t *testing.T) {
	t.Parallel()
	broker := testkit.EMQX(t)

	received := make(chan *paho.Publish, 1)
	service := connectMQTT(t, broker.InternalAddr, "testkit-subscriber",
		broker.ServiceUsername, []byte(broker.ServicePassword), func(pr paho.PublishReceived) (bool, error) {
			received <- pr.Packet
			return true, nil
		})
	_, err := service.Subscribe(t.Context(), &paho.Subscribe{
		Subscriptions: []paho.SubscribeOptions{{Topic: "$share/testkit/devices/+/telemetry", QoS: 1}},
	})
	require.NoError(t, err)

	deviceID := uuid.NewString()
	device := connectMQTT(t, broker.Addr, deviceID, deviceID, deviceToken(t, broker.DeviceTokenSecret, deviceID), nil)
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

// deviceToken — токен устройства тем же алгоритмом и с теми же
// утверждениями, что выпускает internal/device/provisioning (testkit не
// импортирует модули домена).
func deviceToken(t *testing.T, secret, deviceID string) []byte {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: []byte(secret)},
		(&jose.SignerOptions{}).WithType("JWT"))
	require.NoError(t, err)
	tok, err := jwt.Signed(signer).Claims(jwt.Claims{
		Subject: deviceID,
		Expiry:  jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}).Serialize()
	require.NoError(t, err)
	return []byte(tok)
}

func connectMQTT(t *testing.T, addr, clientID, username string, password []byte, onPublish func(paho.PublishReceived) (bool, error)) *paho.Client {
	t.Helper()
	dialer := net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(t.Context(), "tcp", addr)
	require.NoError(t, err)

	cfg := paho.ClientConfig{Conn: conn}
	if onPublish != nil {
		cfg.OnPublishReceived = []func(paho.PublishReceived) (bool, error){onPublish}
	}
	c := paho.NewClient(cfg)
	ack, err := c.Connect(t.Context(), &paho.Connect{
		ClientID: clientID, CleanStart: true, KeepAlive: 30,
		UsernameFlag: true, Username: username, PasswordFlag: true, Password: password,
	})
	require.NoError(t, err)
	require.Equal(t, byte(0), ack.ReasonCode, "CONNACK: подключение принято")
	t.Cleanup(func() { assert.NoError(t, c.Disconnect(&paho.Disconnect{ReasonCode: 0})) })
	return c
}
