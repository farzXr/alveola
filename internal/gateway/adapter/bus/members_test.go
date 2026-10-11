package bus_test

import (
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/gateway/adapter/bus"
	"alveola/internal/gateway/adapter/bus/mocks"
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

// Смена роли и исключение завершают все сессии BFF участника (10a/03,
// invalidationRule); добавление и вид из более новой схемы — нет.
// Недоступность хранилища сессий — повтор, дефект тела — очередь
// неразобранных.
func TestMembers_EndsSessions(t *testing.T) {
	t.Parallel()
	sessions := mocks.NewSessions(t)
	c := bus.NewMembers(sessions, slog.New(slog.DiscardHandler))
	assert.Equal(t, "gateway.members", c.Subscription().Consumer)
	assert.Equal(t, tenantport.TopicTenantMemberChanged, c.Subscription().Topic)
	tenant, user := uuid.New(), uuid.New()
	for _, kind := range []tenantport.MemberChangeKind{tenantport.MemberRoleChanged, tenantport.MemberRemoved} {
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

	sessions.EXPECT().EndUser(t.Context(), user).Return(0, errors.New("redis недоступен")).Once()
	err := c.Handle(t.Context(), event(t, tenant, tenantport.TenantMemberChanged{
		TenantID: tenant, UserID: user, ChangeKind: tenantport.MemberRemoved,
	}))
	require.Error(t, err)
	assert.False(t, msgbus.Classify(err).Defect)

	foreign := event(t, uuid.New(), tenantport.TenantMemberChanged{TenantID: tenant, UserID: user, ChangeKind: tenantport.MemberRemoved})
	assert.True(t, msgbus.Classify(c.Handle(t.Context(), foreign)).Defect)
}

// Без входа через BFF (сессий нет) событие обрабатывается без действий.
func TestMembers_NoSessions(t *testing.T) {
	t.Parallel()
	c := bus.NewMembers(nil, slog.New(slog.DiscardHandler))
	tenant := uuid.New()
	require.NoError(t, c.Handle(t.Context(), event(t, tenant, tenantport.TenantMemberChanged{
		TenantID: tenant, UserID: uuid.New(), ChangeKind: tenantport.MemberRemoved,
	})))
}
