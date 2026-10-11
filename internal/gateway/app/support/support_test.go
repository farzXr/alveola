package support_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	adminport "alveola/internal/admin/port"
	adminmocks "alveola/internal/admin/port/mocks"
	"alveola/internal/gateway/app/support"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

// staffCtx — контекст запроса сотрудника поддержки sub.
func staffCtx(t *testing.T, sub string) context.Context {
	t.Helper()
	return authn.WithPrincipal(t.Context(), authn.Principal{
		Realm: authn.RealmPlatform, Subject: sub, PlatformRole: authn.PlatformSupport, ACR: authn.ACRMFA,
	})
}

// Оператор создаётся только из субъекта-сотрудника с ролью поддержки:
// пользователь организации, сотрудник без роли и запрос без субъекта —
// 401 (обработчик без staff.Middleware операцию не выполнит).
func TestOperatorFrom(t *testing.T) {
	t.Parallel()
	op, err := support.OperatorFrom(staffCtx(t, "operator-7"))
	require.NoError(t, err)
	assert.Equal(t, "operator-7", op.ID())
	for name, ctx := range map[string]context.Context{
		"без субъекта": t.Context(),
		"пользователь организации": authn.WithPrincipal(t.Context(), authn.Principal{
			Realm: authn.RealmClient, Subject: uuid.NewString(), UserID: uuid.New(), TenantID: uuid.New(),
		}),
		"сотрудник без роли": authn.WithPrincipal(t.Context(), authn.Principal{Realm: authn.RealmPlatform, Subject: "x"}),
		"пустой sub":         authn.WithPrincipal(t.Context(), authn.Principal{Realm: authn.RealmPlatform, PlatformRole: authn.PlatformSupport}),
	} {
		_, err := support.OperatorFrom(ctx)
		assert.True(t, apperr.Is(err, apperr.Unauthenticated), name)
	}
}

// Отказ отчёта об использовании любой организации страницы — отказ
// перечня: перечень с пропущенными счётчиками выглядел бы как
// организация без устройств.
func TestListOrganizations_UsageFailureFailsList(t *testing.T) {
	t.Parallel()
	tenants := tenantmocks.NewTenant(t)
	a, b := uuid.New(), uuid.New()
	tenants.EXPECT().ListTenants(mock.Anything, mock.Anything).Return(tenantport.ListTenantsResponse{
		Result: tenantport.TenantPage{Tenants: []tenantport.TenantInfo{{TenantID: a}, {TenantID: b}}},
	}, nil)
	boom := apperr.Wrap(apperr.Unavailable, errors.New("pg"))
	tenants.EXPECT().GetUsageReport(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.GetUsageReportRequest) (tenantport.GetUsageReportResponse, error) {
			if req.TenantID == b {
				return tenantport.GetUsageReportResponse{}, boom
			}
			return tenantport.GetUsageReportResponse{}, nil
		}).Maybe()
	c := support.New(support.Deps{Tenants: tenants})
	op, err := support.OperatorFrom(staffCtx(t, "op"))
	require.NoError(t, err)
	_, _, err = c.ListOrganizations(t.Context(), op, support.OrganizationFilter{})
	assert.True(t, apperr.Is(err, apperr.Unavailable))
}

// fakeCache — кэш состояния организаций: сброшенные организации.
type fakeCache struct{ invalidated []uuid.UUID }

func (f *fakeCache) Invalidate(id uuid.UUID) { f.invalidated = append(f.invalidated, id) }

// Блокировка сбрасывает кэш состояния организации этой реплики сразу
// после смены статуса — и тогда, когда запись завершения в журнал не
// удалась (статус уже изменён); отказ блокировки кэш не трогает.
func TestBlockOrganization_InvalidatesCache(t *testing.T) {
	t.Parallel()
	tenants := tenantmocks.NewTenant(t)
	audit := adminmocks.NewPlatformAdmin(t)
	cache := &fakeCache{}
	c := support.New(support.Deps{Tenants: tenants, Audit: audit, TenantCache: cache})
	op, err := support.OperatorFrom(staffCtx(t, "op"))
	require.NoError(t, err)
	ok, refused := uuid.New(), uuid.New()
	tenants.EXPECT().GetTenant(mock.Anything, mock.Anything).Return(tenantport.GetTenantResponse{
		Tenant: tenantport.TenantInfo{Status: tenantport.StatusActive}}, nil)
	audit.EXPECT().BeginAdminAction(mock.Anything, mock.Anything).Return(adminport.BeginAdminActionResponse{CorrelationID: uuid.New()}, nil)
	tenants.EXPECT().BlockTenant(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.BlockTenantRequest) (tenantport.BlockTenantResponse, error) {
			if req.TenantID == refused {
				return tenantport.BlockTenantResponse{}, apperr.Wrap(apperr.Conflict, errors.New("удаляется"))
			}
			return tenantport.BlockTenantResponse{Tenant: tenantport.TenantInfo{TenantID: req.TenantID, Status: tenantport.StatusBlockedAdmin}}, nil
		})
	audit.EXPECT().CompleteAdminAction(mock.Anything, mock.Anything).
		Return(adminport.CompleteAdminActionResponse{}, apperr.Wrap(apperr.Unavailable, errors.New("журнал недоступен")))

	_, err = c.BlockOrganization(t.Context(), op, ok, "нарушение условий")
	assert.True(t, apperr.Is(err, apperr.Unavailable), "отказ журнала — отказ ответа")
	_, err = c.BlockOrganization(t.Context(), op, refused, "нарушение условий")
	assert.Error(t, err)
	assert.Equal(t, []uuid.UUID{ok}, cache.invalidated)
}
