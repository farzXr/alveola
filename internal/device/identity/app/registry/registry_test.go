package registry_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/identity/app/registry"
	"alveola/internal/device/identity/domain"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

// Проверки до обращения к базе: ответ модуля tenant определяет исход, и
// транзакция не открывается (пул не нужен).
func newService(t *testing.T, tenants *tenantmocks.Tenant) *registry.Service {
	t.Helper()
	return registry.New(nil, nil, tenants, nil, nil, clock.NewFake(time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)))
}

// Ошибка модуля tenant (организации нет) передаётся вызывающему как есть:
// вид NotFound присвоил владелец организации.
func TestRegister_UnknownTenant(t *testing.T) {
	t.Parallel()
	tenants := tenantmocks.NewTenant(t)
	notFound := apperr.Wrap(apperr.NotFound, errors.New("tenant: организация не найдена"))
	tenants.EXPECT().GetTenant(mock.Anything, mock.Anything).Return(tenantport.GetTenantResponse{}, notFound)

	_, err := newService(t, tenants).Register(t.Context(), registry.RegisterRequest{
		TenantID: uuid.New(), Serial: "SN-1",
	})
	assert.True(t, apperr.Is(err, apperr.NotFound))
}

// Приостановленная организация устройств не принимает: Conflict.
func TestRegister_TenantNotOperational(t *testing.T) {
	t.Parallel()
	tenantID := uuid.New()
	tenants := tenantmocks.NewTenant(t)
	tenants.EXPECT().GetTenant(mock.Anything, tenantport.GetTenantRequest{TenantID: tenantID}).
		Return(tenantport.GetTenantResponse{Tenant: tenantport.TenantInfo{
			TenantID: tenantID, Status: tenantport.StatusSuspendedNonpayment,
		}}, nil)
	tenants.EXPECT().GetPlanLimits(mock.Anything, tenantport.GetPlanLimitsRequest{TenantID: tenantID}).
		Return(tenantport.GetPlanLimitsResponse{HistoryRetentionDays: 14}, nil)

	_, err := newService(t, tenants).Register(t.Context(), registry.RegisterRequest{
		TenantID: tenantID, Serial: "SN-1",
	})
	require.ErrorIs(t, err, domain.ErrTenantNotOperational)
	assert.True(t, apperr.Is(err, apperr.Conflict))
}

func TestRegister_EmptySerial(t *testing.T) {
	t.Parallel()
	tenantID := uuid.New()
	tenants := tenantmocks.NewTenant(t)
	tenants.EXPECT().GetTenant(mock.Anything, mock.Anything).
		Return(tenantport.GetTenantResponse{Tenant: tenantport.TenantInfo{
			TenantID: tenantID, Status: tenantport.StatusTrial,
		}}, nil)
	tenants.EXPECT().GetPlanLimits(mock.Anything, mock.Anything).
		Return(tenantport.GetPlanLimitsResponse{HistoryRetentionDays: 14}, nil)

	_, err := newService(t, tenants).Register(t.Context(), registry.RegisterRequest{TenantID: tenantID, Serial: " "})
	require.ErrorIs(t, err, domain.ErrInvalidSerial)
	assert.True(t, apperr.Is(err, apperr.Invalid))
	require.Len(t, apperr.ViolationsOf(err), 1)
	assert.Equal(t, "/serial_number", apperr.ViolationsOf(err)[0].Pointer)
}
