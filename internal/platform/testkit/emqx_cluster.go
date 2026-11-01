package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"golang.org/x/sync/errgroup"
)

// EMQXNodesEnv — переменная окружения: сколько узлов у брокера testkit.EMQX.
// Значение больше единицы прогоняет все тесты брокера на кластере: тесты
// подключаются к первому узлу (R2.3.1, make test-emqx-cluster).
const EMQXNodesEnv = "ALVEOLA_TEST_EMQX_NODES"

// emqxClusterTimeout — срок запуска кластера: на перегруженной машине три
// узла с присоединением шли больше трёх минут (R2.3.1).
const emqxClusterTimeout = 10 * time.Minute

// EMQXCluster — кластер брокера из нескольких контейнеров с конфигурацией
// deploy/emqx (R2.3.1). Обнаружение — статический список узлов: в Kubernetes
// узлы находят друг друга через DNS (deploy/staging/emqx.yaml), здесь DNS-имя
// с записями SRV взять неоткуда, а проверяется работа кластера, а не поиск.
type EMQXCluster struct {
	// Nodes — узлы; адреса у каждого свои.
	Nodes []EMQXBroker

	containers []testcontainers.Container
}

// Stop останавливает узел i, как при отказе: без штатного завершения.
func (c EMQXCluster) Stop(ctx context.Context, i int) error {
	timeout := time.Duration(0)
	if err := c.containers[i].Stop(ctx, &timeout); err != nil {
		return fmt.Errorf("остановка узла %d: %w", i, err)
	}
	return nil
}

// NewEMQXCluster запускает кластер из n узлов и ждёт, пока все они не
// войдут в него. Кластер свой у каждого вызова.
func NewEMQXCluster(t testing.TB, n int) EMQXCluster {
	t.Helper()
	c, err := startEMQXCluster(n)
	if err != nil {
		t.Fatalf("testkit: запуск кластера EMQX: %v", err)
	}
	return c
}

func startEMQXCluster(n int) (EMQXCluster, error) {
	ctx, cancel := context.WithTimeout(context.Background(), emqxClusterTimeout)
	defer cancel()
	nw, err := network.New(ctx)
	if err != nil {
		return EMQXCluster{}, fmt.Errorf("сеть кластера: %w", err)
	}
	registerStop(nw.Remove)
	name := func(i int) string { return fmt.Sprintf("emqx%d.alveola.test", i) }
	seeds := make([]string, n)
	for i := range seeds {
		seeds[i] = "emqx@" + name(i)
	}
	shared, err := newEMQXShared()
	if err != nil {
		return EMQXCluster{}, err
	}
	cluster := EMQXCluster{Nodes: make([]EMQXBroker, n), containers: make([]testcontainers.Container, n)}
	// Узлы запускаются одновременно, как StatefulSet с Parallel: узел становится
	// готовым, войдя в кластер, а для этого соседи должны быть запущены.
	var g errgroup.Group
	for i := range n {
		g.Go(func() error {
			b, c, err := runEMQX(ctx, shared, map[string]string{
				"EMQX_NODE__NAME":                  seeds[i],
				"EMQX_CLUSTER__DISCOVERY_STRATEGY": "static",
				"EMQX_CLUSTER__STATIC__SEEDS":      "[" + strings.Join(seeds, ",") + "]",
			}, network.WithNetwork([]string{name(i)}, nw))
			if err != nil {
				return fmt.Errorf("узел %d: %w", i, err)
			}
			cluster.Nodes[i], cluster.containers[i] = b, c
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return EMQXCluster{}, err
	}
	for _, b := range cluster.Nodes {
		if err := waitEMQXNodes(ctx, b, n); err != nil {
			return EMQXCluster{}, err
		}
		if err := waitEMQXService(ctx, b); err != nil {
			return EMQXCluster{}, err
		}
	}
	return cluster, nil
}

// EMQXNode — узел кластера по данным HTTP API брокера.
type EMQXNode struct {
	Node       string `json:"node"`
	NodeStatus string `json:"node_status"`
	Version    string `json:"version"`
}

// Nodes — состояние узлов кластера глазами узла b.
func (b EMQXBroker) Nodes(ctx context.Context) ([]EMQXNode, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.DashboardURL+"/api/v5/nodes", http.NoBody)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(b.APIKey, b.APISecret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // чтение ответа
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET /api/v5/nodes: %s", resp.Status)
	}
	var nodes []EMQXNode
	return nodes, json.NewDecoder(resp.Body).Decode(&nodes)
}

// waitEMQXNodes ждёт, пока узел b не увидит n работающих узлов.
func waitEMQXNodes(ctx context.Context, b EMQXBroker, n int) error {
	var last error
	for ctx.Err() == nil {
		nodes, err := b.Nodes(ctx)
		running := 0
		for _, node := range nodes {
			if node.NodeStatus == "running" {
				running++
			}
		}
		if err == nil && running == n {
			return nil
		}
		last = errors.Join(err, fmt.Errorf("работает узлов: %d из %d", running, n))
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("кластер не собрался: %w", last)
}

// emqxNodes — число узлов брокера testkit.EMQX.
func emqxNodes() int {
	if n, err := strconv.Atoi(os.Getenv(EMQXNodesEnv)); err == nil && n > 1 {
		return n
	}
	return 1
}
