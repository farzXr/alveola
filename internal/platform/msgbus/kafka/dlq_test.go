package kafka

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/avro"
	"alveola/internal/platform/testkit"
)

// Конверт очереди кодируется схемой каждой очереди без потерь: произвольные
// байты ключа, тела и заголовков, пустой ключ, класс отказа по умолчанию.
func TestEnvelope_AvroRoundTrip(t *testing.T) {
	t.Parallel()
	catalog, err := avro.Embedded()
	require.NoError(t, err)
	at := time.UnixMilli(1793491200123)
	cases := []msgbus.DeadLetter{
		{
			OriginalTopic: "telemetry.raw.v1", OriginalPartition: 3, OriginalOffset: 1 << 40,
			OriginalKey: []byte{0xff, 0x00}, OriginalPayload: []byte{0xfe, 0x7b},
			OriginalHeaders: map[string]string{"event_id": "e", "traceparent": "t"},
			FailureClass:    msgbus.FailureSchemaInvalid, FailureMessage: "тело", Replayable: true,
			ConsumerGroup: "telemetry.ingestion", RetryCount: 4,
		},
		{OriginalTopic: "alerts.events.v1", ConsumerGroup: "notification.alerts"},
	}
	var queues int
	for _, topic := range catalog.Topics() {
		if !strings.Contains(topic, ".dlq.") {
			continue
		}
		queues++
		schema, ok := catalog.Schema(topic)
		require.True(t, ok)
		for _, c := range cases {
			want := newEnvelope(c, at)
			text, err := json.Marshal(want)
			require.NoError(t, err)
			data, err := schema.Encode(text)
			require.NoError(t, err, topic)
			back, err := avro.Decode(schema, schema, data)
			require.NoError(t, err, topic)
			var got envelope
			require.NoError(t, json.Unmarshal(back, &got))
			assert.Equal(t, want, got, topic)
		}
	}
	assert.Equal(t, 16, queues)
}

func TestNewEnvelope_Normalizes(t *testing.T) {
	t.Parallel()
	env := newEnvelope(msgbus.DeadLetter{FailureMessage: strings.Repeat("я", 5000)}, time.UnixMilli(5))
	assert.Equal(t, string(msgbus.FailureUnknown), env.FailureClass, "класс обязателен в схеме")
	assert.Equal(t, []byte{}, env.OriginalPayload, "тело не null: в схеме bytes")
	assert.Equal(t, msgbus.TrimFailureMessage(strings.Repeat("я", 5000)), env.FailureMessage)
	assert.Equal(t, int64(5), env.FailedAt)
}

// Переигранная запись — исходные ключ, тело и заголовки, плюс потребитель и
// счётчик: заголовки прошлого переигрывания заменяются, а не копятся.
func TestReplayedRecord(t *testing.T) {
	t.Parallel()
	rec := replayedRecord(envelope{
		OriginalTopic: "telemetry.validated.v1", OriginalKey: []byte("k"), OriginalPayload: []byte("v"),
		OriginalHeaders: map[string][]byte{
			"event_id": []byte("e"), headerReplayConsumer: []byte("старый"), headerRetryCount: []byte("9"),
		},
		ConsumerGroup: "monitoring.readings", RetryCount: 2,
	})
	assert.Equal(t, "telemetry.validated.v1", rec.Topic)
	assert.Equal(t, []byte("k"), rec.Key)
	assert.Equal(t, []byte("v"), rec.Value)
	assert.Equal(t, "e", header(rec, "event_id"))
	assert.Equal(t, "monitoring.readings", header(rec, headerReplayConsumer))
	assert.Equal(t, "3", header(rec, headerRetryCount))
	assert.Len(t, rec.Headers, 3)
}

func TestPriorRetries(t *testing.T) {
	t.Parallel()
	with := func(v string) *kgo.Record {
		return &kgo.Record{Headers: []kgo.RecordHeader{{Key: headerRetryCount, Value: []byte(v)}}}
	}
	assert.Zero(t, priorRetries(&kgo.Record{}))
	assert.Zero(t, priorRetries(with("x")))
	assert.Zero(t, priorRetries(with("-1")))
	assert.Equal(t, 7, priorRetries(with("7")))
}

func TestReplay_Rejects(t *testing.T) {
	t.Parallel()
	from, to := time.Now(), time.Now().Add(time.Hour)
	for name, o := range map[string]ReplayOptions{
		"нет топика":           {From: from, To: to},
		"у топика нет очереди": {Topic: "device.heartbeat.v1", From: from, To: to},
		"нет окна":             {Topic: "alerts.events.v1"},
		"окно наоборот":        {Topic: "alerts.events.v1", From: to, To: from},
	} {
		_, err := Replay(t.Context(), o)
		assert.Error(t, err, name)
	}
}

// Манифесты кластера и контракт согласованы: у каждого топика, кроме
// device.heartbeat.v1, есть очередь со сроком 14 суток и схемой; читатель
// топика пишет в его очередь (иначе отказ остановит шину при первой
// неразобранной записи), а читает очереди только dlq-replay.
func TestDeadLetterManifests(t *testing.T) {
	t.Parallel()
	catalog, err := avro.Embedded()
	require.NoError(t, err)
	topics := map[string]testkit.KafkaTopic{}
	for _, tp := range testkit.KafkaTopics(t, "deploy/staging/kafka-topics.yaml") {
		topics[tp.Name] = tp
	}
	var sources []string
	for name, tp := range topics {
		if strings.Contains(name, ".dlq.") {
			assert.EqualValues(t, 1209600000, tp.Config["retention.ms"], "%s: 14 суток", name)
			assert.EqualValues(t, 2, tp.Config["min.insync.replicas"], name)
			assert.Equal(t, int16(3), tp.Replicas, name)
			continue
		}
		if msgbus.NoDLQ(name) {
			assert.NotContains(t, topics, msgbus.DLQTopic(name))
			continue
		}
		sources = append(sources, name)
		assert.Contains(t, topics, msgbus.DLQTopic(name))
		_, ok := catalog.Schema(msgbus.DLQTopic(name))
		assert.True(t, ok, "у очереди %s нет схемы", msgbus.DLQTopic(name))
	}
	assert.Len(t, sources, 16)

	type rights struct{ read, write map[string]bool }
	principals := map[string]rights{}
	for _, u := range testkit.KafkaUsers(t, "deploy/staging/kafka-users.yaml") {
		r := rights{read: map[string]bool{}, write: map[string]bool{}}
		for _, a := range u.ACLs {
			if a.Resource.Type != "topic" {
				continue
			}
			for _, op := range a.Operations {
				switch op {
				case "Read":
					r.read[a.Resource.Name] = true
				case "Write":
					r.write[a.Resource.Name] = true
				}
			}
		}
		principals[u.Name] = r
	}
	replay, ok := principals[ReplayPrincipal]
	require.True(t, ok)
	for _, name := range sources {
		assert.True(t, replay.read[msgbus.DLQTopic(name)], name)
		assert.True(t, replay.write[name], name)
	}
	for name, r := range principals {
		if name == ReplayPrincipal {
			continue
		}
		for topic := range r.read {
			assert.NotContains(t, topic, ".dlq.", "%s читает очередь", name)
			if !msgbus.NoDLQ(topic) {
				assert.True(t, r.write[msgbus.DLQTopic(topic)], "%s читает %s, но не пишет в очередь", name, topic)
			}
		}
	}
}
