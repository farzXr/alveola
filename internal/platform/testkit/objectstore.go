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

	"alveola/internal/platform/config"
	"alveola/internal/platform/objectstore"
)

// Учётная запись хранилища тестов — та же, что в dev (deploy/compose).
const (
	objectStoreAccessKey = "alveola-dev"
	// #nosec G101 -- учётная запись dev из deploy/compose/docker-compose.yml.
	objectStoreSecretKey = "alveola-dev-secret" //nolint:gosec // учётная запись dev
)

// ObjectStoreBucket — бакет S3-совместимого хранилища, выделенный одному
// тесту (R1.2.1). Хранилище (RustFS) одно на пакет, тесты разделяются
// бакетами.
type ObjectStoreBucket struct {
	// Endpoint — host:port API S3 (HTTP).
	Endpoint string
	// Bucket — имя бакета теста (создан).
	Bucket    string
	AccessKey string
	SecretKey string
}

// Config — раздел objectstore приложения для этого хранилища.
func (b ObjectStoreBucket) Config() config.ObjectStore {
	return config.ObjectStore{Endpoint: b.Endpoint, AccessKey: b.AccessKey,
		SecretKey: config.Secret(b.SecretKey), TLS: false}
}

var objectStoreStart = sync.OnceValues(startObjectStore)

// ObjectStore выделяет тесту новый пустой бакет.
func ObjectStore(t testing.TB) ObjectStoreBucket {
	t.Helper()
	endpoint, err := objectStoreStart()
	if err != nil {
		t.Fatalf("testkit: запуск хранилища S3: %v", err)
	}
	b := ObjectStoreBucket{Endpoint: endpoint, AccessKey: objectStoreAccessKey, SecretKey: objectStoreSecretKey,
		Bucket: "t-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:24]}
	bucket, err := objectstore.Open(b.Config(), b.Bucket)
	if err != nil {
		t.Fatalf("testkit: клиент S3: %v", err)
	}
	if err := bucket.Create(t.Context()); err != nil {
		t.Fatalf("testkit: бакет %s: %v", b.Bucket, err)
	}
	return b
}

func startObjectStore() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	c, err := testcontainers.Run(ctx, RustFSImage,
		testcontainers.WithExposedPorts("9000/tcp"),
		testcontainers.WithEnv(map[string]string{
			"RUSTFS_ACCESS_KEY": objectStoreAccessKey,
			"RUSTFS_SECRET_KEY": objectStoreSecretKey,
		}),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/health").WithPort("9000/tcp")),
	)
	if c != nil {
		registerStop(func(context.Context) error { return testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		return "", fmt.Errorf("контейнер %s: %w", RustFSImage, err)
	}
	host, err := c.Host(ctx)
	if err != nil {
		return "", err
	}
	port, err := c.MappedPort(ctx, "9000/tcp")
	if err != nil {
		return "", err
	}
	endpoint := net.JoinHostPort(host, port.Port())
	// /health отвечает раньше, чем хранилище собирает кворум дисков:
	// первые запросы S3 получают «Service not ready». Готовность — ответ
	// на запрос о бакете.
	probe, err := objectstore.Open(config.ObjectStore{Endpoint: endpoint, AccessKey: objectStoreAccessKey,
		SecretKey: config.Secret(objectStoreSecretKey)}, "readiness-probe")
	if err != nil {
		return "", err
	}
	for {
		err := probe.Check(ctx)
		if err == nil || strings.Contains(err.Error(), "бакета readiness-probe нет") {
			return endpoint, nil
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("хранилище S3 не готово: %w", err)
		case <-time.After(200 * time.Millisecond):
		}
	}
}
