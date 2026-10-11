package bus_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/identity/adapter/bus"
	"alveola/internal/device/identity/adapter/bus/mocks"
	runtimeport "alveola/internal/device/runtime/port"
	"alveola/internal/platform/msgbus"
)

// US-309 (реестр): принятая команда смены интервала — запрошенное
// значение карточки, применённая — подтверждённое; переданная, отказ и
// истечение карточку не меняют; организация тела обязана совпасть с
// заголовком (иначе — дефект).
func TestCommands_Interval(t *testing.T) {
	t.Parallel()
	tenant, device := uuid.New(), uuid.New()
	u := mocks.NewIntervalUpdater(t)
	v := int32(60)
	u.EXPECT().Apply(mock.Anything, tenant, device, &v, (*int32)(nil)).Return(nil).Once()
	u.EXPECT().Apply(mock.Anything, tenant, device, (*int32)(nil), &v).Return(nil).Once()
	c := bus.NewCommands(u)
	event := func(state runtimeport.CommandState, header uuid.UUID) msgbus.Event {
		body, err := json.Marshal(runtimeport.DeviceCommandChanged{TenantID: tenant, DeviceID: device, CommandID: uuid.New(),
			Kind: runtimeport.CommandSetTelemetryInterval, State: state, TelemetryIntervalSec: 60})
		require.NoError(t, err)
		return msgbus.Event{Topic: runtimeport.TopicDeviceCommandChanged, TenantID: header, Payload: body}
	}
	for _, s := range []runtimeport.CommandState{runtimeport.CommandAccepted, runtimeport.CommandPublished,
		runtimeport.CommandApplied, runtimeport.CommandFailed, runtimeport.CommandExpired} {
		require.NoError(t, c.Handle(t.Context(), event(s, tenant)))
	}
	assert.True(t, msgbus.Classify(c.Handle(t.Context(), event(runtimeport.CommandAccepted, uuid.New()))).Defect,
		"чужая организация в заголовке — дефект")
	assert.True(t, msgbus.Classify(c.Handle(t.Context(), msgbus.Event{TenantID: tenant, Payload: []byte(`[`)})).Defect)
	assert.Equal(t, runtimeport.TopicDeviceCommandChanged, c.Subscription().Topic)
}
