//go:build isolation

package isolation

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"

	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/testkit"
)

// Манифесты кластера Kafka (R2.2.1): права принципалов и топики.
const (
	kafkaUsersManifest  = "deploy/staging/kafka-users.yaml"
	kafkaTopicsManifest = "deploy/staging/kafka-topics.yaml"
	// Принципал моста MQTT → Kafka и его служебные топики (R2.2.5).
	kafkaConnectManifest = "deploy/staging/kafka-connect.yaml"
)

// Топики, о которых говорит шаг: показания и тревоги (06-data-contracts.md,
// раздел 3).
const (
	kafkaReadings = "telemetry.validated.v1"
	kafkaRaw      = "telemetry.raw.v1"
	kafkaAlerts   = "alerts.events.v1"
)

// Шаг 6 на R2 (10-test-strategy.md, раздел 5): «сервисные принципалы
// имеют доступ только к своим топикам и группам потребителей; попытка
// чтения топика показаний принципалом сервиса оповещений — отказ».
//
// Права берутся из того же файла, что исполняет user operator Strimzi в
// кластере (deploy/staging/kafka-users.yaml): тест заводит на брокере
// testcontainers те же учётные записи SCRAM-SHA-512 и ACL и проверяет
// отказ брокера (StandardAuthorizer, без ACL — нет доступа, как у
// authorization: simple в кластере). Правка манифеста, открывающая
// Notifications показания, роняет тест.
//
// Положительные проверки (Notifications читает тревоги, Monitoring & Rules
// читает показания) отличают отказ по ACL от неработающего стенда.
func TestStep6_KafkaNotificationsCannotReadReadings(t *testing.T) {
	t.Parallel()
	users := testkit.KafkaUsers(t, kafkaUsersManifest)
	broker := testkit.Kafka(t)
	var names []string
	for _, tp := range testkit.KafkaTopics(t, kafkaTopicsManifest) {
		names = append(names, tp.Name)
	}
	broker.CreateTopics(t, 1, names...)
	passwords := broker.ApplyUsers(t, users)

	// Сообщения в оба топика — суперпользователем (слушатель без
	// аутентификации): читать есть что, отказ не спутать с пустым топиком.
	producer := superClient(t, broker)
	for _, topic := range []string{kafkaReadings, kafkaRaw, kafkaAlerts} {
		require.NoError(t, producer.ProduceSync(t.Context(),
			&kgo.Record{Topic: topic, Key: []byte("k"), Value: []byte(`{"isolation":true}`)}).FirstErr(), topic)
	}

	notifications := func(t *testing.T, opts ...kgo.Opt) *kgo.Client {
		t.Helper()
		return broker.Client(t, "notifications", passwords["notifications"], opts...)
	}

	t.Run("notifications reading readings is denied", func(t *testing.T) {
		for _, topic := range []string{kafkaReadings, kafkaRaw} {
			cl := notifications(t, kgo.ConsumeTopics(topic), kgo.ConsumerGroup("notification.isolation"),
				kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
			recs, err := pollUntil(t, cl, kerr.TopicAuthorizationFailed)
			require.Empty(t, recs, "%s: принципал notifications получил показания", topic)
			require.ErrorIs(t, err, kerr.TopicAuthorizationFailed, topic)
		}
	})

	t.Run("notifications reading readings without group is denied", func(t *testing.T) {
		// Без группы — прямое чтение разделов: отказ тот же, обходного
		// пути через отсутствие группы нет.
		cl := notifications(t, kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{
			kafkaReadings: {0: kgo.NewOffset().AtStart()},
		}))
		recs, err := pollUntil(t, cl, kerr.TopicAuthorizationFailed)
		require.Empty(t, recs, "принципал notifications получил показания")
		require.ErrorIs(t, err, kerr.TopicAuthorizationFailed)
	})

	t.Run("notifications reading the readings dead letters is denied", func(t *testing.T) {
		// Очередь неразобранных (R2.2.4) несёт исходное тело: права на неё
		// не шире прав на сам топик.
		cl := notifications(t, kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{
			msgbus.DLQTopic(kafkaReadings): {0: kgo.NewOffset().AtStart()},
		}))
		recs, err := pollUntil(t, cl, kerr.TopicAuthorizationFailed)
		require.Empty(t, recs, "принципал notifications получил очередь показаний")
		require.ErrorIs(t, err, kerr.TopicAuthorizationFailed)
	})

	t.Run("notifications joining a foreign group is denied", func(t *testing.T) {
		// Группа Monitoring & Rules: присоединившись к ней, посторонний
		// принципал забрал бы её разделы.
		cl := notifications(t, kgo.ConsumeTopics(kafkaAlerts), kgo.ConsumerGroup("monitoring.readings"),
			kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
		recs, err := pollUntil(t, cl, kerr.GroupAuthorizationFailed)
		require.Empty(t, recs, "принципал notifications прочитал в группе monitoring.readings")
		require.ErrorIs(t, err, kerr.GroupAuthorizationFailed)
	})

	t.Run("notifications writing alerts is denied", func(t *testing.T) {
		// Без идемпотентности: идемпотентному производителю брокер
		// отказывает раньше — в идентификаторе производителя
		// (CLUSTER_AUTHORIZATION_FAILED: у Notifications нет записи ни в
		// один топик), а проверяется именно право на топик тревог.
		cl := notifications(t, kgo.DisableIdempotentWrite())
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		err := cl.ProduceSync(ctx, &kgo.Record{Topic: kafkaAlerts, Value: []byte(`{}`)}).FirstErr()
		require.ErrorIs(t, err, kerr.TopicAuthorizationFailed)
	})

	t.Run("notifications reads alerts", func(t *testing.T) {
		cl := notifications(t, kgo.ConsumeTopics(kafkaAlerts), kgo.ConsumerGroup("notification.isolation"),
			kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
		recs, err := pollUntil(t, cl, nil)
		require.NoError(t, err)
		assert.NotEmpty(t, recs)
	})

	t.Run("monitoring reads readings", func(t *testing.T) {
		cl := broker.Client(t, "monitoring-rules", passwords["monitoring-rules"], kgo.ConsumeTopics(kafkaReadings),
			kgo.ConsumerGroup("monitoring.isolation"), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
		recs, err := pollUntil(t, cl, nil)
		require.NoError(t, err)
		assert.NotEmpty(t, recs)
	})
}

// Свойство шага для всего манифеста, а не только для Notifications:
// показания читают только их потребители по 06-data-contracts.md,
// раздел 3 (Ingestion, Device Runtime, Monitoring & Rules), пишет —
// только Ingestion; права на топики — только поимённые (без шаблонов и
// префиксов) и только на существующие топики.
func TestStep6_KafkaReadingsPrincipals(t *testing.T) {
	t.Parallel()
	users := append(testkit.KafkaUsers(t, kafkaUsersManifest), testkit.KafkaUsers(t, kafkaConnectManifest)...)
	topics := map[string]bool{}
	for _, tp := range append(testkit.KafkaTopics(t, kafkaTopicsManifest), testkit.KafkaTopics(t, kafkaConnectManifest)...) {
		topics[tp.Name] = true
	}
	// dlq-replay (R2.2.4) читает очереди и возвращает записи в исходные
	// топики; остальные читатели показаний пишут только в их очереди. Мост
	// (R2.2.5) только пишет сырые показания: читателем он не назван.
	readers := map[string]bool{"telemetry-ingestion": true, "device-runtime": true, "monitoring-rules": true, "dlq-replay": true}
	writers := map[string]bool{"telemetry-ingestion": true, "dlq-replay": true, "kafka-connect": true}
	for _, u := range users {
		for _, a := range u.ACLs {
			if kind := strings.ToLower(a.Type); kind != "" && kind != "allow" {
				continue
			}
			if a.Resource.Type != "topic" {
				continue
			}
			assert.Contains(t, []string{"", "literal"}, a.Resource.PatternType,
				"%s: право на топики шаблоном %q", u.Name, a.Resource.Name)
			assert.NotEqual(t, "*", a.Resource.Name, "%s: право на все топики", u.Name)
			assert.True(t, topics[a.Resource.Name], "%s: право на топик %s, которого нет в %s", u.Name, a.Resource.Name, kafkaTopicsManifest)
			if !strings.HasPrefix(a.Resource.Name, "telemetry.") {
				continue
			}
			for _, op := range a.Operations {
				switch strings.ToLower(op) {
				case "read", "all":
					assert.True(t, readers[u.Name], "%s читает %s", u.Name, a.Resource.Name)
				case "write":
					assert.True(t, writers[u.Name] || strings.Contains(a.Resource.Name, ".dlq.") && readers[u.Name],
						"%s пишет в %s", u.Name, a.Resource.Name)
				}
			}
		}
	}
}

// superClient — клиент суперпользователя (слушатель без аутентификации).
func superClient(t *testing.T, b testkit.KafkaBroker) *kgo.Client {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(b.Brokers...))
	require.NoError(t, err)
	t.Cleanup(cl.Close)
	return cl
}

// pollUntil читает клиентом cl, пока не придут записи или ошибка want, но
// не дольше 30 с. Возвращает полученные записи и ошибку want, если она
// пришла. Записи завершают чтение и при want != nil: в проверке отказа они
// и есть провал, ждать до срока незачем. При want == nil любая ошибка
// чтения — провал.
func pollUntil(t *testing.T, cl *kgo.Client, want error) ([]*kgo.Record, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var recs []*kgo.Record
	for {
		fetches := cl.PollFetches(ctx)
		if ctx.Err() != nil {
			return recs, ctx.Err()
		}
		recs = append(recs, fetches.Records()...)
		for _, fe := range fetches.Errors() {
			if want == nil || errors.Is(fe.Err, want) {
				return recs, fe.Err
			}
		}
		if len(recs) > 0 {
			return recs, nil
		}
	}
}
