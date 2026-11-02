package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
	"golang.org/x/sync/errgroup"

	"alveola/internal/platform/config"
)

const (
	// openBaoNodes — узлов raft, как у StatefulSet deploy/staging/openbao.yaml.
	openBaoNodes = 3
	// openBaoClusterTimeout — срок запуска: узел становится голосующим только
	// через 10 с стабильной работы (автопилот raft), на перегруженной машине
	// дольше.
	openBaoClusterTimeout = 5 * time.Minute
	// openBaoUnsealKey — ключ seal "static" тестового кластера: данные
	// живут в tmpfs контейнера и исчезают вместе с ним.
	openBaoUnsealKey = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f" // #nosec G101 -- ключ тестового кластера в памяти
)

// OpenBaoCluster — кластер raft из трёх контейнеров с конфигурацией сервера
// из манифеста (R2.1.4). Сервер testkit.OpenBao работает в режиме -dev: один
// узел без реплик, и чтения с реплики на нём не бывает.
//
// Имена узлов и переменные окружения — те же, что у подов StatefulSet, поэтому
// HCL манифеста, включая адреса retry_join, используется без правок.
type OpenBaoCluster struct {
	// Addrs — адреса API узлов с машины теста.
	Addrs []string
	// Leader — номер главного узла на момент запуска.
	Leader int

	token      string
	network    string
	containers []testcontainers.Container
}

// OpenBaoManifestHCL — конфигурация сервера openbao.hcl из ConfigMap
// openbao-config манифеста deploy/staging/openbao.yaml.
func OpenBaoManifestHCL(t testing.TB) string {
	t.Helper()
	for _, m := range openBaoManifest(t) {
		if m["kind"] != "ConfigMap" {
			continue
		}
		if data, ok := m["data"].(map[string]any); ok {
			if hcl, ok := data["openbao.hcl"].(string); ok {
				return hcl
			}
		}
	}
	t.Fatal("testkit: в манифесте OpenBao нет openbao.hcl")
	return ""
}

// OpenBaoManifestSnapshotScript — скрипт контейнера snapshot задания
// openbao-snapshot из манифеста.
func OpenBaoManifestSnapshotScript(t testing.TB) string {
	t.Helper()
	for _, m := range openBaoManifest(t) {
		if m["kind"] != "CronJob" {
			continue
		}
		var cj struct {
			Spec struct {
				JobTemplate struct {
					Spec struct {
						Template struct {
							Spec struct {
								InitContainers []struct {
									Name string   `json:"name"`
									Args []string `json:"args"`
								} `json:"initContainers"`
							} `json:"spec"`
						} `json:"template"`
					} `json:"spec"`
				} `json:"jobTemplate"`
			} `json:"spec"`
		}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatalf("testkit: манифест OpenBao: %v", err)
		}
		if err := json.Unmarshal(raw, &cj); err != nil {
			t.Fatalf("testkit: манифест OpenBao: %v", err)
		}
		for _, c := range cj.Spec.JobTemplate.Spec.Template.Spec.InitContainers {
			if c.Name == "snapshot" && len(c.Args) == 1 {
				return c.Args[0]
			}
		}
	}
	t.Fatal("testkit: в манифесте OpenBao нет контейнера snapshot")
	return ""
}

// openBaoManifest — документы манифеста deploy/staging/openbao.yaml.
func openBaoManifest(t testing.TB) []map[string]any {
	t.Helper()
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("testkit: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "deploy", "staging", "openbao.yaml")) // #nosec G304 -- путь внутри репозитория
	if err != nil {
		t.Fatalf("testkit: манифест OpenBao: %v", err)
	}
	var docs []map[string]any
	for doc := range strings.SplitSeq(string(raw), "\n---") {
		m, err := yaml.Parser().Unmarshal([]byte(doc))
		if err != nil {
			t.Fatalf("testkit: манифест OpenBao: %v", err)
		}
		docs = append(docs, m)
	}
	return docs
}

// NewOpenBaoCluster запускает кластер с конфигурацией сервера hcl и ждёт, пока
// все три узла не станут голосующими. Кластер свой у каждого вызова.
//
// Контейнеры останавливаются в конце теста, а не в Main: кластеров в пакете
// несколько, и общего срока остановки Main на них не хватает.
func NewOpenBaoCluster(t testing.TB, hcl string) *OpenBaoCluster {
	t.Helper()
	c, err := startOpenBaoCluster(t, hcl)
	if err != nil {
		t.Fatalf("testkit: запуск кластера OpenBao: %v", err)
	}
	return c
}

// openBaoCleanup — остановка ресурса кластера в конце теста.
func openBaoCleanup(t testing.TB, stop func(context.Context) error) {
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := stop(ctx); err != nil {
			t.Errorf("testkit: остановка кластера OpenBao: %v", err)
		}
	})
}

