package testkit

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"alveola/internal/platform/msgbus/avro"
	"alveola/internal/platform/schemareg"
)

// ApicurioImage — реестр схем (13a-technology-stack.md, раздел 2: Apicurio
// Registry 3.0.x; R2.2.3). Версия та же, что в deploy/staging и в compose.
const ApicurioImage = "apicurio/apicurio-registry:3.0.15"

// SchemaRegistry — реестр схем пакета: хранилище в памяти, глобальные
// правила — как в кластере (FULL_TRANSITIVE и VALIDITY=FULL,
// deploy/staging/schema-registry.yaml).
type SchemaRegistry struct {
	// URL — http://host:port (kafka.schema_registry_url).
	URL string
}

// Client — клиент реестра.
func (r SchemaRegistry) Client(t testing.TB) *schemareg.Client {
	t.Helper()
	c, err := schemareg.New(r.URL, nil)
	if err != nil {
		t.Fatalf("testkit: клиент реестра схем: %v", err)
	}
	return c
}

// RegisterCatalog регистрирует схемы каталога gen/avro, как задача миграций
// (alveola migrate schemas); повтор новой версии не создаёт.
func (r SchemaRegistry) RegisterCatalog(t testing.TB) {
	t.Helper()
	catalog, err := avro.Embedded()
	if err != nil {
		t.Fatalf("testkit: каталог схем: %v", err)
	}
	c := r.Client(t)
	for _, topic := range catalog.Topics() {
		s, _ := catalog.Schema(topic)
		if _, err := c.Register(t.Context(), avro.Subject(topic), s.Text()); err != nil {
			t.Fatalf("testkit: регистрация схемы %s: %v", topic, err)
		}
	}
}

var apicurioStart = sync.OnceValues(startApicurio)

// Apicurio возвращает реестр схем пакета, запуская его при первом вызове.
// Реестр общий для тестов пакета: тест, регистрирующий свои версии схем,
// берёт темы с уникальным именем.
func Apicurio(t testing.TB) SchemaRegistry {
	t.Helper()
	r, err := apicurioStart()
	if err != nil {
		t.Fatalf("testkit: запуск реестра схем: %v", err)
	}
	return r
}

func startApicurio() (SchemaRegistry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	c, err := testcontainers.Run(ctx, ApicurioImage,
		testcontainers.WithExposedPorts("8080/tcp"),
		testcontainers.WithEnv(map[string]string{
			"APICURIO_RULES_GLOBAL_COMPATIBILITY": schemareg.FullTransitive,
			"APICURIO_RULES_GLOBAL_VALIDITY":      "FULL",
		}),
		testcontainers.WithWaitStrategyAndDeadline(startTimeout,
			wait.ForHTTP("/health/ready").WithPort("8080/tcp").WithStartupTimeout(startTimeout)),
	)
	if c != nil {
		registerStop(func(context.Context) error { return testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		return SchemaRegistry{}, fmt.Errorf("контейнер %s: %w", ApicurioImage, err)
	}
	host, err := c.Host(ctx)
	if err != nil {
		return SchemaRegistry{}, fmt.Errorf("адрес реестра схем: %w", err)
	}
	port, err := c.MappedPort(ctx, "8080/tcp")
	if err != nil {
		return SchemaRegistry{}, fmt.Errorf("порт реестра схем: %w", err)
	}
	return SchemaRegistry{URL: "http://" + net.JoinHostPort(host, port.Port())}, nil
}
