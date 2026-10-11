package retention_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/scheduler/app/retention"
	aggregationport "alveola/internal/telemetry/aggregation/port"
	aggregationmocks "alveola/internal/telemetry/aggregation/port/mocks"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

// Срок — эффективный срок тарифа из Tenant Management (с расширением,
// FR-45), а не из события; он передаётся Telemetry Aggregation.
func TestApply_EffectiveRetention(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()
	tenants := tenantmocks.NewTenant(t)
	telemetry := aggregationmocks.NewTelemetryAggregation(t)
	tenants.EXPECT().GetPlanLimits(mock.Anything, tenantport.GetPlanLimitsRequest{TenantID: tenant}).
		Return(tenantport.GetPlanLimitsResponse{Plan: tenantport.PlanBasic, HistoryRetentionDays: 120, LimitsOverridden: true}, nil)
	telemetry.EXPECT().UpdateRetention(mock.Anything, aggregationport.UpdateRetentionRequest{TenantID: tenant, RetentionDays: 120}).
		Return(aggregationport.UpdateRetentionResponse{AffectedRows: 42, MaterializationStarted: true}, nil)
	require.NoError(t, retention.New(tenants, telemetry, nil).Apply(t.Context(), tenant))
}

// Отказ любого порта — ошибка: шина повторит доставку события.
func TestApply_Errors(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()

	tenants := tenantmocks.NewTenant(t)
	tenants.EXPECT().GetPlanLimits(mock.Anything, mock.Anything).Return(tenantport.GetPlanLimitsResponse{}, errors.New("нет базы"))
	require.Error(t, retention.New(tenants, aggregationmocks.NewTelemetryAggregation(t), nil).Apply(t.Context(), tenant))

	tenants = tenantmocks.NewTenant(t)
	tenants.EXPECT().GetPlanLimits(mock.Anything, mock.Anything).Return(tenantport.GetPlanLimitsResponse{HistoryRetentionDays: 14}, nil)
	telemetry := aggregationmocks.NewTelemetryAggregation(t)
	telemetry.EXPECT().UpdateRetention(mock.Anything, mock.Anything).Return(aggregationport.UpdateRetentionResponse{}, errors.New("нет ClickHouse"))
	require.Error(t, retention.New(tenants, telemetry, nil).Apply(t.Context(), tenant))
}