func startOpenBaoCluster(t testing.TB, hcl string) (*OpenBaoCluster, error) {
	ctx, cancel := context.WithTimeout(context.Background(), openBaoClusterTimeout)
	defer cancel()
	nw, err := network.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("сеть кластера: %w", err)
	}
	openBaoCleanup(t, nw.Remove)
	c := &OpenBaoCluster{
		Addrs:      make([]string, openBaoNodes),
		network:    nw.Name,
		containers: make([]testcontainers.Container, openBaoNodes),
	}
	// Как StatefulSet с Parallel: узлы присоединяются к любому отвечающему.
	var g errgroup.Group
	for i := range openBaoNodes {
		g.Go(func() error {
			name := fmt.Sprintf("openbao-%d", i)
			fqdn := name + ".openbao-internal.platform-services.svc"
			node, err := testcontainers.Run(ctx, OpenBaoImage,
				testcontainers.WithCmd("server", "-config=/openbao/config/openbao.hcl"),
				testcontainers.WithEnv(map[string]string{
					"SKIP_SETCAP":      "true",
					"BAO_ADDR":         "http://127.0.0.1:8200",
					"BAO_API_ADDR":     "http://" + fqdn + ":8200",
					"BAO_CLUSTER_ADDR": "https://" + fqdn + ":8201",
					"BAO_RAFT_NODE_ID": name,
				}),
				testcontainers.WithFiles(
					testcontainers.ContainerFile{Reader: strings.NewReader(hcl), ContainerFilePath: "/openbao/config/openbao.hcl", FileMode: 0o444},
					testcontainers.ContainerFile{Reader: strings.NewReader(openBaoUnsealKey), ContainerFilePath: "/openbao/unseal/key", FileMode: 0o444},
				),
				testcontainers.WithTmpfs(map[string]string{"/openbao/data": "rw,uid=100,gid=1000"}),
				network.WithNetwork([]string{fqdn}, nw),
				testcontainers.WithExposedPorts("8200/tcp"),
				testcontainers.WithWaitStrategyAndDeadline(openBaoClusterTimeout,
					wait.ForListeningPort("8200/tcp").WithStartupTimeout(openBaoClusterTimeout)),
			)
			if node != nil {
				//nolint:contextcheck // контекст запуска к концу теста истёк, срок остановки свой
				openBaoCleanup(t, func(ctx context.Context) error {
					return testcontainers.TerminateContainer(node, testcontainers.StopContext(ctx))
				})
			}
			if err != nil {
				return fmt.Errorf("узел %d: %w", i, err)
			}
			host, err := node.Host(ctx)
			if err != nil {
				return err
			}
			port, err := node.MappedPort(ctx, "8200/tcp")
			if err != nil {
				return err
			}
			c.Addrs[i], c.containers[i] = "http://"+net.JoinHostPort(host, port.Port()), node
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	if err := c.initialize(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// initialize инициализирует хранилище на первом узле, как install.sh, и ждёт
// трёх голосующих узлов: запись считается зафиксированной на большинстве из
// трёх, как в кластере.
func (c *OpenBaoCluster) initialize(ctx context.Context) error {
	var started struct {
		RootToken string `json:"root_token"`
	}
	err := retryOpenBao(ctx, func() error {
		return openBaoCall(ctx, c.Addrs[0], "", http.MethodPost, "sys/init",
			map[string]int{"recovery_shares": 1, "recovery_threshold": 1}, &started)
	})
	if err != nil {
		return fmt.Errorf("инициализация: %w", err)
	}
	c.token = started.RootToken
	return retryOpenBao(ctx, func() error {
		leader := -1
		for i, addr := range c.Addrs {
			var h struct {
				Sealed  bool `json:"sealed"`
				Standby bool `json:"standby"`
			}
			if err := openBaoCall(ctx, addr, "", http.MethodGet, "sys/health?standbyok=true", nil, &h); err != nil {
				return fmt.Errorf("узел %d: %w", i, err)
			}
			if h.Sealed {
				return fmt.Errorf("узел %d запечатан", i)
			}
			if !h.Standby {
				leader = i
			}
		}
		if leader < 0 {
			return errors.New("главного узла нет")
		}
		var raft struct {
			Data struct {
				Config struct {
					Servers []struct {
						Voter bool `json:"voter"`
					} `json:"servers"`
				} `json:"config"`
			} `json:"data"`
		}
		if err := openBaoCall(ctx, c.Addrs[leader], c.token, http.MethodGet, "sys/storage/raft/configuration", nil, &raft); err != nil {
			return err
		}
		voters := 0
		for _, s := range raft.Data.Config.Servers {
			if s.Voter {
				voters++
			}
		}
		if voters != openBaoNodes {
			return fmt.Errorf("голосующих узлов: %d из %d", voters, openBaoNodes)
		}
		c.Leader = leader
		return nil
	})
}

// Standbys — номера ведомых узлов.
func (c *OpenBaoCluster) Standbys() []int {
	var out []int
	for i := range c.Addrs {
		if i != c.Leader {
			out = append(out, i)
		}
	}
	return out
}

// Keys выделяет тесту хранилище kv версии 2 с токеном под политикой роли
// alveola-app (см. OpenBao) и ждёт, пока то и другое не дойдут до всех узлов.
// Addr в ответе — главный узел.
func (c *OpenBaoCluster) Keys(t testing.TB) config.OpenBao {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), openBaoClusterTimeout)
	defer cancel()
	cfg, err := openBaoKeys(ctx, c.Addrs[c.Leader], c.token)
	if err != nil {
		t.Fatalf("testkit: OpenBao: %v", err)
	}
	// Метка готовности: хранилище kv версии 2 принимает запись не сразу.
	path := cfg.KeysMount + "/data/ready"
	err = retryOpenBao(ctx, func() error {
		return openBaoCall(ctx, cfg.Addr, c.token, http.MethodPost, path, map[string]any{"data": map[string]string{"ok": "1"}}, nil)
	})
	if err != nil {
		t.Fatalf("testkit: OpenBao: %v", err)
	}
	for _, addr := range c.Addrs {
		err := retryOpenBao(ctx, func() error {
			return openBaoCall(ctx, addr, cfg.Token.Reveal(), http.MethodGet, path, nil, nil)
		})
		if err != nil {
			t.Fatalf("testkit: OpenBao %s: %v", addr, err)
		}
	}
	return cfg
}

// Isolate отрезает узел i от сети кластера: он перестаёт получать журнал raft.
// Опубликованный порт теряется вместе с сетью, поэтому читать с такого узла
// можно только изнутри контейнера: LocalGet.
func (c *OpenBaoCluster) Isolate(ctx context.Context, i int) error {
	// #nosec G204 -- имя сети и идентификатор контейнера выданы Docker этому же тесту
	cmd := exec.CommandContext(ctx, "docker", "network", "disconnect", "--force", c.network, c.containers[i].GetContainerID())
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("отключение узла %d: %w: %s", i, err, bytes.TrimSpace(out))
	}
	return nil
}

// LocalGet — GET к API узла i изнутри его контейнера. ok = false — запрос не
// дал ответа 2xx: отказ сервера, истёкший срок или перенаправление на
// недоступный узел; body тогда — сообщение wget.
func (c *OpenBaoCluster) LocalGet(ctx context.Context, i int, token, path string) (body string, ok bool, err error) {
	code, out, err := c.containers[i].Exec(ctx, []string{
		"wget", "-O", "-", "-q", "-T", "5", "--header", "X-Vault-Token: " + token,
		"http://127.0.0.1:8200/v1/" + path,
	}, tcexec.Multiplexed())
	if err != nil {
		return "", false, fmt.Errorf("узел %d: %w", i, err)
	}
	raw, err := io.ReadAll(out)
	if err != nil {
		return "", false, fmt.Errorf("узел %d: %w", i, err)
	}
	return string(raw), code == 0, nil
}

// SnapshotToken — токен с политикой роли snapshot из install.sh.
func (c *OpenBaoCluster) SnapshotToken(t testing.TB) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), openBaoClusterTimeout)
	defer cancel()
	addr := c.Addrs[c.Leader]
	err := openBaoCall(ctx, addr, c.token, http.MethodPut, "sys/policies/acl/snapshot",
		map[string]string{"policy": `path "sys/storage/raft/snapshot" { capabilities = ["read"] }`}, nil)
	if err != nil {
		t.Fatalf("testkit: OpenBao: %v", err)
	}
	var created struct {
		Auth struct {
			ClientToken string `json:"client_token"`
		} `json:"auth"`
	}
	err = openBaoCall(ctx, addr, c.token, http.MethodPost, "auth/token/create-orphan",
		map[string]any{"policies": []string{"snapshot"}, "ttl": "10m"}, &created)
	if err != nil {
		t.Fatalf("testkit: OpenBao: %v", err)
	}
	return created.Auth.ClientToken
}

