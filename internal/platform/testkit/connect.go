package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// connectStart — срок запуска воркера: первый запуск собирает образ из
// deploy/kafka-connect (архив плагина 100 МБ).
const connectStart = 10 * time.Minute

// ConnectWorker — воркер Kafka Connect из образа deploy/kafka-connect на брокере
// теста (R2.2.5). Брокеры в разных контейнерах, поэтому воркер ходит к ним
// через порты машины.
type ConnectWorker struct {
	// URL — REST API воркера.
	URL string

	c testcontainers.Container
}

// Logs — журнал воркера: причина отказа коннектора.
func (w ConnectWorker) Logs(ctx context.Context) string {
	r, err := w.c.Logs(ctx)
	if err != nil {
		return err.Error()
	}
	defer r.Close() //nolint:errcheck // чтение журнала
	raw, err := io.ReadAll(r)
	if err != nil {
		return err.Error()
	}
	return string(raw)
}

// KafkaConnect запускает воркер с топиками конфигурации на брокере b; env —
// окружение (пароль MQTT, на который ссылается коннектор). Контейнер свой у
// каждого вызова, имя группы — group: топики тоже свои.
func KafkaConnect(t testing.TB, b KafkaBroker, group string, env map[string]string) ConnectWorker {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), connectStart)
	defer cancel()
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("testkit: %v", err)
	}
	topics := []string{group + ".configs", group + ".offsets", group + ".status"}
	b.CreateCompactedTopics(t, topics...)
	props := strings.Join([]string{
		"bootstrap.servers=" + strings.Join(b.ContainerBrokers, ","),
		"group.id=" + group,
		"config.storage.topic=" + topics[0],
		"offset.storage.topic=" + topics[1],
		"status.storage.topic=" + topics[2],
		"config.storage.replication.factor=1",
		"offset.storage.replication.factor=1",
		"status.storage.replication.factor=1",
		// Значения те же, что у чарта deploy/helm/kafka-connect.
		"key.converter=org.apache.kafka.connect.storage.StringConverter",
		"value.converter=org.apache.kafka.connect.converters.ByteArrayConverter",
		"plugin.path=/opt/kafka/plugins",
		"config.providers=env",
		"config.providers.env.class=org.apache.kafka.common.config.provider.EnvVarConfigProvider",
	}, "\n")
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Started: true,
		ContainerRequest: testcontainers.ContainerRequest{
			FromDockerfile: testcontainers.FromDockerfile{
				Context: filepath.Join(root, "deploy", "kafka-connect"), Repo: "alveola-test-kafka-connect", Tag: "local", KeepImage: true,
			},
			Entrypoint:   []string{"sh", "-c", `printf '%s' "$WORKER_PROPERTIES" > /tmp/worker.properties; exec /opt/kafka/bin/connect-distributed.sh /tmp/worker.properties`},
			Env:          withEnv(env, "WORKER_PROPERTIES", props, "KAFKA_HEAP_OPTS", "-Xms256m -Xmx512m"),
			ExposedPorts: []string{"8083/tcp"},
			HostConfigModifier: func(hc *container.HostConfig) {
				hc.ExtraHosts = append(hc.ExtraHosts, "host.docker.internal:host-gateway")
			},
			WaitingFor: wait.ForHTTP("/connector-plugins").WithPort("8083/tcp").WithStartupTimeout(connectStart),
		},
	})
	if c != nil {
		registerStop(func(context.Context) error { return testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		t.Fatalf("testkit: запуск Kafka Connect: %v", err)
	}
	addr, err := mappedAddr(ctx, c, "8083/tcp")
	if err != nil {
		t.Fatalf("testkit: адрес Kafka Connect: %v", err)
	}
	return ConnectWorker{URL: "http://" + addr, c: c}
}

func withEnv(env map[string]string, kv ...string) map[string]string {
	out := make(map[string]string, len(env)+len(kv)/2)
	for k, v := range env {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

// Put создаёт или обновляет коннектор.
func (w ConnectWorker) Put(ctx context.Context, name string, config map[string]string) error {
	body, err := json.Marshal(config)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, w.URL+"/connectors/"+name+"/config", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // только код ответа
	if resp.StatusCode >= http.StatusMultipleChoices {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&e) //nolint:errcheck // причина — необязательная часть ошибки
		return fmt.Errorf("PUT коннектора %s: %s: %s", name, resp.Status, e.Message)
	}
	return nil
}

// ConnectorStatus — состояние коннектора и задач по REST API воркера.
type ConnectorStatus struct {
	Connector struct {
		State string `json:"state"`
	} `json:"connector"`
	Tasks []struct {
		State string `json:"state"`
		Trace string `json:"trace"`
	} `json:"tasks"`
}

// Status возвращает состояние коннектора.
func (w ConnectWorker) Status(ctx context.Context, name string) (ConnectorStatus, error) {
	var st ConnectorStatus
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.URL+"/connectors/"+name+"/status", http.NoBody)
	if err != nil {
		return st, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return st, err
	}
	defer resp.Body.Close() //nolint:errcheck // чтение ответа
	if resp.StatusCode != http.StatusOK {
		return st, fmt.Errorf("состояние коннектора %s: %s", name, resp.Status)
	}
	return st, json.NewDecoder(resp.Body).Decode(&st)
}
