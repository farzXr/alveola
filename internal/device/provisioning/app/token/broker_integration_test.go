//go:build integration

package token_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/app/token"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/testkit"
)

// Коды причин MQTT 5 (OASIS MQTT 5.0, раздел 2.4).
const (
	rcSuccess        = 0x00
	rcNoSubscribers  = 0x10 // PUBACK: подписчиков нет — публикация принята
	rcGrantedQoS1    = 0x01
	rcBadCredentials = 0x86 // CONNACK: неверное имя пользователя или пароль
	rcNotAuthorized  = 0x87
)

// messagePeriod — интервал между сообщениями устройства при
// messages_rate = "1/s" слушателя устройств (deploy/emqx/emqx.conf).
const messagePeriod = time.Second

type broker struct {
	testkit.EMQXBroker
	issuer *token.Service
}

func newBroker(t *testing.T) broker {
	t.Helper()
	b := testkit.EMQX(t)
	issuer, err := token.New([]byte(b.DeviceTokenSecret), time.Hour, clock.System{})
	require.NoError(t, err)
	return broker{EMQXBroker: b, issuer: issuer}
}

// dial подключается к брокеру и возвращает клиент и код CONNACK. Отказ в
// подключении — не ошибка теста, а результат: код CONNACK.
func dial(t *testing.T, addr, clientID, username string, password []byte, onPublish func(paho.PublishReceived) (bool, error)) (*paho.Client, byte) {
	t.Helper()
	dialer := net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(t.Context(), "tcp", addr)
	require.NoError(t, err)
	cfg := paho.ClientConfig{Conn: conn}
	if onPublish != nil {
		cfg.OnPublishReceived = []func(paho.PublishReceived) (bool, error){onPublish}
	}
	c := paho.NewClient(cfg)
	cp := &paho.Connect{ClientID: clientID, CleanStart: true, KeepAlive: 30}
	if username != "" {
		cp.UsernameFlag, cp.Username = true, username
	}
	if password != nil {
		cp.PasswordFlag, cp.Password = true, password
	}
	ack, err := c.Connect(t.Context(), cp)
	if ack == nil {
		require.NoError(t, err, "CONNACK не получен")
	}
	if ack.ReasonCode == rcSuccess {
		t.Cleanup(func() { assert.NoError(t, c.Disconnect(&paho.Disconnect{ReasonCode: 0})) })
	}
	return c, ack.ReasonCode
}

// device подключает устройство id с выпущенным ему токеном.
func (b broker) device(t *testing.T, id uuid.UUID) *paho.Client {
	t.Helper()
	tok, err := b.issuer.Issue(id)
	require.NoError(t, err)
	c, rc := dial(t, b.Addr, id.String(), id.String(), []byte(tok.Value), nil)
	require.Equal(t, byte(rcSuccess), rc, "устройство с действующим токеном подключается")
	return c
}

func publishRC(t *testing.T, c *paho.Client, topic string) byte {
	t.Helper()
	resp, err := c.Publish(t.Context(), &paho.Publish{Topic: topic, QoS: 1, Payload: []byte(`{}`)})
	if resp == nil {
		require.NoError(t, err, "PUBACK не получен")
	}
	return resp.ReasonCode
}

func subscribeRC(t *testing.T, c *paho.Client, filter string) byte {
	t.Helper()
	ack, err := c.Subscribe(t.Context(), &paho.Subscribe{Subscriptions: []paho.SubscribeOptions{{Topic: filter, QoS: 1}}})
	if ack == nil {
		require.NoError(t, err, "SUBACK не получен")
	}
	require.Len(t, ack.Reasons, 1)
	return ack.Reasons[0]
}

// Результат задачи R0.3.3: чужой топик отклоняется брокером. Устройство
// публикует только в свои топики и подписывается только на свои команды
// (NFR-SEC-6, deploy/emqx/acl.conf).
func TestBroker_DeviceTopicsOnly(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	own, foreign := uuid.New(), uuid.New()
	c := b.device(t, own)

	for _, topic := range []string{"telemetry", "heartbeat", "commands/ack"} {
		rc := publishRC(t, c, "devices/"+own.String()+"/"+topic)
		assert.Contains(t, []byte{rcSuccess, rcNoSubscribers}, rc, "своя публикация %s принята", topic)
	}
	assert.Equal(t, byte(rcNotAuthorized), publishRC(t, c, "devices/"+foreign.String()+"/telemetry"),
		"публикация в чужой топик отклонена")
	assert.Equal(t, byte(rcNotAuthorized), publishRC(t, c, "devices/"+own.String()+"/commands"),
		"публикация команд себе отклонена: команды публикует платформа")
	assert.Equal(t, byte(rcGrantedQoS1), subscribeRC(t, c, "devices/"+own.String()+"/commands"))
	for _, filter := range []string{"devices/" + foreign.String() + "/commands", "devices/+/telemetry", "#"} {
		assert.Equal(t, byte(rcNotAuthorized), subscribeRC(t, c, filter), "подписка %s отклонена", filter)
	}
}

