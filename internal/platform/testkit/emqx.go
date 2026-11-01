package testkit

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Учётная запись сервиса в тестах — из deploy/emqx/auth-bootstrap.csv
// (тот же файл, что в dev). Устройства аутентифицируются сертификатом
// PKI теста (R1.1.4).
const (
	emqxServiceUsername = "alveola-ingestion"
	// #nosec G101 -- учётная запись dev из deploy/emqx/auth-bootstrap.csv.
	emqxServicePassword = "alveola-dev" //nolint:gosec // учётная запись dev из deploy/emqx/auth-bootstrap.csv
	// Ключ HTTP API — из deploy/emqx/api-keys.bootstrap (R1.1.5).
	// #nosec G101 -- имя ключа API dev из deploy/emqx/api-keys.bootstrap.
	emqxAPIKey = "alveola-revoker" //nolint:gosec // имя ключа API dev
	// #nosec G101 -- ключ API dev из deploy/emqx/api-keys.bootstrap.
	emqxAPISecret = "alveola-dev-api-secret" //nolint:gosec // ключ API dev из deploy/emqx/api-keys.bootstrap
)

// EMQXBroker — брокер MQTT, общий для всех тестов пакета. Логического
// разделения у брокера нет: тесты разделяются уникальными идентификаторами
// клиентов и топиками.
//
// Брокер запущен с конфигурацией deploy/emqx (R0.3.3, R1.1.4, R1.1.5):
// слушатель устройств принимает только сертификат клиента под корнем
// устройств PKI теста (идентификатор клиента — CN), не отозванный по
// списку отзыва (сервер TestPKI.CRLURL на машине теста), и ограничивает
// частоту публикации; слушатель сервисов принимает учётные записи
// встроенной базы.
type EMQXBroker struct {
	// BrokerURL — слушатель устройств с mTLS, mqtts://localhost:port:
	// сертификат сервера брокера выпущен на localhost (PKI теста).
	BrokerURL string
	// Addr — тот же адрес в виде host:port, для tls.Dial.
	Addr string
	// InternalURL — слушатель сервисов, mqtt://host:port (конфигурация
	// mqtt.broker_url приложения).
	InternalURL string
	// InternalAddr — тот же адрес в виде host:port.
	InternalAddr string
	// DashboardURL — HTTP API и панель управления (порт 18083).
	DashboardURL string
	// ServiceUsername, ServicePassword — учётная запись подписчика
	// конвейера приёма на слушателе сервисов (mqtt.username, mqtt.password).
	ServiceUsername string
	ServicePassword string
	// APIKey, APISecret — ключ HTTP API брокера (DashboardURL + /api/v5):
	// запрет идентификатора клиента и разрыв сессии при отзыве сертификата
	// (provisioning.broker_api_key, broker_api_secret; R1.1.5).
	APIKey    string
	APISecret string

	hook *authzHook
	pki  *TestPKI
}

// DeviceTLS — конфигурация TLS устройства deviceID для слушателя
// устройств: операционный сертификат, выпущенный промежуточным центром
// устройств PKI теста (TestPKI.DeviceCert), и проверка сертификата брокера
// корнем серверов по имени localhost.
func (b EMQXBroker) DeviceTLS(t testing.TB, deviceID string) *tls.Config {
	t.Helper()
	return b.ClientTLS(b.pki.DeviceCert(t, deviceID))
}

// ClientTLS — конфигурация TLS клиента слушателя устройств с сертификатом
// cert (любой иерархии: тесты отказа предъявляют и чужие).
func (b EMQXBroker) ClientTLS(cert ...tls.Certificate) *tls.Config {
	return &tls.Config{RootCAs: b.pki.ServerPool(), ServerName: "localhost", Certificates: cert, MinVersion: tls.VersionTLS12}
}

// DialDevice — соединение TLS устройства deviceID со слушателем устройств
// (для paho.ClientConfig.Conn).
func (b EMQXBroker) DialDevice(t testing.TB, deviceID string) net.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := (&tls.Dialer{Config: b.DeviceTLS(t, deviceID)}).DialContext(ctx, "tcp", b.Addr)
	if err != nil {
		t.Fatalf("testkit: подключение устройства %s к брокеру: %v", deviceID, err)
	}
	return c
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

