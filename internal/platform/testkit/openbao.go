package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"alveola/internal/platform/config"
)

// OpenBaoImage — хранилище секретов (13a-technology-stack.md, раздел
// 11.4; R2.1.4). Версия та же, что в deploy/staging/openbao.yaml.
const OpenBaoImage = "quay.io/openbao/openbao:2.7.1"

// openBaoRootToken — токен сервера -dev: тестовый сервер не хранит ничего,
// кроме данных тестов, и живёт до конца пакета.
const openBaoRootToken = "alveola-test-root" // #nosec G101 -- токен тестового сервера -dev в памяти

var openBaoStart = sync.OnceValues(startOpenBao)

// OpenBao выделяет тесту отдельное хранилище kv версии 2 на общем
// сервере OpenBao (-dev, в памяти) и возвращает раздел openbao
// конфигурации с токеном, ограниченным той же политикой, что у роли
// alveola-app (deploy/staging/install.sh): корневой токен не видит отказов
// политики — запись поверх существующего секрета он получает как ошибку
// check-and-set, а приложение — как 403. Хранилище — на тест: тесты не
// видят ключей друг друга и выполняются параллельно.
func OpenBao(t testing.TB) config.OpenBao {
	t.Helper()
	addr, err := openBaoStart()
	if err != nil {
		t.Fatalf("testkit: запуск OpenBao: %v", err)
	}
	mount := "keys-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	policy := fmt.Sprintf(`path "%[1]s/data/*" { capabilities = ["create", "read"] }
path "%[1]s/metadata/*" { capabilities = ["list", "read", "delete"] }
`, mount)
	var created struct {
		Auth struct {
			ClientToken string `json:"client_token"`
		} `json:"auth"`
	}
	for _, step := range []struct {
		method, path string
		body, out    any
	}{
		{http.MethodPost, "sys/mounts/" + mount, map[string]any{"type": "kv", "options": map[string]string{"version": "2"}}, nil},
		{http.MethodPut, "sys/policies/acl/" + mount, map[string]string{"policy": policy}, nil},
		{http.MethodPost, "auth/token/create", map[string]any{"policies": []string{mount}}, &created},
	} {
		if err := openBaoRoot(t, addr, step.method, step.path, step.body, step.out); err != nil {
			t.Fatalf("testkit: OpenBao: %v", err)
		}
	}
	return config.OpenBao{
		Addr: addr, Token: config.Secret(created.Auth.ClientToken), KeysMount: mount,
		AuthMount: "kubernetes", JWTPath: "/nonexistent", Timeout: 5 * time.Second,
	}
}

// openBaoRoot — запрос к API с корневым токеном тестового сервера.
func openBaoRoot(t testing.TB, addr, method, path string, body, out any) error {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(t.Context(), method, addr+"/v1/"+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("X-Vault-Token", openBaoRootToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	defer res.Body.Close() //nolint:errcheck // тело прочитано
	if res.StatusCode != http.StatusNoContent && res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %d", path, res.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func startOpenBao() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	c, err := testcontainers.Run(ctx, OpenBaoImage,
		testcontainers.WithCmd("server", "-dev", "-dev-root-token-id="+openBaoRootToken,
			"-dev-listen-address=0.0.0.0:8200"),
		// Сервер -dev не просит mlock, а установка cap_ipc_lock в
		// точке входа образа требует прав, которых у контейнера теста нет.
		testcontainers.WithEnv(map[string]string{"SKIP_SETCAP": "true"}),
		testcontainers.WithExposedPorts("8200/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/v1/sys/health").WithPort("8200/tcp").
			WithStartupTimeout(startTimeout)),
	)
	if c != nil {
		registerStop(func(context.Context) error { return testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		return "", fmt.Errorf("контейнер %s: %w", OpenBaoImage, err)
	}
	host, err := c.Host(ctx)
	if err != nil {
		return "", err
	}
	port, err := c.MappedPort(ctx, "8200/tcp")
	if err != nil {
		return "", err
	}
	return "http://" + net.JoinHostPort(host, port.Port()), nil
}
