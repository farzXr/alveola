package testkit

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// RabbitMQImage — брокер очереди уведомлений (решение Р-12, R2.4.1): тот
// же выпуск, что в deploy/staging/rabbitmq.yaml и deploy/compose
// (профиль rabbitmq); образ с модулем управления — тесты заводят
// виртуальные хосты и пользователей через его HTTP API.
const RabbitMQImage = "rabbitmq:4.3.7-management"

// Учётная запись администратора контейнера тестов: полные права на
// хосты, заведённые Vhost и VhostNamed.
const (
	RabbitAdminUser     = "admin"
	RabbitAdminPassword = "admin-test"
)

// RabbitMQServer — брокер, общий для тестов пакета. Изоляция — свой
// виртуальный хост на тест (Vhost): очереди с одинаковыми именами в разных
// хостах независимы.
type RabbitMQServer struct {
	// AMQPAddr — host:port AMQP без TLS.
	AMQPAddr string
	// APIURL — http://host:port HTTP API управления.
	APIURL string
}

// RabbitVhost — виртуальный хост теста.
type RabbitVhost struct {
	Server RabbitMQServer
	Name   string
	// URL — amqp://host:port/<vhost> без учётных данных (раздел
	// конфигурации rabbitmq.url).
	URL string
	// AdminUser, AdminPassword — администратор с полными правами на хост.
	AdminUser, AdminPassword string
}

var rabbitStart = sync.OnceValues(startRabbitMQ)

// RabbitMQ возвращает брокер, запуская его при первом обращении.
func RabbitMQ(t testing.TB) RabbitMQServer {
	t.Helper()
	s, err := rabbitStart()
	if err != nil {
		t.Fatalf("testkit: запуск RabbitMQ: %v", err)
	}
	return s
}

