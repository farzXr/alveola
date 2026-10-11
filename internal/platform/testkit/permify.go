package testkit

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/config"
)

// PermifyImage — движок авторизации (13a-technology-stack.md, раздел 6.2;
// R1.3.1). Версия та же, что в deploy/compose и deploy/staging/permify.yaml.
const PermifyImage = "ghcr.io/permify/permify:v1.7.4"

// PermifyToken — заранее выданный ключ Permify тестов.
const PermifyToken = "testkit-permify-key" // #nosec G101 -- ключ тестового контейнера

// PermifyTenant — арендатор Permify одного теста в общем на пакет
// контейнере: у каждого вызова Permify(t) свой арендатор со схемой
// schema.perm, и тесты не видят отношений друг друга. Хранилище
// контейнера — в памяти (database.engine=memory): в кластере — PostgreSQL
// (deploy/staging/permify.yaml), но язык схемы и ответы API от хранилища
// не зависят.
type PermifyTenant struct {
	// URL — http://host:port HTTP API (permify.url).
	URL string
	// Token — ключ (permify.token).
	Token string
	// Tenant — арендатор теста (permify.tenant).
	Tenant string
	// SchemaVersion — версия схемы, записанной в арендатора.
	SchemaVersion string
}

// Config — раздел permify конфигурации приложения для арендатора теста.
func (p PermifyTenant) Config() config.Permify {
	return config.Permify{URL: p.URL, Token: config.Secret(p.Token), Tenant: p.Tenant, Timeout: 5 * time.Second}
}

// Client — клиент Permify арендатора теста.
func (p PermifyTenant) Client(t testing.TB) *permify.Client {
	t.Helper()
	c, err := permify.New(p.Config(), nil)
	if err != nil {
		t.Fatalf("testkit: клиент Permify: %v", err)
	}
	return c
}

var permifyStart = sync.OnceValues(startPermify)

// Permify запускает Permify при первом обращении и возвращает нового
// арендатора с записанной схемой отношений.
func Permify(t testing.TB) PermifyTenant {
	t.Helper()
	base, err := permifyStart()
	if err != nil {
		t.Fatalf("testkit: запуск Permify: %v", err)
	}
	p := PermifyTenant{URL: base, Token: PermifyToken, Tenant: "t-" + strings.ReplaceAll(uuid.NewString(), "-", "")}
	admin, err := permify.New(config.Permify{URL: base, Token: PermifyToken, Tenant: "t1", Timeout: 10 * time.Second}, nil)
	if err != nil {
		t.Fatalf("testkit: клиент Permify: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := admin.CreateTenant(ctx, p.Tenant, t.Name()); err != nil {
		t.Fatalf("testkit: арендатор Permify: %v", err)
	}
	if p.SchemaVersion, err = p.Client(t).WriteSchema(ctx, permify.Schema); err != nil {
		t.Fatalf("testkit: схема Permify: %v", err)
	}
	return p
}

func startPermify() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	c, err := testcontainers.Run(ctx, PermifyImage,
		testcontainers.WithCmd("serve",
			"--database-engine=memory",
			"--authn-enabled", "--authn-method=preshared", "--authn-preshared-keys="+PermifyToken),
		testcontainers.WithExposedPorts("3476/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/healthz").WithPort("3476/tcp")),
	)
	if c != nil {
		registerStop(func(context.Context) error { return testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		return "", fmt.Errorf("контейнер %s: %w", PermifyImage, err)
	}
	host, err := c.Host(ctx)
	if err != nil {
		return "", err
	}
	port, err := c.MappedPort(ctx, "3476/tcp")
	if err != nil {
		return "", err
	}
	return "http://" + net.JoinHostPort(host, port.Port()), nil
}
