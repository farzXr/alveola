package authz_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/authz/mocks"
)

// listerFunc — источник ролей с перечнем участников из функции.
type listerFunc func(ctx context.Context, tenantID uuid.UUID) (map[uuid.UUID]authz.Roles, error)

func (f listerFunc) Roles(context.Context, uuid.UUID, uuid.UUID) (authz.Roles, error) {
	return authz.Roles{}, nil
}

func (f listerFunc) MemberRoles(ctx context.Context, tenantID uuid.UUID) (map[uuid.UUID]authz.Roles, error) {
	return f(ctx, tenantID)
}

// Обратный запрос встроенной реализации (R1.3.9): источник ролей без
// перечня участников — дефект сборки (ErrNoRoleLister), отказ перечня —
// apperr.Unavailable; право организации — роли организации, чужая
// организация — пусто без обращения к источнику.
func TestEmbeddedSubjects_SourcesAndOrganization(t *testing.T) {
	t.Parallel()
	tenant, owner, viewer, siteOnly := uuid.New(), uuid.New(), uuid.New(), uuid.New()

	_, err := authz.NewEmbedded(mocks.NewRoleSource(t), authz.Locators{}).Subjects(t.Context(), tenant, authz.PermView,
		authz.Organization(tenant))
	assert.ErrorIs(t, err, authz.ErrNoRoleLister)

	down := authz.NewEmbedded(listerFunc(func(context.Context, uuid.UUID) (map[uuid.UUID]authz.Roles, error) {
		return nil, errors.New("PostgreSQL недоступен")
	}), authz.Locators{})
	_, err = down.Subjects(t.Context(), tenant, authz.PermView, authz.Organization(tenant))
	assert.True(t, apperr.Is(err, apperr.Unavailable), "%v", err)

	calls := 0
	e := authz.NewEmbedded(listerFunc(func(context.Context, uuid.UUID) (map[uuid.UUID]authz.Roles, error) {
		calls++
		return map[uuid.UUID]authz.Roles{
			owner: {Org: authz.OrgOwner}, viewer: {Org: authz.OrgViewer},
			siteOnly: {Sites: map[uuid.UUID]authz.SiteRole{uuid.New(): authz.SiteAdmin}},
		}, nil
	}), authz.Locators{})
	got, err := e.Subjects(t.Context(), tenant, authz.PermAdminister, authz.Organization(tenant))
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{owner}, got)
	got, err = e.Subjects(t.Context(), tenant, authz.PermView, authz.Organization(uuid.New()))
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.Equal(t, 1, calls, "чужая организация — без обращения к источнику")
}
