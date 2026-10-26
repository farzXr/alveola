package bus

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
)

type invalidated []uuid.UUID

func (i *invalidated) Invalidate(id uuid.UUID) { *i = append(*i, id) }

// Событие статуса организации сбрасывает её запись в процессном кэше;
// подписка широковещательная — сброс на каждой реплике (EN-R2.2b).
func TestTenantStatus_InvalidatesOnEveryReplica(t *testing.T) {
	t.Parallel()
	var got invalidated
	s := NewTenantStatus(&got)
	sub := s.Subscription()
	assert.True(t, sub.Broadcast)
	assert.Equal(t, tenantport.TopicTenantStatusChanged, sub.Topic)
	require.NoError(t, sub.Validate())

	tenant := uuid.New()
	body, err := json.Marshal(tenantport.TenantStatusChanged{TenantID: tenant, Status: tenantport.StatusBlockedAdmin, PreviousStatus: tenantport.StatusActive})
	require.NoError(t, err)
	require.NoError(t, s.Handle(t.Context(), msgbus.Event{TenantID: tenant, Payload: body}))
	assert.Equal(t, invalidated{tenant}, got)

	err = s.Handle(t.Context(), msgbus.Event{Payload: json.RawMessage(`"не объект"`)})
	assert.True(t, msgbus.Classify(err).Defect, "тело не разбирается — дефект")
}
