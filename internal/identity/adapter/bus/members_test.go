package bus_test

import (
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/identity/adapter/bus"
	"alveola/internal/identity/app/offboarding"
	offmocks "alveola/internal/identity/app/offboarding/mocks"
	"alveola/internal/identity/app/onboarding"
	"alveola/internal/identity/app/onboarding/mocks"
	"alveola/internal/identity/domain"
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

type offboardingMocks struct {
	idp      *offmocks.Provisioner
	profiles *offmocks.Profiles
}

func newConsumer(t *testing.T) (*bus.Members, *mocks.Provisioner, offboardingMocks) {
	t.Helper()
	p := mocks.NewProvisioner(t)
	off := offboardingMocks{idp: offmocks.NewProvisioner(t), profiles: offmocks.NewProfiles(t)}
	logger := slog.New(slog.DiscardHandler)
	return bus.NewMembers(onboarding.New(p, "alveola-bff", "http://x/api/v1/auth/login", logger),
		offboarding.New(off.idp, off.profiles, logger)), p, off
}

// ADDED — действия у провайдера; подписка — на tenant.member.changed под
// своим именем потребителя.
func TestMembers_Added(t *testing.T) {
	t.Parallel()
	c, p, _ := newConsumer(t)
	assert.Equal(t, tenantport.TopicTenantMemberChanged, c.Subscription().Topic)
	assert.Equal(t, "identity.members", c.Subscription().Consumer)
	tenant, user := uuid.New(), uuid.New()
	p.EXPECT().GetUser(t.Context(), user.String()).Return(domain.Account{ID: user.String(), EmailVerified: true, TenantID: tenant}, nil).Once()
	require.NoError(t, c.Handle(t.Context(), event(t, tenant, tenantport.TenantMemberChanged{
		TenantID: tenant, UserID: user, ChangeKind: tenantport.MemberAdded, OrgRole: tenantport.RoleOwner,
		ChangedAt: msgbus.At(time.Now()),
	})))
}

// Дефекты события — в очередь неразобранных без повторов: тело не
// разбирается, организация тела не совпадает с заголовком, учётной записи
// нет. Смена роли провайдера не касается и вид из более новой схемы
// пропускается.
func TestMembers_Defects(t *testing.T) {
	t.Parallel()
	c, p, _ := newConsumer(t)
	tenant, user := uuid.New(), uuid.New()

	bad := msgbus.Event{TenantID: tenant, Payload: []byte(`{`)}
	assert.True(t, msgbus.Classify(c.Handle(t.Context(), bad)).Defect)

	foreign := event(t, uuid.New(), tenantport.TenantMemberChanged{TenantID: tenant, UserID: user, ChangeKind: tenantport.MemberAdded})
	assert.True(t, msgbus.Classify(c.Handle(t.Context(), foreign)).Defect)

	p.EXPECT().GetUser(t.Context(), user.String()).Return(domain.Account{}, domain.ErrAccountNotFound).Once()
	err := c.Handle(t.Context(), event(t, tenant, tenantport.TenantMemberChanged{TenantID: tenant, UserID: user, ChangeKind: tenantport.MemberAdded}))
	assert.True(t, msgbus.Classify(err).Defect)
	assert.True(t, errors.Is(err, domain.ErrAccountNotFound))

	for _, kind := range []tenantport.MemberChangeKind{tenantport.MemberRoleChanged, "FUTURE"} {
		assert.NoError(t, c.Handle(t.Context(), event(t, tenant, tenantport.TenantMemberChanged{TenantID: tenant, UserID: user, ChangeKind: kind})))
	}
}

// REMOVED (R0.4.8, US-211): учётная запись отключается у провайдера,
// профиль обезличивается. Учётной записи уже нет — профиль всё равно
// обезличивается; недоступность провайдера — обычная ошибка (повтор),
// профиль до успешного отключения не трогается.
func TestMembers_Removed(t *testing.T) {
	t.Parallel()
	c, _, off := newConsumer(t)
	tenant, user := uuid.New(), uuid.New()
	removed := event(t, tenant, tenantport.TenantMemberChanged{TenantID: tenant, UserID: user,
		ChangeKind: tenantport.MemberRemoved, OrgRole: tenantport.RoleAdmin})

	off.idp.EXPECT().DisableUser(t.Context(), user.String()).Return(nil).Once()
	off.profiles.EXPECT().Anonymize(t.Context(), tenant, user).Return(nil).Once()
	require.NoError(t, c.Handle(t.Context(), removed))

	off.idp.EXPECT().DisableUser(t.Context(), user.String()).Return(domain.ErrAccountNotFound).Once()
	off.profiles.EXPECT().Anonymize(t.Context(), tenant, user).Return(nil).Once()
	require.NoError(t, c.Handle(t.Context(), removed))

	off.idp.EXPECT().DisableUser(t.Context(), user.String()).Return(errors.New("keycloak 503")).Once()
	err := c.Handle(t.Context(), removed)
	require.Error(t, err)
	assert.False(t, msgbus.Classify(err).Defect, "недоступность провайдера — повтор, а не дефект")
}
