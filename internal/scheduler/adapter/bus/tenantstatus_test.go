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

func event(t *testing.T, header uuid.UUID, ev tenantport.TenantStatusChanged) msgbus.Event {
	t.Helper()
	payload, err := json.Marshal(ev)
	require.NoError(t, err)
	return msgbus.Event{ID: uuid.New(), Topic: tenantport.TopicTenantStatusChanged, Type: tenantport.EventTypeTenantStatusChanged,
		TenantID: header, Payload: payload}
}

// Окончание пробного периода (Trial → PENDING_PAYMENT) — сверка срока
// хранения организации события; подписка — tenant.status.changed.
func TestTenantStatus_Applies(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()
	applier := mocks.NewRetentionApplier(t)
	applier.EXPECT().Apply(mock.Anything, tenant).Return(nil).Once()
	c := bus.NewTenantStatus(applier)
	sub := c.Subscription()
	assert.Equal(t, tenantport.TopicTenantStatusChanged, sub.Topic)
	assert.Equal(t, bus.RetentionConsumer, sub.Consumer)

	require.NoError(t, c.Handle(t.Context(), event(t, tenant, tenantport.TenantStatusChanged{
		TenantID: tenant, Status: tenantport.StatusPendingPayment, PreviousStatus: tenantport.StatusTrial,
		Plan: tenantport.PlanTrial,
	})))
}

// Организация тела не совпадает с заголовком или пуста — дефект события,
// в очередь неразобранных без повторов.
func TestTenantStatus_Defects(t *testing.T) {
	t.Parallel()
	c := bus.NewTenantStatus(mocks.NewRetentionApplier(t)) // без ожиданий: вызов — ошибка теста
	tenant := uuid.New()
	for name, e := range map[string]msgbus.Event{
		"чужой заголовок": event(t, uuid.New(), tenantport.TenantStatusChanged{TenantID: tenant}),
		"пустая":          event(t, uuid.Nil, tenantport.TenantStatusChanged{}),
		"не JSON":         {ID: uuid.New(), Topic: tenantport.TopicTenantStatusChanged, Payload: []byte(`{`)},
	} {
		err := c.Handle(t.Context(), e)
		require.Error(t, err, name)
		assert.True(t, msgbus.Classify(err).Defect, name)
	}
}
