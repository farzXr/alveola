//go:build integration

package emqx

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	brokerapi "alveola/internal/device/provisioning/adapter/emqx"
	"alveola/internal/platform/testkit"
)

// rcServerBusy — CONNACK 0x89: с 5.8.8 брокер отвечает им на повторную
// регистрацию того же клиента, пока прежняя не завершена (R2.0.3, 1.1).
const rcServerBusy = 0x89

// subscriber — сервис на слушателе 1884 узла b с общей подпиской на
// телеметрию; полученные топики и тела — в канале.
func subscriber(t *testing.T, b testkit.EMQXBroker, group string) <-chan string {
	t.Helper()
	got := make(chan string, 64)
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", b.InternalAddr)
	require.NoError(t, err)
	svc, rc, err := connect(t, conn, "alveola-ingestion-"+uuid.NewString()[:8], b.ServiceUsername, []byte(b.ServicePassword),
		func(pr paho.PublishReceived) (bool, error) {
			got <- pr.Packet.Topic + " " + string(pr.Packet.Payload)
			return true, nil
		})
	require.NoError(t, err)
	require.Equal(t, byte(rcSuccess), rc)
	require.Equal(t, byte(rcGrantedQoS1), subscribeRC(t, svc, "$share/"+group+"/devices/+/telemetry"))
	return got
}

func recvOne(t *testing.T, ch <-chan string, want string) {
	t.Helper()
	select {
	case m := <-ch:
		assert.Contains(t, m, want)
	case <-time.After(15 * time.Second):
		t.Fatalf("подписчик не получил %s", want)
	}
}