func startRabbitMQ() (RabbitMQServer, error) {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	c, err := testcontainers.Run(ctx, RabbitMQImage,
		testcontainers.WithExposedPorts("5672/tcp", "15672/tcp"),
		testcontainers.WithEnv(map[string]string{
			"RABBITMQ_DEFAULT_USER": RabbitAdminUser,
			"RABBITMQ_DEFAULT_PASS": RabbitAdminPassword,
		}),
		// Узел Erlang поднимается десятки секунд, на загруженной машине —
		// дольше минуты (предел WithWaitStrategy и каждой проверки по
		// умолчанию): предел — общий startTimeout. Порт AMQP проверяется только снаружи: проверка
		// изнутри контейнера (exec) на загруженной машине сама не укладывается
		// в срок.
		testcontainers.WithWaitStrategyAndDeadline(startTimeout,
			wait.ForListeningPort("5672/tcp").SkipInternalCheck().WithStartupTimeout(startTimeout),
			wait.ForHTTP("/api/health/checks/virtual-hosts").WithPort("15672/tcp").
				WithBasicAuth(RabbitAdminUser, RabbitAdminPassword).WithStartupTimeout(startTimeout)),
	)
	if c != nil {
		registerStop(func(context.Context) error { return testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		return RabbitMQServer{}, fmt.Errorf("контейнер %s: %w", RabbitMQImage, err)
	}
	host, err := c.Host(ctx)
	if err != nil {
		return RabbitMQServer{}, err
	}
	amqpPort, err := c.MappedPort(ctx, "5672/tcp")
	if err != nil {
		return RabbitMQServer{}, err
	}
	apiPort, err := c.MappedPort(ctx, "15672/tcp")
	if err != nil {
		return RabbitMQServer{}, err
	}
	return RabbitMQServer{
		AMQPAddr: net.JoinHostPort(host, amqpPort.Port()),
		APIURL:   "http://" + net.JoinHostPort(host, apiPort.Port()),
	}, nil
}

// Vhost заводит виртуальный хост теста со случайным именем (удаляется по
// окончании теста) с полными правами администратора.
func (s RabbitMQServer) Vhost(t testing.TB) RabbitVhost {
	t.Helper()
	return s.VhostNamed(t, s.VhostName(t))
}

// VhostName — случайное имя хоста без его создания: тест подключается к
// ещё не существующему хосту (брокер недоступен для клиента) и создаёт
// его позже (VhostNamed).
func (s RabbitMQServer) VhostName(t testing.TB) string {
	t.Helper()
	return "t-" + randomHex(t, 6)
}

// VhostURL — адрес AMQP хоста name (раздел конфигурации rabbitmq.url).
func (s RabbitMQServer) VhostURL(name string) string {
	return "amqp://" + s.AMQPAddr + "/" + url.PathEscape(name)
}

// VhostNamed заводит виртуальный хост name (удаляется по окончании теста)
// с полными правами администратора.
func (s RabbitMQServer) VhostNamed(t testing.TB, name string) RabbitVhost {
	t.Helper()
	ctx := t.Context()
	if err := s.api(ctx, http.MethodPut, "/api/vhosts/"+url.PathEscape(name), map[string]any{}); err != nil {
		t.Fatalf("testkit: виртуальный хост RabbitMQ: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = s.api(ctx, http.MethodDelete, "/api/vhosts/"+url.PathEscape(name), nil) //nolint:errcheck // контейнер всё равно удаляется в конце прогона
	})
	if err := s.permit(ctx, name, RabbitAdminUser, ".*", ".*", ".*"); err != nil {
		t.Fatalf("testkit: права администратора RabbitMQ: %v", err)
	}
	return RabbitVhost{Server: s, Name: name, URL: s.VhostURL(name),
		AdminUser: RabbitAdminUser, AdminPassword: RabbitAdminPassword}
}

// User заводит пользователя хоста с правами configure, write, read
// (регулярные выражения имён, как в Permission Messaging Topology
// Operator) и возвращает его имя и пароль.
func (v RabbitVhost) User(t testing.TB, configure, write, read string) (string, string) {
	t.Helper()
	name, password := v.Name+"-app", randomHex(t, 16)
	ctx := t.Context()
	if err := v.Server.api(ctx, http.MethodPut, "/api/users/"+url.PathEscape(name),
		map[string]any{"password": password, "tags": ""}); err != nil {
		t.Fatalf("testkit: пользователь RabbitMQ: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = v.Server.api(ctx, http.MethodDelete, "/api/users/"+url.PathEscape(name), nil) //nolint:errcheck // контейнер всё равно удаляется в конце прогона
	})
	if err := v.Server.permit(ctx, v.Name, name, configure, write, read); err != nil {
		t.Fatalf("testkit: права пользователя RabbitMQ: %v", err)
	}
	return name, password
}

// CloseConnections закрывает со стороны брокера все соединения хоста —
// как при отказе узла: клиент должен переподключиться сам.
func (v RabbitVhost) CloseConnections(ctx context.Context) (int, error) {
	var conns []struct {
		Name  string `json:"name"`
		Vhost string `json:"vhost"`
	}
	if err := v.Server.getJSON(ctx, "/api/vhosts/"+url.PathEscape(v.Name)+"/connections", &conns); err != nil {
		return 0, err
	}
	for _, c := range conns {
		if err := v.Server.api(ctx, http.MethodDelete, "/api/connections/"+url.PathEscape(c.Name), nil); err != nil {
			return 0, err
		}
	}
	return len(conns), nil
}

// ConnectionNames — имена, заданные клиентами соединениям хоста. Статистика
// модуля управления обновляется раз в несколько секунд.
func (v RabbitVhost) ConnectionNames(ctx context.Context) ([]string, error) {
	var conns []struct {
		Name string `json:"user_provided_name"`
	}
	if err := v.Server.getJSON(ctx, "/api/vhosts/"+url.PathEscape(v.Name)+"/connections", &conns); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(conns))
	for _, c := range conns {
		names = append(names, c.Name)
	}
	return names, nil
}

// QueueDepth — число сообщений очереди queue (готовых и выданных без
// подтверждения). Статистика модуля управления обновляется раз в
// несколько секунд; точный счёт — у AMQP (QueueDeclarePassive).
func (v RabbitVhost) QueueDepth(ctx context.Context, queue string) (int, error) {
	var q struct {
		Messages int `json:"messages"`
	}
	err := v.Server.getJSON(ctx, "/api/queues/"+url.PathEscape(v.Name)+"/"+url.PathEscape(queue), &q)
	return q.Messages, err
}

func (s RabbitMQServer) permit(ctx context.Context, vhost, user, configure, write, read string) error {
	return s.api(ctx, http.MethodPut, "/api/permissions/"+url.PathEscape(vhost)+"/"+url.PathEscape(user),
		map[string]string{"configure": configure, "write": write, "read": read})
}

func (s RabbitMQServer) api(ctx context.Context, method, path string, body any) (err error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.APIURL+path, r)
	if err != nil {
		return err
	}
	req.SetBasicAuth(RabbitAdminUser, RabbitAdminPassword)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	// Удаление уже удалённого — не ошибка.
	gone := method == http.MethodDelete && resp.StatusCode == http.StatusNotFound
	if resp.StatusCode >= 300 && !gone {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512)) //nolint:errcheck // тело — только для сообщения
		return fmt.Errorf("rabbitmq %s %s: %s %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

func (s RabbitMQServer) getJSON(ctx context.Context, path string, v any) (err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.APIURL+path, nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(RabbitAdminUser, RabbitAdminPassword)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("rabbitmq GET %s: %s", path, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

func randomHex(t testing.TB, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("testkit: случайное имя: %v", err)
	}
	return fmt.Sprintf("%x", b)
}