// Shell выполняет скрипт в контейнере узла i, BAO_TOKEN — корневой токен:
// узлы знают друг друга по именам подов, а машина теста — нет. out — вывод
// stdout и stderr.
func (c *OpenBaoCluster) Shell(ctx context.Context, i int, script string) (code int, out string, err error) {
	code, rd, err := c.containers[i].Exec(ctx, []string{"sh", "-c", script},
		tcexec.WithEnv([]string{"BAO_TOKEN=" + c.token, "HOME=/tmp"}), tcexec.Multiplexed())
	if err != nil {
		return 0, "", fmt.Errorf("узел %d: %w", i, err)
	}
	raw, err := io.ReadAll(rd)
	if err != nil {
		return 0, "", fmt.Errorf("узел %d: %w", i, err)
	}
	return code, string(raw), nil
}

// openBaoCall — запрос к API; out — приёмник тела ответа целиком.
func openBaoCall(ctx context.Context, addr, token, method, path string, body, out any) error {
	var rd *bytes.Reader
	if body == nil {
		rd = bytes.NewReader(nil)
	} else {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, addr+"/v1/"+path, rd)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	defer res.Body.Close() //nolint:errcheck // тело прочитано
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNoContent {
		return fmt.Errorf("%s: %d", path, res.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

// retryOpenBao повторяет f раз в 200 мс, пока она не вернёт nil или не истечёт
// ctx.
func retryOpenBao(ctx context.Context, f func() error) error {
	for {
		err := f()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", ctx.Err(), err)
		case <-time.After(200 * time.Millisecond):
		}
	}
}
