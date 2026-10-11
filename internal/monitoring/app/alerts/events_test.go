package alerts

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	domainalerts "alveola/internal/monitoring/domain/alerts"
)

// Тело AlertStateChanged (06-data-contracts.md, раздел 3.5): основание —
// только у закрытой тревоги, идентификатор актора — только у человека;
// номер события и ключ — тревоги.
func TestStateChangedEvent(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC)
	user := uuid.New()
	a := domainalerts.Alert{ID: uuid.New(), TenantID: uuid.New(), State: domainalerts.StateAcknowledged, Seq: 7}

	ev := StateChangedEvent(a, domainalerts.Actor{Type: domainalerts.ActorUser, ID: user}, at)
	assert.Equal(t, a.ID, ev.AlertID)
	assert.Equal(t, a.TenantID, ev.TenantID)
	assert.Equal(t, int64(7), ev.Seq)
	assert.Equal(t, at, ev.OccurredAt.Time)
	assert.Equal(t, "ACKNOWLEDGED", ev.Payload.State)
	assert.Nil(t, ev.Payload.Resolution)
	assert.Equal(t, "USER", ev.Payload.ActorType)
	require.NotNil(t, ev.Payload.ActorID)
	assert.Equal(t, user, *ev.Payload.ActorID)

	a.State, a.Resolution = domainalerts.StateResolved, domainalerts.ResolutionRuleDeleted
	ev = StateChangedEvent(a, domainalerts.System, at)
	require.NotNil(t, ev.Payload.Resolution)
	assert.Equal(t, "RULE_DELETED", *ev.Payload.Resolution)
	assert.Equal(t, "SYSTEM", ev.Payload.ActorType)
	assert.Nil(t, ev.Payload.ActorID, "у автоматики идентификатора нет")
}
