package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/gateway/adapter/bus"
	"alveola/internal/gateway/adapter/bus/mocks"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
)

func event(t *testing.T, header uuid.UUID, ev tenantport.TenantMemberChanged) msgbus.Event {
	t.Helper()
	raw, err := json.Marshal(ev)
	require.NoError(t, err)
	return msgbus.Event{Topic: tenantport.TopicTenantMemberChanged, Type: tenantport.EventTypeTenantMemberChanged,
		TenantID: header, Payload: raw}
}

// Смена роли и исключение сбрасывают решения о доступе участника (R1.3.3,
// TC-NFR-SEC7-03) и завершают все его сессии BFF (10a/03,
// invalidationRule); добавление и вид из более новой схемы — нет.
// Недоступность хранилища сессий или кэша — повтор, дефект тела — очередь
// неразобранных.
func TestMembers_EndsSessions(t *testing.T) {
	t.Parallel()
	sessions := mocks.NewSessions(t)
	decisions := mocks.NewDecisions(t)
	c := bus.NewMembers(sessions, decisions, slog.New(slog.DiscardHandler))
	assert.Equal(t, "gateway.members", c.Subscription().Consumer)
	assert.Equal(t, tenantport.TopicTenantMemberChanged, c.Subscription().Topic)
	tenant, user := uuid.New(), uuid.New()
	for _, kind := range []tenantport.MemberChangeKind{tenantport.MemberRoleChanged, tenantport.MemberRemoved} {
		decisions.EXPECT().InvalidateSubject(t.Context(), tenant, user).Return(nil).Once()
		sessions.EXPECT().EndUser(t.Context(), user).Return(2, nil).Once()
		require.NoError(t, c.Handle(t.Context(), event(t, tenant, tenantport.TenantMemberChanged{
			TenantID: tenant, UserID: user, ChangeKind: kind, OrgRole: tenantport.RoleViewer,
		})))
	}
	for _, kind := range []tenantport.MemberChangeKind{tenantport.MemberAdded, "FUTURE"} {
		require.NoError(t, c.Handle(t.Context(), event(t, tenant, tenantport.TenantMemberChanged{
			TenantID: tenant, UserID: user, ChangeKind: kind,
		})))
	}

	decisions.EXPECT().InvalidateSubject(t.Context(), tenant, user).Return(nil).Once()
	sessions.EXPECT().EndUser(t.Context(), user).Return(0, errors.New("redis недоступен")).Once()
	err := c.Handle(t.Context(), event(t, tenant, tenantport.TenantMemberChanged{
		TenantID: tenant, UserID: user, ChangeKind: tenantport.MemberRemoved,
	}))
	require.Error(t, err)
	assert.False(t, msgbus.Classify(err).Defect)

	decisions.EXPECT().InvalidateSubject(t.Context(), tenant, user).Return(errors.New("redis недоступен")).Once()
	err = c.Handle(t.Context(), event(t, tenant, tenantport.TenantMemberChanged{
		TenantID: tenant, UserID: user, ChangeKind: tenantport.MemberRoleChanged,
	}))
	require.Error(t, err, "решение не сброшено — повтор, сессии не трогаются до успеха")
	assert.False(t, msgbus.Classify(err).Defect)

	foreign := event(t, uuid.New(), tenantport.TenantMemberChanged{TenantID: tenant, UserID: user, ChangeKind: tenantport.MemberRemoved})
	assert.True(t, msgbus.Classify(c.Handle(t.Context(), foreign)).Defect)
}

// Смена привязки сбрасывает решения по устройству в прежней и новой
// организации (10a/07, invalidateResourceRule; R1.3.3).
func TestBindings_InvalidateDevice(t *testing.T) {
	t.Parallel()
	decisions := mocks.NewDecisions(t)
	b := bus.NewBindings(decisions)
	assert.Equal(t, "gateway.bindings", b.Subscription().Consumer)
	assert.Equal(t, deviceport.TopicDeviceBindingChanged, b.Subscription().Topic)
	device, from, to := uuid.New(), uuid.New(), uuid.New()
	decisions.EXPECT().InvalidateResource(t.Context(), from, authz.Device(device)).Return(nil).Once()
	decisions.EXPECT().InvalidateResource(t.Context(), to, authz.Device(device)).Return(nil).Once()
	raw, err := json.Marshal(deviceport.DeviceBindingChanged{DeviceID: device, ChangeKind: deviceport.BindingForceRebound,
		PreviousTenantID: &from, CurrentTenantID: &to})
	require.NoError(t, err)
	require.NoError(t, b.Handle(t.Context(), msgbus.Event{Topic: deviceport.TopicDeviceBindingChanged, Payload: raw}))

	assert.True(t, msgbus.Classify(b.Handle(t.Context(), msgbus.Event{Payload: []byte("{")})).Defect)
}

// Без входа через BFF (сессий нет) и без кэша решений событие
// обрабатывается без действий.
func TestMembers_NoSessions(t *testing.T) {
	t.Parallel()
	c := bus.NewMembers(nil, nil, slog.New(slog.DiscardHandler))
	tenant := uuid.New()
	require.NoError(t, c.Handle(t.Context(), event(t, tenant, tenantport.TenantMemberChanged{
		TenantID: tenant, UserID: uuid.New(), ChangeKind: tenantport.MemberRemoved,
	})))
}

// revocations — метки отзыва, поставленные подписчиком.
type revocations struct{ marked []time.Time }

func (r *revocations) MarkRevoked(_ context.Context, _, _ uuid.UUID, at time.Time) error {
	r.marked = append(r.marked, at)
	return nil
}

// Окно отзыва прав (R1.3.11): событие с revoked ставит метку с моментом
// changed_at; выдача роли (revoked = false) — нет. Роли на площадках —
// сброс решений без завершения сессий.
func TestMembers_RevocationMark(t *testing.T) {
	t.Parallel()
	decisions := mocks.NewDecisions(t)
	c := bus.NewMembers(nil, decisions, slog.New(slog.DiscardHandler))
	marks := &revocations{}
	c.TrackRevocations(marks)
	tenant, user := uuid.New(), uuid.New()
	at := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	decisions.EXPECT().InvalidateSubject(t.Context(), tenant, user).Return(nil).Times(2)
	require.NoError(t, c.Handle(t.Context(), event(t, tenant, tenantport.TenantMemberChanged{
		TenantID: tenant, UserID: user, ChangeKind: tenantport.MemberSiteRolesChanged, Revoked: true, ChangedAt: msgbus.At(at),
	})))
	require.NoError(t, c.Handle(t.Context(), event(t, tenant, tenantport.TenantMemberChanged{
		TenantID: tenant, UserID: user, ChangeKind: tenantport.MemberSiteRolesChanged, ChangedAt: msgbus.At(at.Add(time.Minute)),
	})))
	assert.Equal(t, []time.Time{at}, marks.marked)
}
