package testkit

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// EMQXBroker — брокер MQTT, общий для всех тестов пакета. Логического
// разделения у брокера нет: тесты разделяются уникальными идентификаторами
// клиентов и топиками.
type EMQXBroker struct {
	// BrokerURL — адрес MQTT без TLS, mqtt://host:port (конфигурация
	// mqtt.broker_url).
	BrokerURL string
	// Addr — тот же адрес в виде host:port, для net.Dial.
	Addr string
	// DashboardURL — HTTP API и панель управления (порт 18083).
	DashboardURL string
}

var emqxStart = sync.OnceValues(startEMQX)

// EMQX возвращает адреса брокера EMQX, запуская его при первом
// обращении. Конфигурация по умолчанию: анонимные подключения разрешены;
// аутентификация устройств и ACL добавляются в задаче R0.3.3.
func EMQX(t testing.TB) EMQXBroker {
	t.Helper()
	e, err := emqxStart()
	if err != nil {
		t.Fatalf("testkit: запуск EMQX: %v", err)
	}
	return e
}

func startEMQX() (EMQXBroker, error) {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	c, err := testcontainers.Run(ctx, EMQXImage,
		testcontainers.WithExposedPorts("1883/tcp", "18083/tcp"),
		testcontainers.WithEnv(map[string]string{"EMQX_NODE__NAME": "emqx@127.0.0.1"}),
		// /status отвечает 200, когда узел запущен и принимает
		// подключения; порт MQTT открывается раньше полной готовности.
		testcontainers.WithWaitStrategy(
			wait.ForHTTP("/status").WithPort("18083/tcp"),
			wait.ForListeningPort("1883/tcp"),
		),
	)
	if c != nil {
		registerStop(func(context.Context) error { return testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		return EMQXBroker{}, fmt.Errorf("контейнер %s: %w", EMQXImage, err)
	}
	host, err := c.Host(ctx)
	if err != nil {
		return EMQXBroker{}, err
	}
	mqttPort, err := c.MappedPort(ctx, "1883/tcp")
	if err != nil {
		return EMQXBroker{}, err
	}
	apiPort, err := c.MappedPort(ctx, "18083/tcp")
	if err != nil {
		return EMQXBroker{}, err
	}
	addr := net.JoinHostPort(host, mqttPort.Port())
	return EMQXBroker{
		BrokerURL:    "mqtt://" + addr,
		Addr:         addr,
		DashboardURL: "http://" + net.JoinHostPort(host, apiPort.Port()),
	}, nil
}
