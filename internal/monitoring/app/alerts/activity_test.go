package alerts

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	adminport "alveola/internal/admin/port"
	domainalerts "alveola/internal/monitoring/domain/alerts"
)

// Журнал действий организации (FR-35a, US-705): подтверждение и закрытие
// тревоги пользователем — запись пользователя; закрытие автоматикой —
// запись процесса monitoring с основанием закрытия; переход сотрудника
// платформы и срабатывание в журнал организации не входят.
func TestAlertActivity(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	user := uuid.New()
	a := domainalerts.Alert{ID: uuid.New(), TenantID: uuid.New(), SiteID: uuid.New(), State: domainalerts.StateAcknowledged}

	ev, ok := AlertActivity(a, domainalerts.Actor{Type: domainalerts.ActorUser, ID: user}, at)
	require.True(t, ok)
	assert.Equal(t, adminport.ActivityActorUser, ev.ActorType)
	assert.Equal(t, user.String(), ev.ActorID)
	assert.Equal(t, adminport.ActivityAlertAcknowledged, ev.Action)
	assert.Equal(t, adminport.TargetAlert, ev.TargetType)
	assert.Equal(t, a.ID.String(), ev.TargetID)
	require.NotNil(t, ev.SiteID)
	assert.Equal(t, a.SiteID, *ev.SiteID)
	assert.Equal(t, at, ev.OccurredAt.Time)
	assert.Empty(t, ev.ReasonCode)

	resolved := a
	resolved.State, resolved.Resolution = domainalerts.StateResolved, domainalerts.ResolutionRuleDeleted
	ev, ok = AlertActivity(resolved, domainalerts.Actor{Type: domainalerts.ActorSystem}, at)
	require.True(t, ok)
	assert.Equal(t, adminport.ActivityActorSystem, ev.ActorType)
	assert.Equal(t, ActivitySystemJob, ev.ActorID)
	assert.Equal(t, adminport.ActivityAlertResolved, ev.Action)
	assert.Equal(t, "RULE_DELETED", ev.ReasonCode)
	require.NoError(t, ev.Entry(uuid.New()).Validate())

	_, ok = AlertActivity(resolved, domainalerts.Actor{Type: domainalerts.ActorPlatformOperator, ID: uuid.New()}, at)
	assert.False(t, ok, "сотрудник платформы")
	firing := a
	firing.State = domainalerts.StateFiring
	_, ok = AlertActivity(firing, domainalerts.Actor{Type: domainalerts.ActorSystem}, at)
	assert.False(t, ok, "срабатывание")
}
