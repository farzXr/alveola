package testkit

import (
	"context"
	"fmt"
	"io/fs"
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

// Области и клиенты Keycloak — те же имена, что в deploy/keycloak и в
// dev (.env.example), R0.4.1.
const (
	// KeycloakClientRealm — управляемая область пользователей организаций.
	KeycloakClientRealm = "alveola"
	// KeycloakPlatformRealm — область сотрудников платформы.
	KeycloakPlatformRealm = "alveola-platform"
	// KeycloakBFFClient — конфиденциальный клиент BFF (oidc.client_id).
	KeycloakBFFClient = "alveola-bff"
	// KeycloakSupportClient — клиент консоли поддержки
	// (oidc.platform_client_id).
	KeycloakSupportClient = "alveola-support"
	// KeycloakAdminClient — сервисная учётная запись административного API
	// (keycloak_admin.client_id).
	KeycloakAdminClient = "alveola-admin"
)

// Секреты клиентов тестового Keycloak. Отличаются от значений dev по
// умолчанию в deploy/keycloak/*.json намеренно: тест, прошедший с ними,
// подтверждает, что секреты берутся из переменных окружения при импорте,
// а не из файла.
const (
	kcBFFSecret     = "testkit-bff-secret"     // #nosec G101 -- секрет клиента тестового контейнера
	kcSupportSecret = "testkit-support-secret" // #nosec G101 -- то же
	kcAdminSecret   = "testkit-admin-secret"   // #nosec G101 -- то же
)

// KeycloakServer — сервер Keycloak в режиме разработки, общий для всех тестов
// пакета, с областями из deploy/keycloak (R0.4.1).
type KeycloakServer struct {
	// BaseURL — http://host:port; издатель области <realm> —
	// BaseURL + "/realms/<realm>".
	BaseURL string
	// AdminUser и AdminPassword — администратор области master.
	AdminUser     string
	AdminPassword string
	// BFFClientSecret, SupportClientSecret, AdminClientSecret — секреты
	// клиентов alveola-bff, alveola-support и alveola-admin.
	BFFClientSecret     string
	SupportClientSecret string
	AdminClientSecret   string
	// Mailpit — SMTP-заглушка, в которую Keycloak отправляет письма
	// областей (подтверждение адреса, восстановление доступа).
	Mailpit MailpitServer
}

// Issuer — издатель области realm.
func (kc KeycloakServer) Issuer(realm string) string { return kc.BaseURL + "/realms/" + realm }

var kcStart = sync.OnceValues(startKeycloak)

// Keycloak возвращает адрес Keycloak, запуская его при первом
// обращении. Области из deploy/keycloak/*.json импортируются при старте
// так же, как в локальном окружении; письма областей уходят в Mailpit
// (запускается вместе с Keycloak).
func Keycloak(t testing.TB) KeycloakServer {
	t.Helper()
	kc, err := kcStart()
	if err != nil {
		t.Fatalf("testkit: запуск Keycloak: %v", err)
	}
	return kc
}

func startKeycloak() (KeycloakServer, error) {
	// SMTP областей — Mailpit этого же процесса тестов: по адресу в сети
	// Docker, потому что порт на хосте из контейнера недоступен.
	mp, err := mailpitStart()
	if err != nil {
		return KeycloakServer{}, fmt.Errorf("Mailpit для Keycloak: %w", err)
	}
	smtpHost, smtpPort, err := net.SplitHostPort(mp.InternalSMTPAddr)
	if err != nil {
		return KeycloakServer{}, err
	}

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
			// Подстановки ${...} файлов областей (deploy/keycloak/README.md).
			"KC_SMTP_HOST":             smtpHost,
			"KC_SMTP_PORT":             smtpPort,
			"KC_SMTP_FROM":             "noreply@alveola.test",
			"KC_BFF_CLIENT_SECRET":     kcBFFSecret,
			"KC_SUPPORT_CLIENT_SECRET": kcSupportSecret,
			"KC_ADMIN_CLIENT_SECRET":   kcAdminSecret,
		}),
		testcontainers.WithFiles(files...),
		// Готовность — /health/ready на служебном порту 9000: HTTP-порт
		// 8080 открывается до окончания импорта областей. Срок ожидания —
		// общий срок запуска, а не умолчание WithWaitStrategy (60 с на всю
		// группу стратегий, перекрывает срок отдельной стратегии): Keycloak
		// запускается десятки секунд, а при параллельном прогоне пакетов
		// (make test-integration), каждый со своим контейнером, — дольше
		// минуты.
		testcontainers.WithWaitStrategyAndDeadline(startTimeout,
			wait.ForHTTP("/health/ready").WithPort("9000/tcp").WithStartupTimeout(startTimeout),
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
		BaseURL:             "http://" + net.JoinHostPort(host, port.Port()),
		AdminUser:           kcAdminUser,
		AdminPassword:       kcAdminPassword,
		BFFClientSecret:     kcBFFSecret,
		SupportClientSecret: kcSupportSecret,
		AdminClientSecret:   kcAdminSecret,
		Mailpit:             mp,
	}, nil
}

// realmFiles — файлы deploy/keycloak/*.json для копирования в каталог
// импорта контейнера и тема входа deploy/keycloak/themes (R1.8.6) — в
// каталог тем, как в dev и staging.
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
	themes := filepath.Join(root, "deploy", "keycloak", "themes")
	err = filepath.WalkDir(themes, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(themes, p)
		if err != nil {
			return err
		}
		files = append(files, testcontainers.ContainerFile{
			HostFilePath:      p,
			ContainerFilePath: "/opt/keycloak/themes/" + filepath.ToSlash(rel),
			FileMode:          0o644,
		})
		return nil
	})
	return files, err
}
