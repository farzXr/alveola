//go:build isolation

package isolation

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/testkit"
)

// Шаг 6 на R0 (10-test-strategy.md, раздел 5): шины с учётными данными
// сервисов нет — события идут внутрипроцессной шиной через исходящие
// таблицы модулей и очередь river (R0.2.9). Свойство шага —
// «сервисные принципалы имеют доступ только к своим топикам и группам
// потребителей» — на R0 выражается так:
//
//   - принципал шины — подписка (имя потребителя, аналог группы
//     потребителей Kafka): потребитель получает события только своего
//     топика и не получает событий чужого;
//   - идентификатор организации появляется в событии только из
//     транзакции производителя: запись исходящей таблицы проходит
//     политику WITH CHECK общей политики, и модуль в транзакции
//     организации A не может опубликовать событие от имени
//     организации B, — потребитель обрабатывает событие в контексте той
//     организации, которая его произвела.
//
// Попытка чтения топика показаний принципалом сервиса оповещений
// (формулировка шага для Kafka) — step6_kafka_test.go (R2.2.1): права
// принципалов Kafka из манифеста kafka-users.yaml на брокере
// testcontainers. Этот тест остаётся для внутрипроцессной шины
// (bus.driver: inproc — dev и тесты модулей).
func TestStep6_BusDeliversOnlySubscribedTopicsWithProducerTenant(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 8)
	mp := sdkmetric.NewMeterProvider()
	cipher, err := crypto.New(testkit.TestMasterKey)
	require.NoError(t, err)
	dlq, err := msgbus.NewFailedMessages(e.pool, cipher, clock.System{}, mp)
	require.NoError(t, err)
	bus, err := inproc.New(e.pool, clock.System{}, inproc.Options{DeadLetters: dlq, MeterProvider: mp,
		FetchPollInterval: 100 * time.Millisecond, Outbox: outbox.PublisherOptions{Interval: 50 * time.Millisecond}})
	require.NoError(t, err)

	const topicAlerts, topicReadings = "isolation.alerts.v1", "isolation.readings.v1"
	var mu sync.Mutex
	got := map[string][]msgbus.Event{}
	subscribe := func(topic, consumer string) {
		require.NoError(t, bus.Subscribe(msgbus.Subscription{Topic: topic, Consumer: consumer,
			Handler: func(_ context.Context, ev msgbus.Event) error {
				mu.Lock()
				defer mu.Unlock()
				got[consumer] = append(got[consumer], ev)
				return nil
			}}))
	}
	subscribe(topicAlerts, "notification.isolation")
	subscribe(topicReadings, "monitoring.isolation")
	pub, err := bus.Publisher(outbox.Table("testkit"))
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- bus.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})

	publish := func(tenant uuid.UUID, topic string) uuid.UUID {
		id := uuid.Must(uuid.NewV7())
		require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
			return pub.Publish(t.Context(), tx, msgbus.Event{ID: id, Topic: topic, Type: "alveola.isolation.v1.Probe",
				TenantID: tenant, Key: tenant.String(), Payload: json.RawMessage(`{}`)})
		}))
		return id
	}
	sent := map[uuid.UUID]struct {
		tenant uuid.UUID
		topic  string
	}{}
	for _, tenant := range []uuid.UUID{e.tenants.A.ID, e.tenants.B.ID} {
		for _, topic := range []string{topicAlerts, topicReadings} {
			sent[publish(tenant, topic)] = struct {
				tenant uuid.UUID
				topic  string
			}{tenant, topic}
		}
	}

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(got["notification.isolation"])+len(got["monitoring.isolation"]) == len(sent)
	}, 30*time.Second, 100*time.Millisecond, "все события доставлены")
	time.Sleep(500 * time.Millisecond) // лишняя доставка успела бы прийти
	mu.Lock()
	defer mu.Unlock()
	for consumer, topic := range map[string]string{"notification.isolation": topicAlerts, "monitoring.isolation": topicReadings} {
		assert.Len(t, got[consumer], 2, "%s: по событию каждой организации", consumer)
		for _, ev := range got[consumer] {
			assert.Equal(t, topic, ev.Topic, "ИЗОЛЯЦИЯ НАРУШЕНА: %s получил событие чужого топика", consumer)
			assert.Equal(t, sent[ev.ID].tenant, ev.TenantID, "%s: организация события — организация производителя", consumer)
		}
	}

	// Событие от имени чужой организации из транзакции организации A
	// отвергается политикой исходящей таблицы (WITH CHECK).
	err = e.pool.InTenantTx(t.Context(), e.tenants.A.ID, func(tx pgx.Tx) error {
		return pub.Publish(t.Context(), tx, msgbus.Event{Topic: topicAlerts, Type: "alveola.isolation.v1.Probe",
			TenantID: e.tenants.B.ID, Key: e.tenants.B.ID.String(), Payload: json.RawMessage(`{}`)})
	})
	require.Error(t, err, "ИЗОЛЯЦИЯ НАРУШЕНА: модуль в транзакции tenant-A опубликовал событие от имени tenant-B")
	assert.Equal(t, "42501", pgCode(err), "отказ политики RLS: %v", err)
}
