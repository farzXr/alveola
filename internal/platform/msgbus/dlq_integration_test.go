//go:build integration

package msgbus

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

type dlqEnv struct {
	store  *FailedMessages
	cipher *crypto.Cipher
	admin  *pgx.Conn
}

func newDLQEnv(t *testing.T, clk clock.Clock) *dlqEnv {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 2})
	require.NoError(t, err)
	t.Cleanup(closePool)
	cipher, err := crypto.New(bytes.Repeat([]byte{3}, crypto.KeySize))
	require.NoError(t, err)
	store, err := NewFailedMessages(pool, cipher, clk, sdkmetric.NewMeterProvider())
	require.NoError(t, err)
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	return &dlqEnv{store: store, cipher: cipher, admin: admin}
}

// TC-NFR-REL2-01 (10-test-strategy.md, раздел 3): намеренно невалидное
// сообщение telemetry.raw попадает в очередь неразобранных и не
// теряется. На R0–R1 очередь — таблица platform.failed_messages; на R2
// тот же тест-кейс проверяет топик telemetry.raw.dlq.v1.
//
// Сообщение неизвестного устройства: организация не определена
// (tenant_id IS NULL, TC-FR13-05), тело сохранено целиком — в
// зашифрованном виде — и расшифровывается в исходные байты.
func TestDLQ_TC_NFR_REL2_01(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	e := newDLQEnv(t, clock.NewFake(at))

	raw := []byte(`{"device_id":"AQ-000123","pm25":`) // обрезанное сообщение прошивки
	d := DeadLetter{
		OriginalTopic:     "telemetry.raw.v1",
		OriginalPartition: 0,
		OriginalOffset:    42,
		OriginalKey:       []byte("AQ-000123"),
		OriginalPayload:   raw,
		OriginalHeaders:   map[string]string{"event_id": uuid.Must(uuid.NewV7()).String(), "event_type": "alveola.telemetry.v1.TelemetryRaw"},
		FailureClass:      FailureSchemaInvalid,
		FailureMessage:    "тело не разбирается",
		Replayable:        FailureSchemaInvalid.Replayable(),
		ConsumerGroup:     "telemetry.ingestion",
	}
	require.NoError(t, e.store.Put(t.Context(), d))

	var (
		id                    uuid.UUID
		tenant                *uuid.UUID
		topic, class, msg, cg string
		partition             int32
		offset                int64
		key, payload          []byte
		headers               map[string]string
		replayable            bool
		failedAt              time.Time
		retries               int
	)
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT id, tenant_id, original_topic, original_partition, original_offset, original_key,
		       original_payload, original_headers, failure_class, failure_message, replayable,
		       consumer_group, failed_at, retry_count
		FROM platform.failed_messages`).Scan(&id, &tenant, &topic, &partition, &offset, &key,
		&payload, &headers, &class, &msg, &replayable, &cg, &failedAt, &retries))

	assert.Nil(t, tenant, "организация не определена — tenant_id IS NULL")
	assert.Equal(t, "telemetry.raw.v1", topic)
	assert.Equal(t, int32(0), partition)
	assert.Equal(t, int64(42), offset)
	assert.Equal(t, []byte("AQ-000123"), key)
	assert.Equal(t, d.OriginalHeaders, headers, "конверт сохранён целиком")
	assert.Equal(t, "SCHEMA_INVALID", class)
	assert.False(t, replayable)
	assert.Equal(t, "telemetry.ingestion", cg)
	assert.True(t, failedAt.Equal(at))
	assert.Zero(t, retries)

	assert.False(t, bytes.Contains(payload, []byte("AQ-000123")), "тело хранится зашифрованным (И-7)")
	plain, err := e.cipher.Open(payload, id[:])
	require.NoError(t, err)
	assert.Equal(t, raw, plain, "тело не потеряно: расшифровывается в исходные байты")
}

// Повторная запись того же отказа (тот же ID) не создаёт второй строки
// и не возвращает ошибку.
func TestFailedMessages_PutIdempotent(t *testing.T) {
	t.Parallel()
	e := newDLQEnv(t, clock.System{})
	d := DeadLetter{
		ID: DeadLetterID("test.c", uuid.New()), TenantID: uuid.New(), OriginalTopic: "alerts.events.v1",
		OriginalPayload: []byte(`{}`), FailureClass: FailureOther, FailureMessage: "x", ConsumerGroup: "test.c",
	}
	require.NoError(t, e.store.Put(t.Context(), d))
	require.NoError(t, e.store.Put(t.Context(), d))
	var n int
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT count(*) FROM platform.failed_messages`).Scan(&n))
	assert.Equal(t, 1, n)
}

// Срок хранения — 14 суток: Purge удаляет только более старые сообщения.
func TestFailedMessages_PurgeAfter14Days(t *testing.T) {
	t.Parallel()
	e := newDLQEnv(t, clock.System{})
	for _, age := range []time.Duration{15 * 24 * time.Hour, 13 * 24 * time.Hour} {
		require.NoError(t, e.store.Put(t.Context(), DeadLetter{
			OriginalTopic: "alerts.events.v1", OriginalPayload: []byte(`{}`), FailureClass: FailureOther,
			FailureMessage: age.String(), ConsumerGroup: "test.c", FailedAt: time.Now().Add(-age),
		}))
	}
	n, err := e.store.Purge(t.Context())
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	var left []string
	rows, err := e.admin.Query(t.Context(), `SELECT failure_message FROM platform.failed_messages`)
	require.NoError(t, err)
	left, err = pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Equal(t, []string{(13 * 24 * time.Hour).String()}, left)
}

// Заголовки сохраняются JSON-объектом строк.
func TestFailedMessages_HeadersAreJSON(t *testing.T) {
	t.Parallel()
	e := newDLQEnv(t, clock.System{})
	require.NoError(t, e.store.Put(t.Context(), DeadLetter{
		OriginalTopic: "t", OriginalPayload: []byte(`{}`), ConsumerGroup: "c", FailureMessage: "m",
	}))
	var raw json.RawMessage
	var class string
	require.NoError(t, e.admin.QueryRow(t.Context(),
		`SELECT original_headers, failure_class FROM platform.failed_messages`).Scan(&raw, &class))
	assert.JSONEq(t, `{}`, string(raw))
	assert.Equal(t, "UNKNOWN", class, "класс по умолчанию — UNKNOWN")
}
