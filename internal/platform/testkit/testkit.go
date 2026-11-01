package testkit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Образы зависимостей — 00-conventions.md, раздел 3.3. Меняются вместе с
// deploy/compose/docker-compose.yml.
const (
	PostgresImage   = "postgres:17-alpine"
	ClickHouseImage = "clickhouse/clickhouse-server:25.3"
	RedisImage      = "redis:8-alpine"
	// EMQXImage — по digest (R2.0.3): тот же образ в deploy/compose и
	// deploy/staging/emqx.yaml, сверяет deploy/emqx/manifest_test.go.
	EMQXImage     = "emqx/emqx:5.8.9@sha256:35b46f7aa7a0d51f3959e4344221ac5ec7f948b03e43099286b6c40a07bb393b"
	KeycloakImage = "quay.io/keycloak/keycloak:26.3"
	MailpitImage  = "axllent/mailpit:latest"
	// RustFSImage — S3-совместимое хранилище dev и тестов (R1.2.1; тот же
	// образ — в deploy/compose и учебном восстановлении R0.10.4).
	RustFSImage = "rustfs/rustfs:1.0.1"
)

// EMQXVersion — версия брокера по решению ОВ-8 (R2.0.3): последняя сборка под
// Apache 2.0, с 5.9 кластер требует лицензии.
const EMQXVersion = "5.8.9"

// startTimeout ограничивает запуск одного контейнера вместе с загрузкой
// образа: первый прогон на чистой машине тянет образы по сети.
const startTimeout = 5 * time.Minute

// Остановщики запущенных контейнеров. Порядок остановки обратный
// порядку запуска.
var (
	stopMu   sync.Mutex
	stoppers []func(context.Context) error
)

func registerStop(f func(context.Context) error) {
	stopMu.Lock()
	defer stopMu.Unlock()
	stoppers = append(stoppers, f)
}

// Main выполняет тесты пакета и останавливает запущенные контейнеры.
// Вызывается из TestMain: os.Exit(testkit.Main(m)).
//
// Без Main контейнеры тоже будут удалены — их убирает служебный
// контейнер testcontainers (Ryuk) после завершения процесса, — но с
// задержкой, и при последовательном прогоне многих пакетов они успевают
// накопиться.
func Main(m *testing.M) int {
	code := m.Run()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := stopAll(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "testkit: остановка контейнеров: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	return code
}

func stopAll(ctx context.Context) error {
	stopMu.Lock()
	defer stopMu.Unlock()
	var errs []error
	for i := len(stoppers) - 1; i >= 0; i-- {
		if err := stoppers[i](ctx); err != nil {
			errs = append(errs, err)
		}
	}
	stoppers = nil
	return errors.Join(errs...)
}

// repoRoot находит корень репозитория (каталог с go.mod), поднимаясь от
// текущего каталога. go test запускает тест в каталоге пакета, поэтому
// путь к deploy/ не зависит от того, из какого пакета вызван testkit.
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("не найден go.mod выше текущего каталога")
		}
		dir = parent
	}
}