// Presence направляет вызовы вебхука присутствия брокера (POST
// /broker/presence: подключение и отключение клиентов, R1.2.5) обработчику
// h до конца теста; по умолчанию вебхук отвечает 204 и событий никто не
// получает. Как и Authorize, тесты с Presence не параллельны: брокер общий
// для пакета, а обработчик один.
func (b EMQXBroker) Presence(t testing.TB, h http.Handler) {
	t.Helper()
	b.hook.mu.Lock()
	b.hook.presence = h
	b.hook.mu.Unlock()
	t.Cleanup(func() {
		b.hook.mu.Lock()
		b.hook.presence = nil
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
	// presence — обработчик вебхука присутствия (R1.2.5); nil — 204.
	presence http.Handler
}

func (a *authzHook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	h, presence := a.h, a.presence
	a.mu.Unlock()
	if r.URL.Path == "/broker/presence" {
		if presence == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		presence.ServeHTTP(w, r)
		return
	}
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
	if n := emqxNodes(); n > 1 {
		c, err := startEMQXCluster(n)
		if err != nil {
			return EMQXBroker{}, err
		}
		return c.Nodes[0], nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	shared, err := newEMQXShared()
	if err != nil {
		return EMQXBroker{}, err
	}
	b, _, err := runEMQX(ctx, shared, map[string]string{"EMQX_NODE__NAME": "emqx@127.0.0.1"})
	if err != nil {
		return EMQXBroker{}, err
	}
	return b, waitEMQXService(ctx, b)
}

// waitEMQXService ждёт, пока слушатель 1884 примет учётную запись сервиса:
// /status и открытый порт приходят раньше загрузки auth-bootstrap.csv, и
// подключение в этот промежуток получает 0x87 «не авторизован».
func waitEMQXService(ctx context.Context, b EMQXBroker) error {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		err := emqxServiceLogin(ctx, b)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("брокер не принял учётную запись сервиса: %w", errors.Join(ctx.Err(), err))
		case <-tick.C:
		}
	}
}

func emqxServiceLogin(ctx context.Context, b EMQXBroker) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", b.InternalAddr)
	if err != nil {
		return err
	}
	c := paho.NewClient(paho.ClientConfig{Conn: conn})
	_, err = c.Connect(ctx, &paho.Connect{ClientID: "testkit-probe", CleanStart: true, KeepAlive: 30,
		UsernameFlag: true, Username: b.ServiceUsername, PasswordFlag: true, Password: []byte(b.ServicePassword)})
	if err != nil {
		return errors.Join(err, conn.Close())
	}
	return c.Disconnect(&paho.Disconnect{})
}

// emqxShared — общее у узлов одного брокера: hook на машине теста.
type emqxShared struct {
	hook *authzHook
	port int
}

func newEMQXShared() (*emqxShared, error) {
	hook := &authzHook{}
	port, err := startHook(hook)
	if err != nil {
		return nil, err
	}
	return &emqxShared{hook: hook, port: port}, nil
}

