package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/admin/adapter/bus"
	"alveola/internal/admin/port"
	"alveola/internal/admin/port/mocks"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
)

// retentionFunc — RetentionApplier из функции.
type retentionFunc func(context.Context, uuid.UUID) error

func (f retentionFunc) ApplyRetention(ctx context.Context, id uuid.UUID) error { return f(ctx, id) }

func recorded(t *testing.T, header uuid.UUID, ev port.ActivityRecorded) msgbus.Event {
	t.Helper()
	payload, err := json.Marshal(ev)
	require.NoError(t, err)
	return msgbus.Event{ID: uuid.New(), Topic: port.TopicActivityRecorded, Type: port.EventTypeActivityRecorded,
		TenantID: header, Payload: payload}
}

// Событие activity.recorded — запись журнала с идентификатором события
// (ключ идемпотентности) и полями тела.
func TestActivity_Records(t *testing.T) {
	t.Parallel()
	tenant, user, site := uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	ev := port.UserActivity(tenant, user, port.ActivitySiteRoleGranted, port.TargetMember, uuid.NewString(), site, at)
	e := recorded(t, tenant, ev)

	log := mocks.NewActivityLog(t)
	log.EXPECT().RecordActivity(mock.Anything, mock.MatchedBy(func(r port.RecordActivityRequest) bool {
		return r.EventID == e.ID && r.Entry.TenantID == tenant && r.Entry.ActorID == user.String() &&
			r.Entry.Action == port.ActivitySiteRoleGranted && r.Entry.SiteID == site && r.Entry.OccurredAt.Equal(at)
	})).Return(port.RecordActivityResponse{}, nil).Once()
	c := bus.NewActivity(log, nil)
	subs := c.Subscriptions()
	require.Len(t, subs, 2)
	assert.Equal(t, port.TopicActivityRecorded, subs[0].Topic)
	assert.Equal(t, bus.ActivityConsumer, subs[0].Consumer)
	assert.Equal(t, tenantport.TopicTenantStatusChanged, subs[1].Topic)
	assert.Equal(t, bus.ActivityRetentionConsumer, subs[1].Consumer)
	require.NoError(t, c.HandleRecorded(t.Context(), e))
}

// Чужой заголовок, неразбираемое тело и отказ журнала по правилам записи
// (например, субъект — сотрудник платформы) — дефект без повторов;
// отказ хранилища — временный, шина повторит.
func TestActivity_Defects(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()
	ev := port.UserActivity(tenant, uuid.New(), port.ActivityRuleCreated, port.TargetRule, "r", uuid.Nil, time.Now())
	c := bus.NewActivity(mocks.NewActivityLog(t), nil) // без ожиданий: вызов — ошибка теста
	for name, e := range map[string]msgbus.Event{
		"чужой заголовок": recorded(t, uuid.New(), ev),
		"не JSON":         {ID: uuid.New(), Topic: port.TopicActivityRecorded, TenantID: tenant, Payload: []byte(`{`)},
	} {
		err := c.HandleRecorded(t.Context(), e)
		require.Error(t, err, name)
		assert.True(t, msgbus.Classify(err).Defect, name)
	}

	invalid := mocks.NewActivityLog(t)
	invalid.EXPECT().RecordActivity(mock.Anything, mock.Anything).
		Return(port.RecordActivityResponse{}, apperr.New(apperr.Invalid, "сотрудник платформы")).Once()
	err := bus.NewActivity(invalid, nil).HandleRecorded(t.Context(), recorded(t, tenant, ev))
	assert.True(t, msgbus.Classify(err).Defect)

	down := mocks.NewActivityLog(t)
	down.EXPECT().RecordActivity(mock.Anything, mock.Anything).
		Return(port.RecordActivityResponse{}, errors.New("база недоступна")).Once()
	err = bus.NewActivity(down, nil).HandleRecorded(t.Context(), recorded(t, tenant, ev))
	require.Error(t, err)
	assert.False(t, msgbus.Classify(err).Defect)
}

// tenant.status.changed — пересчёт срока хранения журнала организации
// события.
func TestActivity_StatusChanged(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()
	var applied []uuid.UUID
	c := bus.NewActivity(mocks.NewActivityLog(t), retentionFunc(func(_ context.Context, id uuid.UUID) error {
		applied = append(applied, id)
		return nil
	}))
	payload, err := json.Marshal(tenantport.TenantStatusChanged{TenantID: tenant, Status: tenantport.StatusActive,
		Plan: tenantport.PlanPro})
	require.NoError(t, err)
	require.NoError(t, c.HandleStatusChanged(t.Context(), msgbus.Event{ID: uuid.New(),
		Topic: tenantport.TopicTenantStatusChanged, TenantID: tenant, Payload: payload}))
	assert.Equal(t, []uuid.UUID{tenant}, applied)

	err = c.HandleStatusChanged(t.Context(), msgbus.Event{ID: uuid.New(), Topic: tenantport.TopicTenantStatusChanged,
		TenantID: uuid.New(), Payload: payload})
	assert.True(t, msgbus.Classify(err).Defect)
	assert.Len(t, applied, 1)
}