// Кластер из трёх узлов на конфигурации deploy/emqx (R2.3.1): общая подписка
// работает через узлы, ограничение частоты и список отзыва действуют на
// каждом, запрет и разрыв сессии — на весь кластер, отказ узла не разрывает
// приём на остальных. Подтесты идут по порядку: последний останавливает узел.
// Как TestBroker_RevokedCertificateRefusedByCRL, тест не параллельный: сервер
// списка отзыва один на процесс.
func TestCluster(t *testing.T) {
	c := testkit.NewEMQXCluster(t, 3)
	p := testkit.PKI(t)
	nodes := c.Nodes

	t.Run("three running nodes", func(t *testing.T) {
		for _, b := range nodes {
			got, err := b.Nodes(t.Context())
			require.NoError(t, err)
			require.Len(t, got, 3)
			for _, n := range got {
				assert.Equal(t, "running", n.NodeStatus, n.Node)
				assert.Equal(t, testkit.EMQXVersion, n.Version, n.Node)
			}
		}
	})

	t.Run("publish reaches a subscriber on another node", func(t *testing.T) {
		group := "cluster-" + uuid.NewString()[:8]
		got := subscriber(t, nodes[0], group)
		for i := 1; i < len(nodes); i++ {
			id := uuid.New()
			topic := "devices/" + id.String() + "/telemetry"
			assert.Equal(t, byte(rcSuccess), publishRC(t, device(t, nodes[i], id), topic))
			recvOne(t, got, topic)
		}
		select {
		case m := <-got:
			t.Fatalf("лишнее сообщение: %s", m)
		case <-time.After(time.Second):
		}
	})

	t.Run("messages of a device stay with one group member", func(t *testing.T) {
		// hash_clientid (06, раздел 3.8; 13a, раздел 4.4): порядок показаний
		// устройства сохраняется и через узлы.
		group := "cluster-" + uuid.NewString()[:8]
		first, second := subscriber(t, nodes[0], group), subscriber(t, nodes[2], group)
		id := uuid.New()
		dev := device(t, nodes[1], id)
		topic := "devices/" + id.String() + "/telemetry"
		const n = 4
		for range n {
			require.Equal(t, byte(rcSuccess), publishRC(t, dev, topic))
		}
		require.Eventually(t, func() bool { return len(first)+len(second) == n }, 15*time.Second, 50*time.Millisecond)
		assert.Contains(t, []int{0, n}, len(first), "сообщения устройства разошлись по участникам группы")
	})

	t.Run("rate limit on every node", func(t *testing.T) {
		for i, b := range nodes {
			id := uuid.New()
			dev := device(t, b, id)
			topic := "devices/" + id.String() + "/telemetry"
			const n = 4
			start := time.Now()
			for range n {
				publishRC(t, dev, topic)
			}
			assert.GreaterOrEqual(t, time.Since(start), time.Duration(n-2)*messagePeriod, "узел %d: ограничение частоты не действует", i)
		}
	})

	t.Run("ban and kick apply to the whole cluster", func(t *testing.T) {
		// API вызывается на одном узле, сессия живёт на другом: приложение
		// обращается к брокеру через Service, узел ему неизвестен.
		api, err := brokerapi.New(brokerapi.Config{URL: nodes[0].DashboardURL, Key: nodes[0].APIKey, Secret: nodes[0].APISecret})
		require.NoError(t, err)
		id := uuid.New()
		cert := p.DeviceCert(t, id.String())
		conn, err := dialTLS(t, nodes[2], nodes[2].ClientTLS(cert))
		require.NoError(t, err)
		lost := make(chan struct{})
		var once sync.Once
		dev := paho.NewClient(paho.ClientConfig{Conn: conn,
			OnServerDisconnect: func(*paho.Disconnect) { once.Do(func() { close(lost) }) },
			OnClientError:      func(error) { once.Do(func() { close(lost) }) }})
		ack, err := dev.Connect(t.Context(), &paho.Connect{ClientID: id.String(), CleanStart: true, KeepAlive: 30})
		require.NoError(t, err)
		require.Equal(t, byte(rcSuccess), ack.ReasonCode)
		require.Eventually(t, func() bool { on, err := api.Online(t.Context(), id.String()); return err == nil && on },
			10*time.Second, 100*time.Millisecond, "сессия на другом узле видна")

		start := time.Now()
		require.NoError(t, api.Ban(t.Context(), id.String(), time.Now().Add(2*time.Minute), "test"))
		_, err = api.Kick(t.Context(), id.String())
		require.NoError(t, err)
		select {
		case <-lost:
		case <-time.After(10 * time.Second):
			t.Fatal("сессия на другом узле не разорвана")
		}
		for i, b := range nodes {
			require.Eventually(t, func() bool { _, rc := accepted(t, b, cert); return rc == rcBanned },
				10*time.Second, 200*time.Millisecond, "узел %d принимает запрещённого клиента", i)
		}
		t.Logf("запрет на всех узлах через %s", time.Since(start).Round(time.Millisecond))
	})

	t.Run("reconnect may get server busy", func(t *testing.T) {
		// Несколько подключений одного клиента сразу: каждое принято или
		// получило 0x89 (бывает, что все девять), отказа «запрещён» нет.
		// Прошивка считает 0x89 временным отказом, и следующая попытка
		// проходит.
		id := uuid.New()
		cert := p.DeviceCert(t, id.String())
		var mu sync.Mutex
		codes := map[byte]int{}
		var wg sync.WaitGroup
		for i := range 9 {
			wg.Go(func() {
				ok, rc := accepted(t, nodes[i%len(nodes)], cert)
				if !ok && rc == 0 {
					return // разрыв вытесненного подключения до CONNACK
				}
				mu.Lock()
				codes[rc]++
				mu.Unlock()
			})
		}
		wg.Wait()
		t.Logf("коды CONNACK: %v", codes)
		for rc := range codes {
			assert.Contains(t, []byte{rcSuccess, rcServerBusy}, rc)
		}
		require.Eventually(t, func() bool { ok, _ := accepted(t, nodes[0], cert); return ok },
			15*time.Second, 200*time.Millisecond, "повторное подключение принято")
	})

	t.Run("revocation refused on every node", func(t *testing.T) {
		// NFR-SEC-5: кэш списка локален у узла, поэтому отказ измеряется на
		// каждом. Подключение к каждому узлу наполняет его кэш.
		cert := p.DeviceCert(t, uuid.NewString())
		for i, b := range nodes {
			ok, _ := accepted(t, b, cert)
			require.True(t, ok, "узел %d: до отзыва сертификат принимается", i)
		}
		p.ServeCRL(t, p.CRLHandler(cert.Leaf.SerialNumber))
		start := time.Now()
		var wg sync.WaitGroup
		took := make([]time.Duration, len(nodes))
		for i, b := range nodes {
			wg.Go(func() {
				deadline := time.Now().Add(90 * time.Second)
				for time.Now().Before(deadline) {
					if ok, _ := accepted(t, b, cert); !ok {
						took[i] = time.Since(start)
						return
					}
					time.Sleep(time.Second)
				}
			})
		}
		wg.Wait()
		t.Logf("отказ по списку отзыва на узлах: %v", took)
		for i, d := range took {
			assert.Positive(t, d, "узел %d принимает отозванный сертификат", i)
			assert.LessOrEqual(t, d, 75*time.Second, "узел %d: период обновления (60 с) + запрос списка (5 с) + запас", i)
		}
	})

	t.Run("node loss keeps other sessions", func(t *testing.T) {
		group := "cluster-" + uuid.NewString()[:8]
		got := subscriber(t, nodes[0], group)
		stay, gone := uuid.New(), uuid.New()
		onStay := device(t, nodes[1], stay)
		// Сессия этого устройства умрёт вместе с узлом, поэтому без connect:
		// проверка Disconnect в его очистке на закрытом соединении упала бы.
		onGone := paho.NewClient(paho.ClientConfig{Conn: nodes[2].DialDevice(t, gone.String())})
		ack, err := onGone.Connect(t.Context(), &paho.Connect{ClientID: gone.String(), CleanStart: true, KeepAlive: 30})
		require.NoError(t, err)
		require.Equal(t, byte(rcSuccess), ack.ReasonCode)
		stayTopic := "devices/" + stay.String() + "/telemetry"
		goneTopic := "devices/" + gone.String() + "/telemetry"
		require.Equal(t, byte(rcSuccess), publishRC(t, onStay, stayTopic))
		recvOne(t, got, stayTopic)

		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		require.NoError(t, c.Stop(ctx, 2))

		// Устройство другого узла сессии не теряет, подписчик получает.
		require.Equal(t, byte(rcSuccess), publishRC(t, onStay, stayTopic), "сессия на живом узле разорвана")
		recvOne(t, got, stayTopic)
		// Устройство отказавшего узла подключается к другому (балансировщик).
		again := paho.NewClient(paho.ClientConfig{Conn: nodes[1].DialDevice(t, gone.String())})
		ack, err = again.Connect(t.Context(), &paho.Connect{ClientID: gone.String(), CleanStart: true, KeepAlive: 30})
		require.NoError(t, err)
		require.Equal(t, byte(rcSuccess), ack.ReasonCode)
		require.Equal(t, byte(rcSuccess), publishRC(t, again, goneTopic))
		recvOne(t, got, goneTopic)
		require.Eventually(t, func() bool {
			nodesNow, err := nodes[0].Nodes(t.Context())
			if err != nil {
				return false
			}
			down := 0
			for _, n := range nodesNow {
				if n.NodeStatus != "running" {
					down++
				}
			}
			return down == 1
		}, 30*time.Second, 200*time.Millisecond, "кластер видит отказ узла")
	})
}
