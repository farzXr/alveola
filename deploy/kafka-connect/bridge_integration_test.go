//go:build integration

// Package kafkaconnect проверяет мост MQTT → Kafka на настоящем воркере: образ
// этого каталога, конфигурация коннекторов чарта deploy/helm/kafka-connect.
package kafkaconnect

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// connector — конфигурация коннектора из values.yaml чарта с той же подстановкой,
// что у шаблонов _helpers.tpl и connectors.yaml; hosts и топики — адреса теста.
func connector(t *testing.T, hosts, username string, topics map[string]string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile("../helm/kafka-connect/values.yaml")
	require.NoError(t, err)
	values, err := yaml.Parser().Unmarshal(raw)
	require.NoError(t, err)
	c, ok := values["connector"].(map[string]any)
	require.True(t, ok)
	streams, ok := c["streams"].([]any)
	require.True(t, ok)
	tpl, err := os.ReadFile("../helm/kafka-connect/templates/_helpers.tpl")
	require.NoError(t, err)
	define := func(name string) string {
		m := regexp.MustCompile(`(?s)define "kafka-connect\.` + name + `" -\}\}\n(.*?)\n\{\{- end -\}\}`).FindSubmatch(tpl)
		require.NotNil(t, m, name)
		return string(m[1])
	}
	var kcql []string
	for _, s := range streams {
		stream, ok := s.(map[string]any)
		require.True(t, ok)
		topic := fmt.Sprint(stream["topic"])
		require.Contains(t, topics, topic)
		kcql = append(kcql, strings.NewReplacer("{{ .topic }}", topics[topic],
			"{{ .source }}", fmt.Sprint(stream["source"])).Replace(define("kcql")))
	}
	repl := strings.NewReplacer(
		"{{ .mqtt.hosts }}", hosts,
		"{{ .mqtt.username }}", username,
		"{{ .c.qos }}", fmt.Sprint(c["qos"]),
		`{{ join ";" .kcql }}`, strings.Join(kcql, ";"),
	)
	out := map[string]string{
		"connector.class": "io.lenses.streamreactor.connect.mqtt.source.MqttSourceConnector",
		"tasks.max":       fmt.Sprint(c["tasksMax"]),
	}
	for line := range strings.SplitSeq(repl.Replace(define("connector")), "\n") {
		k, v, ok := strings.Cut(line, ": ")
		require.True(t, ok, line)
		out[k] = v
	}
	return out
}

// shareMembers — число участников группы общей подписки по данным брокера.
func shareMembers(t *testing.T, b testkit.EMQXBroker, group string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, b.DashboardURL+"/api/v5/subscriptions?share_group="+group, http.NoBody)
	require.NoError(t, err)
	req.SetBasicAuth(b.APIKey, b.APISecret)
	var body struct {
		Data []struct {
			ClientID string `json:"clientid"`
		} `json:"data"`
	}
	require.Eventually(t, func() bool {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		return resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&body) == nil && len(body.Data) > 1
	}, 30*time.Second, time.Second)
	clients := map[string]bool{}
	for _, d := range body.Data {
		clients[d.ClientID] = true
	}
	return len(clients)
}

// waitRunning ждёт задач числом tasks.max: подписка общая только с $share и не
// меньше чем двумя инструкциями KCQL, иначе коннектор создаёт одну задачу, и мост
// теряет второго участника подписки.
func waitRunning(t *testing.T, w testkit.ConnectWorker, name string, cfg map[string]string) {
	t.Helper()
	tasks, err := strconv.Atoi(cfg["tasks.max"])
	require.NoError(t, err)
	var st testkit.ConnectorStatus
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
		st, err = w.Status(t.Context(), name)
		if err == nil && st.Connector.State == "RUNNING" && allRunning(st, tasks) {
			return
		}
	}
	var logs []string
	for line := range strings.Lines(w.Logs(context.WithoutCancel(t.Context()))) {
		if strings.Contains(line, "ERROR") || strings.Contains(line, "WARN") || strings.Contains(line, "Caused by") {
			logs = append(logs, line)
		}
	}
	if len(logs) > 30 {
		logs = logs[len(logs)-30:]
	}
	t.Fatalf("коннектор %s не запущен: %v, %+v\n%s", name, err, st, strings.Join(logs, ""))
}

func allRunning(st testkit.ConnectorStatus, tasks int) bool {
	for _, task := range st.Tasks {
		if task.State != "RUNNING" {
			return false
		}
	}
	return len(st.Tasks) == tasks
}

// endOffsets — сумма смещений конца топика: то, что считает правило US-403.
func endOffsets(t *testing.T, adm *kadm.Client, topic string) int64 {
	t.Helper()
	ends, err := adm.ListEndOffsets(t.Context(), topic)
	require.NoError(t, err)
	var sum int64
	ends.Each(func(o kadm.ListedOffset) { sum += o.Offset })
	return sum
}