// runEMQX запускает контейнер брокера с конфигурацией deploy/emqx. env —
// имя узла и обнаружение кластера, opts — сеть контейнера.
func runEMQX(ctx context.Context, shared *emqxShared, env map[string]string,
	opts ...testcontainers.ContainerCustomizer) (EMQXBroker, testcontainers.Container, error) {
	p, err := pkiOnce()
	if err != nil {
		return EMQXBroker{}, nil, err
	}

	root, err := repoRoot()
	if err != nil {
		return EMQXBroker{}, nil, err
	}
	hook, hookPort := shared.hook, shared.port
	file := func(name string) testcontainers.ContainerFile {
		return testcontainers.ContainerFile{
			HostFilePath:      filepath.Join(root, "deploy", "emqx", name),
			ContainerFilePath: "/opt/emqx/etc/" + name,
			FileMode:          0o644,
		}
	}
	cert := func(name string) testcontainers.ContainerFile {
		return testcontainers.ContainerFile{HostFilePath: p.File(name), ContainerFilePath: "/opt/emqx/etc/certs/" + name, FileMode: 0o644}
	}
	customizers := append([]testcontainers.ContainerCustomizer{
		testcontainers.WithExposedPorts("8883/tcp", "1884/tcp", "18083/tcp"),
		testcontainers.WithEnv(env),
		testcontainers.WithEnv(map[string]string{
			// Авторизационный hook (R0.6.1) — сервер теста на машине, где
			// запущен тест; адрес переопределяет значение dev из emqx.conf.
			"EMQX_AUTHORIZATION__SOURCES__1__URL": "http://host.docker.internal:" + strconv.Itoa(hookPort) + "/broker/authz",
			// Вебхук присутствия (R1.2.5) — тот же сервер теста.
			"EMQX_CONNECTORS__HTTP__ALVEOLA_PRESENCE__URL": "http://host.docker.internal:" + strconv.Itoa(hookPort),
		}),
		// host.docker.internal есть в Docker Desktop, но не в Docker на
		// Linux (CI): там имя задаётся записью host-gateway.
		testcontainers.WithHostConfigModifier(func(hc *container.HostConfig) {
			hc.ExtraHosts = append(hc.ExtraHosts, "host.docker.internal:host-gateway")
		}),
		testcontainers.WithFiles(file("emqx.conf"), file("acl.conf"), file("auth-bootstrap.csv"), file("api-keys.bootstrap")),
		// PKI теста (R1.1.4): доверие к сертификатам устройств и
		// сертификат сервера localhost — те же имена, что у make dev-pki.
		testcontainers.WithFiles(cert(PKIFileDeviceCA), cert(PKIFileServerCert), cert(PKIFileServerKey)),
		// /status отвечает 200, когда узел запущен и принимает
		// подключения; порты MQTT открываются раньше полной готовности.
		// Узел кластера готов только после входа в него: приложения брокера
		// перезапускаются. Срок — у контекста запуска, а не 60 с по умолчанию.
		testcontainers.WithWaitStrategyAndDeadline(emqxClusterTimeout,
			wait.ForHTTP("/status").WithPort("18083/tcp").WithStartupTimeout(emqxClusterTimeout),
			wait.ForListeningPort("8883/tcp").WithStartupTimeout(emqxClusterTimeout),
			wait.ForListeningPort("1884/tcp").WithStartupTimeout(emqxClusterTimeout),
		),
	}, opts...)
	c, err := testcontainers.Run(ctx, EMQXImage, customizers...)
	if c != nil {
		registerStop(func(context.Context) error { return testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		return EMQXBroker{}, nil, fmt.Errorf("контейнер %s: %w", EMQXImage, err)
	}
	host, err := c.Host(ctx)
	if err != nil {
		return EMQXBroker{}, nil, err
	}
	// Имя localhost — в сертификате сервера брокера (PKI теста).
	if host == "127.0.0.1" {
		host = "localhost"
	}
	addr := func(port string) (string, error) {
		p, err := c.MappedPort(ctx, port)
		if err != nil {
			return "", err
		}
		return net.JoinHostPort(host, p.Port()), nil
	}
	device, err := addr("8883/tcp")
	if err != nil {
		return EMQXBroker{}, nil, err
	}
	internal, err := addr("1884/tcp")
	if err != nil {
		return EMQXBroker{}, nil, err
	}
	api, err := addr("18083/tcp")
	if err != nil {
		return EMQXBroker{}, nil, err
	}
	return EMQXBroker{
		BrokerURL:       "mqtts://" + device,
		Addr:            device,
		InternalURL:     "mqtt://" + internal,
		InternalAddr:    internal,
		DashboardURL:    "http://" + api,
		ServiceUsername: emqxServiceUsername,
		ServicePassword: emqxServicePassword,
		APIKey:          emqxAPIKey,
		APISecret:       emqxAPISecret,
		hook:            hook,
		pki:             p,
	}, c, nil
}
