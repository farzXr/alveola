package bus_test

import (
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/bus"
	"alveola/internal/notification/adapter/bus/mocks"
	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
)

func memberEvent(t *testing.T, tenant, body uuid.UUID, kind tenantport.MemberChangeKind, user uuid.UUID) msgbus.Event {
	t.Helper()
	payload, err := json.Marshal(tenantport.TenantMemberChanged{TenantID: body, UserID: user, ChangeKind: kind,
		OrgRole: tenantport.RoleViewer, ChangedAt: msgbus.At(time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC))})
	require.NoError(t, err)
	return msgbus.Event{ID: uuid.New(), Topic: tenantport.TopicTenantMemberChanged,
		Type: tenantport.EventTypeTenantMemberChanged, TenantID: tenant, Key: tenant.String(), Payload: payload}
}

// tenant.member.changed: ADDED — канал EMAIL участника по адресу учётной
// записи; REMOVED — отзыв всех каналов исключённого; ROLE_CHANGED —
// ничего; ошибка модуля — повтор события шиной.
func TestMembers_HandleMemberChanged(t *testing.T) {
	t.Parallel()
	ch := mocks.NewMemberChannels(t)
	c := bus.NewMembers(ch, slog.New(slog.DiscardHandler))
	assert.Equal(t, bus.MembersConsumer, c.Subscription().Consumer)
	assert.Equal(t, tenantport.TopicTenantMemberChanged, c.Subscription().Topic)
	tenant, added, removed := uuid.New(), uuid.New(), uuid.New()

	ch.EXPECT().SyncMember(mock.Anything, tenant, added).Return(nil).Once()
	require.NoError(t, c.HandleMemberChanged(t.Context(), memberEvent(t, tenant, tenant, tenantport.MemberAdded, added)))

	ch.EXPECT().RevokeUser(mock.Anything, tenant, removed).Return(2, nil).Once()
	require.NoError(t, c.HandleMemberChanged(t.Context(), memberEvent(t, tenant, tenant, tenantport.MemberRemoved, removed)))

	require.NoError(t, c.HandleMemberChanged(t.Context(), memberEvent(t, tenant, tenant, tenantport.MemberRoleChanged, added)))

	boom := errors.New("база недоступна")
	ch.EXPECT().RevokeUser(mock.Anything, tenant, removed).Return(0, boom).Once()
	err := c.HandleMemberChanged(t.Context(), memberEvent(t, tenant, tenant, tenantport.MemberRemoved, removed))
	require.ErrorIs(t, err, boom)
	assert.False(t, msgbus.Classify(err).Defect, "транзиентная ошибка — повтор, а не очередь неразобранных")
}

// Организация тела не совпадает с заголовком — дефект данных (в очередь
// неразобранных): обработать событие в контексте какой-либо организации
// нельзя.
func TestMembers_TenantMismatchIsDefect(t *testing.T) {
	t.Parallel()
	c := bus.NewMembers(mocks.NewMemberChannels(t), slog.New(slog.DiscardHandler))
	err := c.HandleMemberChanged(t.Context(), memberEvent(t, uuid.New(), uuid.New(), tenantport.MemberRemoved, uuid.New()))
	assert.Equal(t, msgbus.Classification{Class: msgbus.FailureSchemaInvalid, Defect: true}, msgbus.Classify(err))
}
