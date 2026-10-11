package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// MailpitServer — SMTP-заглушка Mailpit (00-conventions.md, раздел 3.3),
// общая для всех тестов пакета. Тесты не мешают друг другу, если каждый
// пишет на свой адрес получателя и ищет письма по нему (Search).
type MailpitServer struct {
	// SMTPAddr — host:port приёма писем (раздел конфигурации smtp.addr);
	// без шифрования и аутентификации.
	SMTPAddr string
	// APIURL — http://host:port веб-интерфейса и API.
	APIURL string
	// InternalSMTPAddr — ip:port приёма писем в сети Docker по умолчанию:
	// по нему письма отправляют другие контейнеры (Keycloak, R0.4.1), для
	// которых адрес SMTPAddr на хосте недоступен.
	InternalSMTPAddr string
}

// MailpitMessage — письмо в выдаче поиска Mailpit (/api/v1/search).
type MailpitMessage struct {
	ID        string `json:"ID"`
	MessageID string `json:"MessageID"`
	Subject   string `json:"Subject"`
	To        []struct {
		Address string `json:"Address"`
	} `json:"To"`
}

var mailpitStart = sync.OnceValues(startMailpit)

// Mailpit возвращает адрес Mailpit, запуская его при первом обращении.
func Mailpit(t testing.TB) MailpitServer {
	t.Helper()
	m, err := mailpitStart()
	if err != nil {
		t.Fatalf("testkit: запуск Mailpit: %v", err)
	}
	return m
}

func startMailpit() (MailpitServer, error) {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	c, err := testcontainers.Run(ctx, MailpitImage,
		testcontainers.WithExposedPorts("1025/tcp", "8025/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/readyz").WithPort("8025/tcp")),
	)
	if c != nil {
		registerStop(func(context.Context) error { return testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		return MailpitServer{}, fmt.Errorf("контейнер %s: %w", MailpitImage, err)
	}
	host, err := c.Host(ctx)
	if err != nil {
		return MailpitServer{}, err
	}
	smtpPort, err := c.MappedPort(ctx, "1025/tcp")
	if err != nil {
		return MailpitServer{}, err
	}
	apiPort, err := c.MappedPort(ctx, "8025/tcp")
	if err != nil {
		return MailpitServer{}, err
	}
	ip, err := c.ContainerIP(ctx)
	if err != nil {
		return MailpitServer{}, err
	}
	return MailpitServer{
		SMTPAddr:         net.JoinHostPort(host, smtpPort.Port()),
		APIURL:           "http://" + net.JoinHostPort(host, apiPort.Port()),
		InternalSMTPAddr: net.JoinHostPort(ip, "1025"),
	}, nil
}

// Search — письма по запросу поиска Mailpit («to:ops@example.com»), новые
// первыми.
func (m MailpitServer) Search(ctx context.Context, query string) ([]MailpitMessage, error) {
	var out struct {
		Messages []MailpitMessage `json:"messages"`
	}
	err := m.getJSON(ctx, "/api/v1/search?query="+url.QueryEscape(query), &out)
	return out.Messages, err
}

// Text — текстовая часть письма id (уже декодированная из
// quoted-printable).
func (m MailpitServer) Text(ctx context.Context, id string) (string, error) {
	var out struct {
		Text string `json:"Text"`
	}
	err := m.getJSON(ctx, "/api/v1/message/"+url.PathEscape(id), &out)
	return out.Text, err
}

// WaitFor ждёт, пока на адрес to придёт n писем, и возвращает их.
func (m MailpitServer) WaitFor(t testing.TB, to string, n int, timeout time.Duration) []MailpitMessage {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		msgs, err := m.Search(t.Context(), "to:"+to)
		if err == nil && len(msgs) >= n {
			return msgs
		}
		if time.Now().After(deadline) {
			t.Fatalf("testkit: за %s на %s пришло писем: %d (ждали %d), ошибка: %v", timeout, to, len(msgs), n, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (m MailpitServer) getJSON(ctx context.Context, path string, v any) (err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.APIURL+path, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("mailpit %s: %s", path, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}
