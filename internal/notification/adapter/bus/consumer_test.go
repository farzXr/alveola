package bus_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	monitoringport "alveola/internal/monitoring/port"
	"alveola/internal/notification/adapter/bus"
	"alveola/internal/notification/adapter/bus/mocks"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/msgbus"
)

func triggered(t *testing.T, tenant uuid.UUID) (monitoringport.AlertTriggeredEvent, msgbus.Event) {
	t.Helper()
	metric, value, threshold := monitoringport.MetricCO2PPM, 1200.0, 1000.0
	rule := uuid.New()
	v := monitoringport.AlertTriggeredEvent{
		AlertID:    uuid.New(),
		TenantID:   tenant,
		Seq:        7,
		OccurredAt: msgbus.At(time.Date(2026, 10, 3, 9, 30, 0, 0, time.UTC)),
		Payload: monitoringport.AlertTriggered{
			DeviceID:  uuid.New(),
			RuleID:    &rule,
			Kind:      monitoringport.AlertKindThresholdBreach,
			Severity:  monitoringport.SeverityWarning,
			Metric:    &metric,
			Value:     &value,
			Threshold: &threshold,
			DedupKey:  "k",
		},
	}
	payload, err := json.Marshal(v)
	require.NoError(t, err)
	return v, msgbus.Event{
		ID: uuid.New(), Topic: monitoringport.TopicAlertEvents, Type: monitoringport.EventTypeAlertTriggered,
		TenantID: tenant, Key: v.AlertID.String(), Payload: payload,
	}
}

// Срабатывание превращается в оповещение с полями тела события.
func TestConsumer_DispatchesTriggered(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()
	v, e := triggered(t, tenant)
	dispatch := mocks.NewDispatchPort(t)
	dispatch.EXPECT().DispatchAlert(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, a domain.AlertRef) error {
			assert.Equal(t, v.AlertID, a.AlertID)
			assert.Equal(t, tenant, a.TenantID)
			assert.Equal(t, v.Payload.DeviceID, a.DeviceID)
			assert.Equal(t, uuid.Nil, a.SiteID, "нераспределённое устройство")
			assert.Equal(t, domain.MetricCO2PPM, a.Metric)
			assert.InDelta(t, 1200, a.Value, 0)
			assert.InDelta(t, 1000, a.Threshold, 0)
			assert.Equal(t, domain.SeverityWarning, a.Severity)
			assert.Equal(t, v.OccurredAt.Time, a.TriggeredAt)
			assert.Equal(t, domain.DispatchKey{AlertID: v.AlertID}, a.Key())
			return nil
		}).Once()

	c := bus.New(dispatch)
	s := c.Subscription()
	assert.Equal(t, monitoringport.TopicAlertEvents, s.Topic)
	assert.Equal(t, "notification.alerts", s.Consumer)
	require.NoError(t, s.Validate())
	require.NoError(t, c.HandleAlertEvent(t.Context(), e))
}

// Неизвестный вариант тела того же топика (более новая схема) не
// обрабатывается и не считается ошибкой: тело даже не разбирается.
func TestConsumer_SkipsOtherVariants(t *testing.T) {
	t.Parallel()
	dispatch := mocks.NewDispatchPort(t)
	err := bus.New(dispatch).HandleAlertEvent(t.Context(), msgbus.Event{
		Topic: monitoringport.TopicAlertEvents, Type: "alveola.alert.v1.AlertEscalated",
		TenantID: uuid.New(), Payload: json.RawMessage(`не JSON`),
	})
	require.NoError(t, err)
}

// US-602 (Notifications): смена состояния тревоги — отмена незавершённых
// доставок с номером события (SeqGuard) и новым состоянием; номер
// срабатывания — в AlertRef.
func TestConsumer_StateChangedCancelsPending(t *testing.T) {
	t.Parallel()
	tenant, alert, user := uuid.New(), uuid.New(), uuid.New()
	payload, err := json.Marshal(monitoringport.AlertStateChangedEvent{AlertID: alert, TenantID: tenant, Seq: 9,
		OccurredAt: msgbus.At(time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC)),
		Payload:    monitoringport.AlertStateChanged{State: "ACKNOWLEDGED", ActorType: "USER", ActorID: &user}})
	require.NoError(t, err)
	dispatch := mocks.NewDispatchPort(t)
	dispatch.EXPECT().CancelPending(mock.Anything, domain.AlertStateRef{AlertID: alert, TenantID: tenant, Seq: 9,
		State: domain.AlertAcknowledged}).Return(nil).Once()
	require.NoError(t, bus.New(dispatch).HandleAlertEvent(t.Context(), msgbus.Event{
		Topic: monitoringport.TopicAlertEvents, Type: monitoringport.EventTypeAlertStateChanged,
		TenantID: tenant, Key: alert.String(), Payload: payload,
	}))

	v, e := triggered(t, tenant)
	dispatch.EXPECT().DispatchAlert(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, a domain.AlertRef) error {
		assert.Equal(t, v.Seq, a.Seq, "номер события — для SeqGuard")
		return nil
	}).Once()
	require.NoError(t, bus.New(dispatch).HandleAlertEvent(t.Context(), e))

	bad := msgbus.Event{Topic: monitoringport.TopicAlertEvents, Type: monitoringport.EventTypeAlertStateChanged,
		TenantID: uuid.New(), Payload: payload}
	assert.Equal(t, msgbus.Classification{Class: msgbus.FailureSchemaInvalid, Defect: true},
		msgbus.Classify(bus.New(dispatch).HandleAlertEvent(t.Context(), bad)), "организация тела ≠ заголовка — дефект")
}

// Испорченное событие — дефект (в очередь неразобранных), а не повтор.
func TestConsumer_Defects(t *testing.T) {
	t.Parallel()
	dispatch := mocks.NewDispatchPort(t)
	c := bus.New(dispatch)

	_, mismatch := triggered(t, uuid.New())
	mismatch.TenantID = uuid.New()

	v, noID := triggered(t, uuid.New())
	v.AlertID = uuid.Nil
	payload, err := json.Marshal(v)
	require.NoError(t, err)
	noID.Payload = payload

	_, broken := triggered(t, uuid.New())
	broken.Payload = json.RawMessage(`{"alert_id": 1}`)

	for name, e := range map[string]msgbus.Event{"чужая организация": mismatch, "без alert_id": noID, "тело не разбирается": broken} {
		err := c.HandleAlertEvent(t.Context(), e)
		require.Error(t, err, name)
		assert.Equal(t, msgbus.Classification{Class: msgbus.FailureSchemaInvalid, Defect: true}, msgbus.Classify(err), name)
	}
}
