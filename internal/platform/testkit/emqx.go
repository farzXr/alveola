package testkit

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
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

	hook *authzHook
}

// Authorize направляет запросы авторизационного hook брокера (источник
// type = http в deploy/emqx/emqx.conf, R0.6.1) обработчику h до конца
// теста. По умолчанию hook отвечает ignore на всё, и решение принимает
// файловый ACL — брокер ведёт себя так же, как до появления hook.
//
// Брокер общий для пакета, а обработчик один, поэтому тесты, вызывающие
// Authorize, не должны выполняться параллельно с другими такими же.
// Обработчик — например, adapter/brokerauthz над тем же реестром, что
// у теста, либо обратный прокси на служебный слушатель приложения.
func (b EMQXBroker) Authorize(t testing.TB, h http.Handler) {
	t.Helper()
	b.hook.mu.Lock()
	b.hook.h = h
	b.hook.mu.Unlock()
	t.Cleanup(func() {
		b.hook.mu.Lock()
		b.hook.h = nil
		b.hook.mu.Unlock()
	})
}

// authzHook — HTTP-сервер на машине теста, которого брокер в контейнере
// достигает по host.docker.internal. Адрес hook задаётся контейнеру при
// запуске, а запускается брокер один раз на пакет: поэтому сервер один,
// а обработчик подменяется (Authorize).
type authzHook struct {
	mu sync.Mutex
	h  http.Handler
}

func (a *authzHook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	h := a.h
	a.mu.Unlock()
	if h == nil {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":"ignore"}`)) //nolint:errcheck // ответ брокеру; разрыв он трактует как ignore
		return
	}
	h.ServeHTTP(w, r)
}

// startHook поднимает сервер hook на всех интерфейсах: брокер приходит
// не с петлевого адреса, а из сети Docker (через host-gateway).
func startHook(h *authzHook) (int, error) {
	// #nosec G102 -- тестовый сервер: брокер в контейнере достигает машину теста через шлюз сети Docker.
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "0.0.0.0:0") //nolint:gosec // см. комментарий выше
	if err != nil {
		return 0, fmt.Errorf("hook брокера: %w", err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Printf("testkit: hook брокера остановлен: %v\n", err) //nolint:forbidigo // журнал тестового процесса
		}
	}()
	registerStop(srv.Shutdown)
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		return 0, errors.New("hook брокера: адрес слушателя не TCP")
	}
	return addr.Port, nil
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
	hook := &authzHook{}
	hookPort, err := startHook(hook)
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
			// Авторизационный hook (R0.6.1) — сервер теста на машине, где
			// запущен тест; адрес переопределяет значение dev из emqx.conf.
			"EMQX_AUTHORIZATION__SOURCES__1__URL": "http://host.docker.internal:" + strconv.Itoa(hookPort) + "/broker/authz",
		}),
		// host.docker.internal есть в Docker Desktop, но не в Docker на
		// Linux (CI): там имя задаётся записью host-gateway.
		testcontainers.WithHostConfigModifier(func(hc *container.HostConfig) {
			hc.ExtraHosts = append(hc.ExtraHosts, "host.docker.internal:host-gateway")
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
		hook:              hook,
	}, nil
}
