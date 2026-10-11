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

const (
	kcAdminUser     = "admin"
	kcAdminPassword = "admin"
)

// KeycloakServer — сервер Keycloak в режиме разработки, общий для всех тестов
// пакета.
type KeycloakServer struct {
	// BaseURL — http://host:port; издатель области <realm> —
	// BaseURL + "/realms/<realm>".
	BaseURL string
	// AdminUser и AdminPassword — администратор области master.
	AdminUser     string
	AdminPassword string
}

var kcStart = sync.OnceValues(startKeycloak)

// Keycloak возвращает адрес Keycloak, запуская его при первом
// обращении. Области из deploy/keycloak/*.json импортируются при старте
// так же, как в локальном окружении; пока файлов нет (они появятся в
// R0.4.1), доступна только область master.
func Keycloak(t testing.TB) KeycloakServer {
	t.Helper()
	kc, err := kcStart()
	if err != nil {
		t.Fatalf("testkit: запуск Keycloak: %v", err)
	}
	return kc
}

func startKeycloak() (KeycloakServer, error) {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	files, err := realmFiles()
	if err != nil {
		return KeycloakServer{}, err
	}

	c, err := testcontainers.Run(ctx, KeycloakImage,
		testcontainers.WithCmd("start-dev", "--import-realm"),
		testcontainers.WithExposedPorts("8080/tcp", "9000/tcp"),
		testcontainers.WithEnv(map[string]string{
			"KC_BOOTSTRAP_ADMIN_USERNAME": kcAdminUser,
			"KC_BOOTSTRAP_ADMIN_PASSWORD": kcAdminPassword,
			"KC_HEALTH_ENABLED":           "true",
		}),
		testcontainers.WithFiles(files...),
		// Готовность — /health/ready на служебном порту 9000: HTTP-порт
		// 8080 открывается до окончания импорта областей.
		testcontainers.WithWaitStrategy(
			wait.ForHTTP("/health/ready").WithPort("9000/tcp"),
		),
	)
	if c != nil {
		registerStop(func(context.Context) error { return testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		return KeycloakServer{}, fmt.Errorf("контейнер %s: %w", KeycloakImage, err)
	}
	host, err := c.Host(ctx)
	if err != nil {
		return KeycloakServer{}, err
	}
	port, err := c.MappedPort(ctx, "8080/tcp")
	if err != nil {
		return KeycloakServer{}, err
	}
	return KeycloakServer{
		BaseURL:       "http://" + net.JoinHostPort(host, port.Port()),
		AdminUser:     kcAdminUser,
		AdminPassword: kcAdminPassword,
	}, nil
}

// realmFiles — файлы deploy/keycloak/*.json для копирования в каталог
// импорта контейнера.
func realmFiles() ([]testcontainers.ContainerFile, error) {
	root, err := repoRoot()
	if err != nil {
		return nil, err
	}
	paths, err := filepath.Glob(filepath.Join(root, "deploy", "keycloak", "*.json"))
	if err != nil {
		return nil, err
	}
	files := make([]testcontainers.ContainerFile, 0, len(paths))
	for _, p := range paths {
		files = append(files, testcontainers.ContainerFile{
			HostFilePath:      p,
			ContainerFilePath: "/opt/keycloak/data/import/" + filepath.Base(p),
			FileMode:          0o644,
		})
	}
	return files, nil
}
