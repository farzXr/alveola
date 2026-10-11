package onboarding_test

import (
	"errors"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/identity/app/onboarding"
	"alveola/internal/identity/app/onboarding/mocks"
	"alveola/internal/identity/domain"
)

const redirect = "http://localhost:5173/api/v1/auth/login"

func newService(t *testing.T) (*onboarding.Service, *mocks.Provisioner) {
	t.Helper()
	p := mocks.NewProvisioner(t)
	return onboarding.New(p, "alveola-bff", redirect, slog.New(slog.DiscardHandler)), p
}

// Новый участник с неподтверждённым адресом: учётной записи выставляется
// tenant_id, провайдер отправляет письмо подтверждения (FR-5).
func TestMemberAdded_UnverifiedOwner(t *testing.T) {
	t.Parallel()
	svc, p := newService(t)
	tenant, user := uuid.New(), uuid.New()
	p.EXPECT().GetUser(t.Context(), user.String()).Return(domain.Account{ID: user.String(), Email: "a@example.test"}, nil).Once()
	p.EXPECT().SetAttribute(t.Context(), user.String(), "tenant_id", tenant.String()).Return(nil).Once()
	p.EXPECT().SendVerifyEmail(t.Context(), user.String(), "alveola-bff", redirect).Return(nil).Once()
	require.NoError(t, svc.MemberAdded(t.Context(), tenant, user))
}

// Повтор события после успешной обработки: атрибут уже стоит, адрес
// подтверждён — у провайдера ничего не меняется.
func TestMemberAdded_Idempotent(t *testing.T) {
	t.Parallel()
	svc, p := newService(t)
	tenant, user := uuid.New(), uuid.New()
	p.EXPECT().GetUser(t.Context(), user.String()).Return(domain.Account{
		ID: user.String(), EmailVerified: true, TenantID: tenant,
	}, nil).Once()
	require.NoError(t, svc.MemberAdded(t.Context(), tenant, user))
}

// Учётной записи нет — ошибка-признак (потребитель помечает её
// дефектом); недоступность провайдера — обычная ошибка (повтор).
func TestMemberAdded_Errors(t *testing.T) {
	t.Parallel()
	svc, p := newService(t)
	user := uuid.New()
	p.EXPECT().GetUser(t.Context(), user.String()).Return(domain.Account{}, domain.ErrAccountNotFound).Once()
	assert.ErrorIs(t, svc.MemberAdded(t.Context(), uuid.New(), user), domain.ErrAccountNotFound)

	other, tenant := uuid.New(), uuid.New()
	p.EXPECT().GetUser(t.Context(), other.String()).Return(domain.Account{ID: other.String()}, nil).Once()
	p.EXPECT().SetAttribute(t.Context(), other.String(), "tenant_id", tenant.String()).Return(errors.New("keycloak 503")).Once()
	err := svc.MemberAdded(t.Context(), tenant, other)
	require.Error(t, err)
	assert.NotErrorIs(t, err, domain.ErrAccountNotFound)
}
