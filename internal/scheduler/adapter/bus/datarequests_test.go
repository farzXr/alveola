package bus_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/msgbus"
	"alveola/internal/scheduler/adapter/bus"
	"alveola/internal/scheduler/adapter/bus/mocks"
	tenantport "alveola/internal/tenant/port"
)

func requestEvent(t *testing.T, header uuid.UUID, ev tenantport.DataRequestCreated) msgbus.Event {
	t.Helper()
	payload, err := json.Marshal(ev)
	require.NoError(t, err)
	return msgbus.Event{ID: uuid.New(), Topic: tenantport.TopicDataRequestCreated, Type: tenantport.EventTypeDataRequestCreated,
		TenantID: header, Payload: payload}
}

// Событие заявки — задание планировщика по заявке события; подписка —
// tenant.data-request.created, потребитель scheduler.data-requests.
func TestDataRequests_PlansJob(t *testing.T) {
	t.Parallel()
	tenant, request := uuid.New(), uuid.New()
	p := mocks.NewRequestPlanner(t)
	p.EXPECT().Plan(mock.Anything, tenantport.DataRequestExport, request, tenant).Return(nil).Once()
	c := bus.NewDataRequests(p)
	sub := c.Subscription()
	assert.Equal(t, tenantport.TopicDataRequestCreated, sub.Topic)
	assert.Equal(t, bus.DataRequestsConsumer, sub.Consumer)
	require.NoError(t, c.Handle(t.Context(), requestEvent(t, tenant, tenantport.DataRequestCreated{
		RequestID: request, TenantID: tenant, Kind: tenantport.DataRequestExport})))
}

// Организация тела не совпадает с заголовком или нет заявки — дефект
// данных (в очередь неразобранных, без повторов).
func TestDataRequests_Defects(t *testing.T) {
	t.Parallel()
	c := bus.NewDataRequests(mocks.NewRequestPlanner(t))
	tenant := uuid.New()
	for name, ev := range map[string]msgbus.Event{
		"чужая организация": requestEvent(t, uuid.New(), tenantport.DataRequestCreated{RequestID: uuid.New(), TenantID: tenant}),
		"без заявки":        requestEvent(t, tenant, tenantport.DataRequestCreated{TenantID: tenant}),
	} {
		err := c.Handle(t.Context(), ev)
		assert.True(t, msgbus.Classify(err).Defect, "%s: %v", name, err)
	}
}
