package bus_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/platform/msgbus"
	"alveola/internal/telemetry/ingestion/adapter/bus"
)

// localInvalidator — запомненные сбросы процессного уровня.
type localInvalidator struct{ got map[uuid.UUID]int64 }

func (l *localInvalidator) Invalidate(id uuid.UUID, generation int64) bool {
	l.got[id] = generation
	return true
}

// Широковещательная подписка (R2.5.3) сбрасывает процессный уровень
// каждой реплики; событие без устройства — дефект, а не повтор.
func TestLocalBindings(t *testing.T) {
	t.Parallel()
	inv := &localInvalidator{got: map[uuid.UUID]int64{}}
	b := bus.NewLocalBindings(inv)
	sub := b.Subscription()
	assert.True(t, sub.Broadcast, "без группы: событие читает каждая реплика")
	assert.Equal(t, deviceport.TopicDeviceBindingChanged, sub.Topic)
	assert.Equal(t, bus.LocalBindingsConsumer, sub.Consumer)

	id := uuid.New()
	payload, err := json.Marshal(deviceport.DeviceBindingChanged{DeviceID: id, BindingGeneration: 7})
	require.NoError(t, err)
	require.NoError(t, b.Handle(t.Context(), msgbus.Event{Payload: payload}))
	assert.Equal(t, map[uuid.UUID]int64{id: 7}, inv.got)

	payload, err = json.Marshal(deviceport.DeviceBindingChanged{BindingGeneration: 8})
	require.NoError(t, err)
	err = b.Handle(t.Context(), msgbus.Event{Payload: payload})
	require.Error(t, err)
	assert.Equal(t, msgbus.Classification{Class: msgbus.FailureSchemaInvalid, Defect: true}, msgbus.Classify(err))
}
