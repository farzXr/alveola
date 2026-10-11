package bus_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/identity/adapter/bus"
	"alveola/internal/device/identity/adapter/bus/mocks"
	"alveola/internal/device/identity/domain"
	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
)

func statusEvent(t *testing.T, header uuid.UUID, ev tenantport.TenantStatusChanged) msgbus.Event {
	t.Helper()
	raw, err := json.Marshal(ev)
	require.NoError(t, err)
	return msgbus.Event{Topic: tenantport.TopicTenantStatusChanged, Type: tenantport.EventTypeTenantStatusChanged,
		TenantID: header, Payload: raw}
}

// Смена статуса организации переносится в копию у её устройств.
func TestTenantStatus_Handle(t *testing.T) {
	t.Parallel()
	u := mocks.NewStatusUpdater(t)
	c := bus.NewTenantStatus(u)
	assert.Equal(t, "device.tenant-status", c.Subscription().Consumer)
	assert.Equal(t, tenantport.TopicTenantStatusChanged, c.Subscription().Topic)
	tenant := uuid.New()
	u.EXPECT().UpdateTenantStatus(t.Context(), tenant, domain.TenantStatusPendingPayment).Return(2, nil).Once()
	require.NoError(t, c.Handle(t.Context(), statusEvent(t, tenant, tenantport.TenantStatusChanged{
		TenantID: tenant, Status: tenantport.StatusPendingPayment, PreviousStatus: tenantport.StatusTrial,
		Plan: tenantport.PlanTrial, ChangedAt: msgbus.At(time.Now()),
	})))
}

// Дефекты: тело не разбирается, организация тела не та, что в заголовке.
func TestTenantStatus_Defects(t *testing.T) {
	t.Parallel()
	c := bus.NewTenantStatus(mocks.NewStatusUpdater(t))
	assert.True(t, msgbus.Classify(c.Handle(t.Context(), msgbus.Event{TenantID: uuid.New(), Payload: []byte(`[`)})).Defect)
	tenant := uuid.New()
	err := c.Handle(t.Context(), statusEvent(t, uuid.New(), tenantport.TenantStatusChanged{TenantID: tenant, Status: tenantport.StatusTrial}))
	assert.True(t, msgbus.Classify(err).Defect)
}
