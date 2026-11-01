//go:build integration

package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"alveola/internal/platform/msgbus/avro"
	"alveola/internal/platform/testkit"
)

// R2.2.2: собранное приложение с шиной Kafka (bus.driver=kafka) —
// принципалы и права из манифеста кластера (deploy/staging/kafka-users.yaml),
// топики — из kafka-topics.yaml, аутентификация SCRAM-SHA-512 паролями из
// каталога, как в кластере. Запуск проходит проверку прав всех подписок
// монолита (отказ брокера — ошибка запуска), затем сквозной путь
// «показание → тревога → письмо» идёт через Kafka: показание —
// telemetry.validated.v1 (outbox ingestion, принципал telemetry-ingestion),
// тревога — alerts.events.v1 (outbox rules, принципал monitoring-rules),
// письмо — подписка notification.alerts (принципал notifications).
//
// R2.2.3: схемы регистрирует alveola migrate schemas в реестре с правилами
// кластера (FULL_TRANSITIVE), тела событий в Kafka — Avro в формате
// Confluent с заголовком schema_id; потребители получают тот же JSON.
// Тела реальных производителей (ingestion, rules) проходят схему контракта.
func TestServe_KafkaBusEndToEnd(t *testing.T) {
	a := setEnv(t)
	broker := testkit.Kafka(t)
	var topics []string
	for _, tp := range testkit.KafkaTopics(t, "deploy/staging/kafka-topics.yaml") {
		topics = append(topics, tp.Name)
	}
	broker.CreateTopics(t, 2, topics...)
	passwords := broker.ApplyUsers(t, testkit.KafkaUsers(t, "deploy/staging/kafka-users.yaml"))
	creds := t.TempDir()
	for user, pass := range passwords {
		require.NoError(t, os.WriteFile(filepath.Join(creds, user), []byte(pass), 0o600))
	}
	t.Setenv("ALVEOLA_BUS__DRIVER", "kafka")
	t.Setenv("ALVEOLA_KAFKA__BROKERS", strings.Join(broker.SASLBrokers, ","))
	t.Setenv("ALVEOLA_KAFKA__CREDENTIALS_DIR", creds)
	t.Setenv("ALVEOLA_KAFKA__SCHEMA_REGISTRY_URL", testkit.Apicurio(t).URL)

	ctx := context.Background()
	var out strings.Builder
	require.NoError(t, run(ctx, []string{"migrate", "schemas"}, &out))
	assert.Contains(t, out.String(), "schemas: alerts.events.v1-value — схема ")
	assert.Contains(t, out.String(), "schemas: telemetry.validated.v1-value — схема ")
	out.Reset()
	require.NoError(t, run(ctx, []string{"migrate", "clickhouse", "up"}, &out))
	out.Reset()
	require.NoError(t, run(ctx, []string{"tenant", "create", "--name", "Школа"}, &out))
	tenantID := field(t, out.String(), "tenant_id")
	out.Reset()
	require.NoError(t, run(ctx, []string{"device", "register", "--tenant", tenantID, "--serial", "ALV-KAFKA-1"}, &out))
	deviceID := field(t, out.String(), "device_id")

	done := startRun(t, a)
	defer func() {
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		select {
		case err := <-done:
			assert.NoError(t, err, "шина Kafka: права всех подписок и публикаторов из манифеста")
		case <-time.After(30 * time.Second):
			t.Error("приложение не остановилось")
		}
	}()
	time.Sleep(2 * time.Second)

	client := paho.NewClient(paho.ClientConfig{Conn: testkit.EMQX(t).DialDevice(t, deviceID)})
	ack, err := client.Connect(t.Context(), &paho.Connect{ClientID: deviceID, CleanStart: true, KeepAlive: 30})
	require.NoError(t, err)
	require.Equal(t, byte(0), ack.ReasonCode)
	defer func() { assert.NoError(t, client.Disconnect(&paho.Disconnect{})) }()
	token := adminWithCO2Rule(t, a, tenantID, deviceID)
	require.NotEmpty(t, token)
	resp, err := client.Publish(t.Context(), &paho.Publish{Topic: "devices/" + deviceID + "/telemetry", QoS: 1,
		Payload: []byte(`{"co2_ppm":1200,"temperature_c":22,"humidity_pct":50}`)})
	require.NoError(t, err)
	require.Equal(t, byte(0), resp.ReasonCode)

	msgs := a.mail.WaitFor(t, memberEmail(t, a, tenantID), 1, 60*time.Second)
	assert.Equal(t, "[Alveola] Предупреждение: CO₂ 1200 ppm — порог 1000 ppm", msgs[0].Subject)

	// Событие прошло через Kafka: AlertTriggered лежит в alerts.events.v1
	// с конвертом, а доставка подписке notification.alerts отмечена.
	pgConn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, pgConn.Close(context.Background())) }()
	var eventID string
	require.NoError(t, pgConn.QueryRow(t.Context(), `
		SELECT o.id::text FROM rules.outbox o JOIN rules.alerts al ON o.relation_key = al.alert_id::text
		WHERE al.device_id = $1 AND o.event_type = 'alveola.alert.v1.AlertTriggered'`, deviceID).Scan(&eventID))
	var status string
	require.NoError(t, pgConn.QueryRow(t.Context(), `
		SELECT status FROM platform.bus_deliveries WHERE consumer = 'notification.alerts' AND event_id = $1`,
		eventID).Scan(&status))
	assert.Equal(t, "PROCESSED", status)

	cl, err := kgo.NewClient(kgo.SeedBrokers(broker.Brokers...), kgo.ConsumeTopics("alerts.events.v1"),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	require.NoError(t, err)
	defer cl.Close()
	headers := map[string]string{}
	var value []byte
	pctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for headers["event_id"] != eventID && pctx.Err() == nil {
		cl.PollFetches(pctx).EachRecord(func(r *kgo.Record) {
			h := map[string]string{}
			for _, x := range r.Headers {
				h[x.Key] = string(x.Value)
			}
			if h["event_id"] == eventID {
				headers, value = h, r.Value
			}
		})
	}
	require.Equal(t, eventID, headers["event_id"], "AlertTriggered в alerts.events.v1")
	assert.Equal(t, "alveola.alert.v1.AlertTriggered", headers["event_type"])
	assert.Equal(t, tenantID, headers["tenant_id"])
	assert.Equal(t, "alveola/"+version, headers["producer"])
	id, _, framed := avro.Unframe(value)
	require.True(t, framed, "тело — Avro в формате Confluent")
	assert.Equal(t, strconv.Itoa(int(id)), headers["schema_id"], "schema_id — префикс тела")

	// Показание тоже прошло через Kafka: доставка monitoring.readings.
	var readings int
	require.NoError(t, pgConn.QueryRow(t.Context(), `
		SELECT count(*) FROM platform.bus_deliveries WHERE consumer = 'monitoring.readings' AND status = 'PROCESSED'`).
		Scan(&readings))
	assert.Positive(t, readings)
	var failed int
	require.NoError(t, pgConn.QueryRow(t.Context(), `SELECT count(*) FROM platform.failed_messages`).Scan(&failed))
	assert.Zero(t, failed, "очередь неразобранных пуста")
}
