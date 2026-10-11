package testkit

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Учётные данные брокера в тестах. Сервисная учётная запись — из
// deploy/emqx/auth-bootstrap.csv (тот же файл, что в dev); секрет токенов
// устройств задаётся контейнеру переменной окружения, как в dev и в
// кластере (в файле конфигурации его нет).
const (
	emqxServiceUsername = "alveola-ingestion"
	// #nosec G101 -- учётная запись dev из deploy/emqx/auth-bootstrap.csv.
	emqxServicePassword   = "alveola-dev"                            //nolint:gosec // учётная запись dev из deploy/emqx/auth-bootstrap.csv
	emqxDeviceTokenSecret = "testkit-device-token-secret-0000000001" // gitleaks:allow
)

// EMQXBroker — брокер MQTT, общий для всех тестов пакета. Логического
// разделения у брокера нет: тесты разделяются уникальными идентификаторами
// клиентов и топиками.
//
// Брокер запущен с конфигурацией deploy/emqx (R0.3.3): слушатель
// устройств принимает только токен JWT с subject, равным идентификатору
// клиента, и ограничивает частоту публикации; слушатель сервисов
// принимает учётные записи встроенной базы.
type EMQXBroker struct {
	// BrokerURL — слушатель устройств без TLS, mqtt://host:port.
	BrokerURL string
	// Addr — тот же адрес в виде host:port, для net.Dial.
	Addr string
	// InternalURL — слушатель сервисов, mqtt://host:port (конфигурация
	// mqtt.broker_url приложения).
	InternalURL string
	// InternalAddr — тот же адрес в виде host:port.
	InternalAddr string
	// DashboardURL — HTTP API и панель управления (порт 18083).
	DashboardURL string
	// DeviceTokenSecret — секрет HMAC токенов устройств (конфигурация
	// mqtt.device_token_secret приложения).
	DeviceTokenSecret string
	// ServiceUsername, ServicePassword — учётная запись подписчика
	// конвейера приёма на слушателе сервисов (mqtt.username, mqtt.password).
	ServiceUsername string
	ServicePassword string
}

var emqxStart = sync.OnceValues(startEMQX)

// EMQX возвращает адреса брокера EMQX, запуская его при первом
// обращении.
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

	root, err := repoRoot()
	if err != nil {
		return EMQXBroker{}, err
	}
	file := func(name string) testcontainers.ContainerFile {
		return testcontainers.ContainerFile{
			HostFilePath:      filepath.Join(root, "deploy", "emqx", name),
			ContainerFilePath: "/opt/emqx/etc/" + name,
			FileMode:          0o644,
		}
	}
	c, err := testcontainers.Run(ctx, EMQXImage,
		testcontainers.WithExposedPorts("1883/tcp", "1884/tcp", "18083/tcp"),
		testcontainers.WithEnv(map[string]string{
			"EMQX_NODE__NAME": "emqx@127.0.0.1",
			"EMQX_LISTENERS__TCP__DEFAULT__AUTHENTICATION__1__SECRET": emqxDeviceTokenSecret,
		}),
		testcontainers.WithFiles(file("emqx.conf"), file("acl.conf"), file("auth-bootstrap.csv")),
		// /status отвечает 200, когда узел запущен и принимает
		// подключения; порты MQTT открываются раньше полной готовности.
		testcontainers.WithWaitStrategy(
			wait.ForHTTP("/status").WithPort("18083/tcp"),
			wait.ForListeningPort("1883/tcp"),
			wait.ForListeningPort("1884/tcp"),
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
	addr := func(port string) (string, error) {
		p, err := c.MappedPort(ctx, port)
		if err != nil {
			return "", err
		}
		return net.JoinHostPort(host, p.Port()), nil
	}
	device, err := addr("1883/tcp")
	if err != nil {
		return EMQXBroker{}, err
	}
	internal, err := addr("1884/tcp")
	if err != nil {
		return EMQXBroker{}, err
	}
	api, err := addr("18083/tcp")
	if err != nil {
		return EMQXBroker{}, err
	}
	return EMQXBroker{
		BrokerURL:         "mqtt://" + device,
		Addr:              device,
		InternalURL:       "mqtt://" + internal,
		InternalAddr:      internal,
		DashboardURL:      "http://" + api,
		DeviceTokenSecret: emqxDeviceTokenSecret,
		ServiceUsername:   emqxServiceUsername,
		ServicePassword:   emqxServicePassword,
	}, nil
}
