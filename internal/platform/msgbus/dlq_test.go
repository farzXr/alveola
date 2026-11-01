package msgbus

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
)

// Классификация отказов: дефект данных — в очередь неразобранных сразу,
// временный отказ — повтор (06-data-contracts.md, раздел 3.8).
func TestClassify(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want Classification
	}{
		{"явный дефект", Defect(FailureDeviceUnknown, errors.New("нет устройства")), Classification{FailureDeviceUnknown, true}},
		{"дефект в обёртке", fmt.Errorf("обработка: %w", Defect(FailureSchemaInvalid, errors.New("x"))), Classification{FailureSchemaInvalid, true}},
		{"невалидное содержимое", apperr.New(apperr.Invalid, "порог вне диапазона"), Classification{FailureSchemaInvalid, true}},
		{"зависимость недоступна", apperr.New(apperr.Unavailable, "SMTP"), Classification{FailureDownstreamUnavailable, false}},
		{"неизвестная ошибка — повтор", errors.New("соединение сброшено"), Classification{FailureOther, false}},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, Classify(tc.err), tc.name)
	}
	assert.NoError(t, Defect(FailureOther, nil), "Defect(nil) — nil")
}

func TestFailureClass_Replayable(t *testing.T) {
	t.Parallel()
	for _, c := range []FailureClass{FailureDownstreamUnavailable, FailureRuleSetUnavailable, FailurePersistFailed} {
		assert.True(t, c.Replayable(), c)
	}
	for _, c := range []FailureClass{FailureUnknown, FailureSchemaInvalid, FailureDeviceUnknown, FailureDeviceUnbound,
		FailureDeviceBlocked, FailureCertRevoked, FailureCertExpired, FailureTenantBlocked, FailureTenantSuspended, FailureOther} {
		assert.False(t, c.Replayable(), c)
	}
}

func TestDecode(t *testing.T) {
	t.Parallel()
	type body struct {
		AlertID string `json:"alert_id"`
	}
	got, err := Decode[body](Event{Type: "alveola.alert.v1.AlertTriggered", Payload: json.RawMessage(`{"alert_id":"a-1"}`)})
	require.NoError(t, err)
	assert.Equal(t, "a-1", got.AlertID)

	_, err = Decode[body](Event{Type: "alveola.alert.v1.AlertTriggered", Payload: json.RawMessage(`{"alert_id":`)})
	assert.Equal(t, Classification{FailureSchemaInvalid, true}, Classify(err), "неразбираемое тело — дефект SCHEMA_INVALID")
}

// Идентификатор отказа детерминирован: повторная запись того же отказа
// попадает в ту же строку, отказы разных потребителей — в разные.
func TestDeadLetterID(t *testing.T) {
	t.Parallel()
	ev := uuid.New()
	assert.Equal(t, DeadLetterID("c1", ev), DeadLetterID("c1", ev))
	assert.NotEqual(t, DeadLetterID("c1", ev), DeadLetterID("c2", ev))
	assert.NotEqual(t, DeadLetterID("c1", ev), DeadLetterID("c1", uuid.New()))
}

// Имя очереди выводится из входного топика (06-data-contracts.md, раздел
// 3.8): имена временных топиков тестов — без версии.
func TestDLQTopic(t *testing.T) {
	for in, want := range map[string]string{
		"telemetry.raw.v1":               "telemetry.raw.dlq.v1",
		"tenant.data-request.created.v1": "tenant.data-request.created.dlq.v1",
		"alerts.events.v12":              "alerts.events.dlq.v12",
		"telemetry.validated.a1b2":       "telemetry.validated.a1b2.dlq",
		"telemetry":                      "telemetry.dlq",
		"topic.v":                        "topic.v.dlq",
	} {
		assert.Equal(t, want, DLQTopic(in), in)
	}
	assert.True(t, NoDLQ("device.heartbeat.v1"))
	assert.False(t, NoDLQ("device.presence.v1"))
}
