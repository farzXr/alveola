package testkit

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"alveola/internal/platform/config"
)

// FlagdImage — служба признаков функциональности (13a-technology-stack.md,
// раздел 11.2; R1.8.3). Версия та же, что в deploy/compose и в чарте.
const FlagdImage = "ghcr.io/open-feature/flagd:v0.16.3"

// FlagdServer — flagd одного теста.
type FlagdServer struct {
	// OFREPURL — http://host:port протокола удалённой оценки
	// (flags.ofrep_url).
	OFREPURL string
	// path — файл признаков на хосте; каталог смонтирован в контейнер.
	path string
}

// Config — раздел flags конфигурации приложения.
func (f FlagdServer) Config() config.Flags {
	return config.Flags{OFREPURL: f.OFREPURL, Timeout: 5 * time.Second}
}

// SetFlags заменяет файл признаков работающего flagd: flagd опрашивает
// файл и применяет новые правила за секунды без перезапуска — так же,
// как правку ConfigMap в кластере. Тест, которому правило нужно сразу,
// ждёт его оценкой (require.Eventually).
func (f FlagdServer) SetFlags(t testing.TB, flags string) {
	t.Helper()
	writeFlags(t, f.path, flags)
}

// writeFlags пишет файл признаков через переименование: flagd не прочтёт
// файл, записанный наполовину.
func writeFlags(t testing.TB, path, flags string) {
	t.Helper()
	tmp := path + ".tmp"
	// #nosec G306 -- файл признаков теста читает процесс flagd другого пользователя в контейнере
	if err := os.WriteFile(tmp, []byte(flags), 0o644); err != nil {
		t.Fatalf("testkit: файл признаков: %v", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatalf("testkit: файл признаков: %v", err)
	}
}

// Flagd запускает flagd с файлом признаков flags (содержимое, а не путь)
// и останавливает его в конце теста. Контейнер — на вызов, а не на пакет:
// у каждого теста свои правила (перечень организаций), а flagd
// запускается за секунды. Каталог файла смонтирован с хоста, а не
// скопирован: копия в контейнер получает нулевое время изменения, и
// замену файла flagd не замечает (SetFlags).
func Flagd(t testing.TB, flags string) FlagdServer {
	t.Helper()
	dir := t.TempDir()
	// #nosec G302 -- каталог читает процесс flagd другого пользователя в контейнере
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatalf("testkit: каталог признаков: %v", err)
	}
	path := filepath.Join(dir, "flags.json")
	writeFlags(t, path, flags)
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	c, err := testcontainers.Run(ctx, FlagdImage,
		testcontainers.WithCmd("start", "--uri", "file:/etc/flagd/flags.json"),
		testcontainers.WithExposedPorts("8016/tcp", "8014/tcp"),
		testcontainers.WithHostConfigModifier(func(hc *container.HostConfig) {
			hc.Binds = append(hc.Binds, dir+":/etc/flagd:ro")
		}),
		// Готовность — /readyz служебного порта: flagd отвечает 200, когда
		// файл признаков прочитан.
		testcontainers.WithWaitStrategyAndDeadline(startTimeout,
			wait.ForHTTP("/readyz").WithPort("8014/tcp").WithStartupTimeout(startTimeout)),
	)
	if c != nil {
		t.Cleanup(func() {
			if err := testcontainers.TerminateContainer(c); err != nil {
				t.Logf("testkit: остановка flagd: %v", err)
			}
		})
	}
	if err != nil {
		t.Fatalf("testkit: контейнер %s: %v", FlagdImage, err)
	}
	host, err := c.Host(ctx)
	if err != nil {
		t.Fatalf("testkit: адрес flagd: %v", err)
	}
	port, err := c.MappedPort(ctx, "8016/tcp")
	if err != nil {
		t.Fatalf("testkit: порт flagd: %v", err)
	}
	return FlagdServer{OFREPURL: "http://" + net.JoinHostPort(host, port.Port()), path: path}
}

// TenantFlags — файл признаков, в котором признак flag (логический,
// выключен по умолчанию) включён организациям tenants: та же форма
// правила, что у corporate-sso в deploy/flagd/flags.json.
func TenantFlags(t testing.TB, flag string, tenants ...uuid.UUID) string {
	t.Helper()
	ids := make([]string, 0, len(tenants))
	for _, id := range tenants {
		ids = append(ids, id.String())
	}
	doc := map[string]any{
		"flags": map[string]any{
			flag: map[string]any{
				"state":          "ENABLED",
				"variants":       map[string]bool{"on": true, "off": false},
				"defaultVariant": "off",
				"targeting": map[string]any{
					"if": []any{map[string]any{"in": []any{map[string]string{"var": "tenantId"}, ids}}, "on", "off"},
				},
			},
		},
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("testkit: файл признаков: %v", err)
	}
	return string(b)
}
