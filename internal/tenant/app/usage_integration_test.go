//go:build integration

package app_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/tenant/port"
)

// US-202 (уровень модуля): «Given тариф Basic (лимит 10 устройств), When
// подключено 8 устройств, Then отображается предупреждение «80% лимита»».
// Отчёт: устройства — от Device Identity (8 из 10, порог достигнут),
// пользователи — участники и действующие приглашения (владелец, участник
// и приглашение — 3 из 5, порога нет), площадки — 0 из 1; предел правил
// на устройство и срок хранения — по тарифу, занятое правилами — от
// Monitoring & Rules (R0.7.1).
func TestUS202_UsageReport(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	owner := uuid.New()
	tn := register(t, e, owner)
	adminExec(t, e, `UPDATE tenants.tenants SET plan = 'BASIC', status = 'ACTIVE', trial_ends_at = NULL WHERE tenant_id = $1`, tn.TenantID)
	join(t, e, tn.TenantID, owner, "member@example.test", port.RoleViewer)
	invite(t, e, tn.TenantID, owner, "pending@example.test", port.RoleViewer)
	e.devices.set(tn.TenantID, 8)
	e.rules.set(tn.TenantID, 5, 2)

	got, err := e.svc.GetUsageReport(t.Context(), port.GetUsageReportRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	assert.Equal(t, port.UsageReport{
		TenantID:               tn.TenantID,
		Plan:                   port.PlanBasic,
		Devices:                port.Usage{Resource: port.QuotaDevices, Current: 8, Limit: 10},
		Users:                  port.Usage{Resource: port.QuotaUsers, Current: 3, Limit: 5},
		PendingInvitations:     1,
		Sites:                  port.Usage{Resource: port.QuotaSites, Current: 0, Limit: 1},
		RulesPerDeviceLimit:    3,
		MaxRulesOnSingleDevice: 2,
		TotalRuleCount:         5,
		HistoryRetentionDays:   90,
	}, got.Usage)
	assert.True(t, got.Usage.Devices.NearLimit(), "8 из 10 — 80 %")
	assert.False(t, got.Usage.Devices.Exhausted(), "предупреждение, а не блокировка")
	assert.False(t, got.Usage.Users.NearLimit())

	// US-214: пятый пользователь — предел достигнут.
	invite(t, e, tn.TenantID, owner, "fifth@example.test", port.RoleViewer)
	invite(t, e, tn.TenantID, owner, "fourth@example.test", port.RoleViewer)
	got, err = e.svc.GetUsageReport(t.Context(), port.GetUsageReportRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	assert.Equal(t, port.Usage{Resource: port.QuotaUsers, Current: 5, Limit: 5}, got.Usage.Users)
	assert.True(t, got.Usage.Users.Exhausted())
	assert.Equal(t, int32(3), got.Usage.PendingInvitations)
}

// Индивидуальное расширение отражается в отчёте (предел и признак);
// истёкшие приглашения места не занимают; чужая и несуществующая
// организация — 404.
func TestUsageReport_OverrideAndExpiry(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	owner := uuid.New()
	tn := register(t, e, owner)
	setUserLimit(t, e, tn.TenantID, 10, 30*24*time.Hour)
	for i := range 4 {
		invite(t, e, tn.TenantID, owner, fmt.Sprintf("p%d@example.test", i), port.RoleViewer)
	}
	got, err := e.svc.GetUsageReport(t.Context(), port.GetUsageReportRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	assert.Equal(t, port.Usage{Resource: port.QuotaUsers, Current: 5, Limit: 10, Overridden: true}, got.Usage.Users)
	assert.True(t, got.Usage.LimitsOverridden)
	assert.Equal(t, port.PlanTrial, got.Usage.Plan)
	assert.Equal(t, int32(5), got.Usage.Devices.Limit, "незаданное поле расширения — предел тарифа")

	e.clock.Advance(8 * 24 * time.Hour)
	got, err = e.svc.GetUsageReport(t.Context(), port.GetUsageReportRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	assert.Equal(t, int32(1), got.Usage.Users.Current, "истёкшие приглашения места не занимают")
	assert.Zero(t, got.Usage.PendingInvitations)

	_, err = e.svc.GetUsageReport(t.Context(), port.GetUsageReportRequest{TenantID: uuid.New()})
	assert.True(t, apperr.Is(err, apperr.NotFound), "%v", err)
}