// Без токена, с токеном другого устройства, с чужой подписью или с
// истёкшим сроком подключение к слушателю устройств отклоняется.
func TestBroker_DeviceAuthentication(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	id := uuid.New()

	_, rc := dial(t, b.Addr, id.String(), "", nil, nil)
	assert.NotEqual(t, byte(rcSuccess), rc, "без токена")

	other, err := b.issuer.Issue(uuid.New())
	require.NoError(t, err)
	_, rc = dial(t, b.Addr, id.String(), id.String(), []byte(other.Value), nil)
	assert.NotEqual(t, byte(rcSuccess), rc, "токен другого устройства")

	forged, err := token.New([]byte("forged-secret-of-sufficient-length-0001"), time.Hour, clock.System{})
	require.NoError(t, err)
	fake, err := forged.Issue(id)
	require.NoError(t, err)
	_, rc = dial(t, b.Addr, id.String(), id.String(), []byte(fake.Value), nil)
	assert.NotEqual(t, byte(rcSuccess), rc, "подпись чужим секретом")

	stale, err := token.New([]byte(b.DeviceTokenSecret), time.Hour, clock.NewFake(time.Now().Add(-2*time.Hour)))
	require.NoError(t, err)
	expired, err := stale.Issue(id)
	require.NoError(t, err)
	_, rc = dial(t, b.Addr, id.String(), id.String(), []byte(expired.Value), nil)
	assert.NotEqual(t, byte(rcSuccess), rc, "истёкший токен")

	// Токен устройства на слушателе сервисов не принимается, учётная
	// запись сервиса на слушателе устройств — тоже.
	valid, err := b.issuer.Issue(id)
	require.NoError(t, err)
	_, rc = dial(t, b.InternalAddr, id.String(), id.String(), []byte(valid.Value), nil)
	assert.NotEqual(t, byte(rcSuccess), rc, "токен устройства на слушателе сервисов")
	_, rc = dial(t, b.Addr, "alveola-ingestion-x", b.ServiceUsername, []byte(b.ServicePassword), nil)
	assert.NotEqual(t, byte(rcSuccess), rc, "учётная запись сервиса на слушателе устройств")
}

// Подписчик конвейера приёма подписывается на телеметрию всех устройств
// только общей подпиской на слушателе сервисов и получает публикацию
// устройства; более широкий фильтр ему не разрешён. С R0.5.5 та же
// учётная запись подписывается и на признаки живости (Device Runtime).
func TestBroker_ServiceSharedSubscription(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	id := uuid.New()
	topic := "devices/" + id.String() + "/telemetry"
	// Обработчик отбирает публикацию своего устройства и не блокирует
	// клиента: параллельные тесты публикуют телеметрию своих устройств, и
	// она приходит этому же подписчику.
	received := make(chan *paho.Publish, 1)
	svc, rc := dial(t, b.InternalAddr, "alveola-ingestion-"+uuid.NewString()[:8], b.ServiceUsername,
		[]byte(b.ServicePassword), func(pr paho.PublishReceived) (bool, error) {
			if pr.Packet.Topic == topic {
				select {
				case received <- pr.Packet:
				default:
				}
			}
			return true, nil
		})
	require.Equal(t, byte(rcSuccess), rc)
	_, rc = dial(t, b.InternalAddr, "alveola-ingestion-y", b.ServiceUsername, []byte("wrong"), nil)
	assert.Equal(t, byte(rcBadCredentials), rc, "неверный пароль сервиса")

	// Группа общей подписки уникальна для теста: в общей группе сообщение
	// получает один из её участников, и подписчик соседнего теста мог бы
	// забрать публикацию этого.
	group := "test-" + uuid.NewString()[:8]
	assert.Equal(t, byte(rcGrantedQoS1), subscribeRC(t, svc, "$share/"+group+"/devices/+/telemetry"))
	assert.Equal(t, byte(rcNotAuthorized), subscribeRC(t, svc, "devices/#"))
	// Признаки живости — подписка Device Runtime (R0.5.5) той же учётной
	// записью; команды устройств сервису читать незачем.
	assert.Equal(t, byte(rcGrantedQoS1), subscribeRC(t, svc, "$share/"+group+"/devices/+/heartbeat"))
	assert.Equal(t, byte(rcNotAuthorized), subscribeRC(t, svc, "$share/"+group+"/devices/+/commands"))

	assert.Equal(t, byte(rcSuccess), publishRC(t, b.device(t, id), topic))
	select {
	case msg := <-received:
		assert.Equal(t, topic, msg.Topic)
	case <-time.After(10 * time.Second):
		t.Fatal("подписчик не получил публикацию устройства")
	}
}

// Превышение частоты — ограничение (NFR-SEC-6; 06-data-contracts.md,
// раздел 2.3): брокер принимает от устройства не больше одного сообщения
// в секунду — следующие ждут, пока не восполнится ведро лимитера
// (messages_rate = "1/s" слушателя устройств), а не теряются.
func TestBroker_DeviceRateLimited(t *testing.T) {
	t.Parallel()
	b := newBroker(t)
	id := uuid.New()
	c := b.device(t, id)
	topic := "devices/" + id.String() + "/telemetry"

	const n = 5
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	start := time.Now()
	for i := range n {
		resp, err := c.Publish(ctx, &paho.Publish{Topic: topic, QoS: 1, Payload: []byte(`{}`)})
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("публикация %d не подтверждена за 30 с: лимит остановил приём совсем", i)
		}
		require.NotNil(t, resp, "PUBACK %d: %v", i, err)
		assert.Contains(t, []byte{rcSuccess, rcNoSubscribers}, resp.ReasonCode)
	}
	elapsed := time.Since(start)
	// n сообщений при 1 сообщении/с: не быстрее (n−2) секунд — одно
	// сообщение может пройти по накопленному токену, ещё один токен мог
	// накопиться за время подключения.
	assert.GreaterOrEqual(t, elapsed, time.Duration(n-2)*messagePeriod,
		"%d публикаций приняты за %v: ограничение частоты не действует", n, elapsed)
}