func readAll(t *testing.T, b testkit.KafkaBroker, topic string, n int) []*kgo.Record {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(b.Brokers...), kgo.ConsumeTopics(topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	require.NoError(t, err)
	defer cl.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var out []*kgo.Record
	for len(out) < n {
		f := cl.PollFetches(ctx)
		require.NoError(t, ctx.Err(), "прочитано %d из %d", len(out), n)
		out = append(out, f.Records()...)
	}
	return out
}

// Показания и признаки живости проходят мост без изменений: ключ — топик MQTT,
// тело — байты устройства, запись устройства в одном разделе; прирост смещения
// равен числу принятых брокером публикаций (US-403, NFR-REL-1).
func TestBridge_US403_OffsetMatchesBrokerAccepted(t *testing.T) {
	kafka := testkit.Kafka(t)
	broker := testkit.EMQX(t)
	topic, hbTopic := kafka.Topic(t, "telemetry.raw"), kafka.Topic(t, "device.heartbeat")
	kafka.CreateTopics(t, 12, topic, hbTopic)
	_, port, err := net.SplitHostPort(broker.InternalAddr)
	require.NoError(t, err)
	hosts := "tcp://host.docker.internal:" + port

	w := testkit.KafkaConnect(t, kafka, "connect-test", map[string]string{"MQTT_PASSWORD": broker.ServicePassword})
	cfg := connector(t, hosts, broker.ServiceUsername, map[string]string{"telemetry.raw.v1": topic, "device.heartbeat.v1": hbTopic})
	require.NoError(t, w.Put(t.Context(), "mqtt-bridge", cfg))
	waitRunning(t, w, "mqtt-bridge", cfg)
	assert.Equal(t, 2, shareMembers(t, broker, "connect-telemetry"), "обе задачи — участники общей подписки")

	const devices, perDevice = 3, 5
	sent := map[string][]string{}
	for range devices {
		id := uuid.New()
		c := paho.NewClient(paho.ClientConfig{Conn: broker.DialDevice(t, id.String())})
		ack, err := c.Connect(t.Context(), &paho.Connect{ClientID: id.String(), CleanStart: true, KeepAlive: 30})
		require.NoError(t, err)
		require.Equal(t, byte(0), ack.ReasonCode)
		key := "devices/" + id.String() + "/telemetry"
		for i := range perDevice {
			body, err := json.Marshal(map[string]any{"seq": i, "co2_ppm": 400 + i})
			require.NoError(t, err)
			resp, err := c.Publish(t.Context(), &paho.Publish{Topic: key, QoS: 1, Payload: body})
			require.NoError(t, err)
			require.Equal(t, byte(0), resp.ReasonCode)
			sent[key] = append(sent[key], string(body))
		}
		// QoS 1 только в тесте: подтверждение значит, что брокер принял признак
		// до отключения клиента с ограниченной частотой.
		resp, err := c.Publish(t.Context(), &paho.Publish{Topic: "devices/" + id.String() + "/heartbeat", QoS: 1, Payload: []byte(`{"uptime_sec":1}`)})
		require.NoError(t, err)
		require.Equal(t, byte(0), resp.ReasonCode)
		require.NoError(t, c.Disconnect(&paho.Disconnect{}))
	}

	const total = devices * perDevice
	adm := kafka.Admin(t)
	require.Eventually(t, func() bool { return endOffsets(t, adm, topic) >= total }, time.Minute, 200*time.Millisecond)
	assert.EqualValues(t, total, endOffsets(t, adm, topic), "прирост смещения равен принятым брокером публикациям")

	got := map[string][]string{}
	partition := map[string]int32{}
	start := time.Now()
	for _, r := range readAll(t, kafka, topic, total) {
		k := string(r.Key)
		got[k] = append(got[k], string(r.Value))
		if p, ok := partition[k]; ok {
			assert.Equal(t, p, r.Partition, "записи устройства в одном разделе")
		}
		partition[k] = r.Partition
		assert.WithinDuration(t, start, r.Timestamp, 2*time.Minute, "метка записи — момент приёма")
	}
	assert.Equal(t, sent, got, "ключ — топик MQTT, тело не изменено, порядок устройства сохранён")

	hb := readAll(t, kafka, hbTopic, devices)
	for _, r := range hb {
		assert.Regexp(t, `^devices/[0-9a-f-]{36}/heartbeat$`, string(r.Key))
		assert.JSONEq(t, `{"uptime_sec":1}`, string(r.Value))
	}
	t.Logf("прирост смещения %d при %d принятых брокером, признаков %d", endOffsets(t, adm, topic), total, len(hb))
}
