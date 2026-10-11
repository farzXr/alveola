//go:build integration

package app_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/jobs"
	tenantjobs "alveola/internal/tenant/adapter/jobs"
	"alveola/internal/tenant/port"
)

// trialTenant — организация на пробном периоде: регистрация и
// подтверждение адреса владельца в момент часов теста.
func trialTenant(t *testing.T, e *env) port.TenantInfo {
	t.Helper()
	owner := uuid.New()
	tn := register(t, e, owner)
	resp, err := e.svc.ConfirmOwnerEmail(t.Context(), port.ConfirmOwnerEmailRequest{TenantID: tn.TenantID, UserID: owner})
	require.NoError(t, err)
	return resp.Tenant
}

func statusEvents(t *testing.T, e *env, tenant uuid.UUID) []port.TenantStatusChanged {
	t.Helper()
	admin, err := pgx.Connect(t.Context(), e.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, admin.Close(context.Background())) }()
	rows, err := admin.Query(t.Context(), `
		SELECT payload FROM tenants.outbox
		WHERE tenant_id = $1 AND topic = $2 ORDER BY created_at, id`, tenant, port.TopicTenantStatusChanged)
	require.NoError(t, err)
	raws, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	require.NoError(t, err)
	out := make([]port.TenantStatusChanged, 0, len(raws))
	for _, raw := range raws {
		var ev port.TenantStatusChanged
		require.NoError(t, json.Unmarshal(raw, &ev))
		out = append(out, ev)
	}
	return out
}

// US-215: на пробном периоде доступны не более 5 устройств, срок хранения
// 14 дней, оповещения по почте и push; по истечении 14 дней без подписки
// организация переходит в «ожидает оплаты» — не на платный тариф и не в
// блокировку. Переход публикует tenant.status.changed (копия статуса у
// устройств, И-4).
func TestUS215_TrialPeriod(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	tn := trialTenant(t, e)
	other := trialTenant(t, e)
	assert.Equal(t, port.StatusTrial, tn.Status)

	limits, err := e.svc.GetPlanLimits(ctx, port.GetPlanLimitsRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	assert.Equal(t, int32(5), limits.DeviceLimit)
	assert.Equal(t, int32(14), limits.HistoryRetentionDays)
	assert.Equal(t, []port.Channel{port.ChannelEmail, port.ChannelPush}, limits.AvailableChannels)

	// За секунду до окончания — без изменений.
	e.clock.Set(tn.TrialEndsAt.Add(-time.Second))
	n, err := e.svc.Trials().ExpireTrials(ctx)
	require.NoError(t, err)
	assert.Zero(t, n)

	e.clock.Set(tn.TrialEndsAt.Add(time.Minute))
	n, err = e.svc.Trials().ExpireTrials(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, n, "обе организации фикстуры")
	got, err := e.svc.GetTenant(ctx, port.GetTenantRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	assert.Equal(t, port.StatusPendingPayment, got.Tenant.Status, "«ожидает оплаты»")
	assert.Equal(t, port.PlanTrial, got.Tenant.Plan, "не платный тариф")
	assert.NotEqual(t, port.StatusBlockedAdmin, got.Tenant.Status)
	limits, err = e.svc.GetPlanLimits(ctx, port.GetPlanLimitsRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	assert.Equal(t, int32(14), limits.HistoryRetentionDays, "собранные данные хранятся по сроку пробного тарифа")
	// FR-42 (R0.10.8): «собранные данные при этом не удаляются» — участники
	// на месте и читаются (устройства остаются привязанными и показания
	// принимаются — device/identity, TestUpdateTenantStatus).
	members, err := e.svc.ListMembers(ctx, port.ListMembersRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	require.Len(t, members.Members, 1, "владелец остаётся участником")
	assert.Equal(t, port.RoleOwner, members.Members[0].Role)
	assert.NotEmpty(t, members.Members[0].Email, "адрес владельца читается")

	evs := statusEvents(t, e, tn.TenantID)
	require.Len(t, evs, 2, "подтверждение адреса и окончание пробного периода")
	assert.Equal(t, port.StatusTrial, evs[0].Status)
	assert.Equal(t, port.StatusPendingVerification, evs[0].PreviousStatus)
	assert.Equal(t, port.StatusPendingPayment, evs[1].Status)
	assert.Equal(t, port.StatusTrial, evs[1].PreviousStatus)
	assert.Equal(t, port.PlanTrial, evs[1].Plan)

	// Повторный прогон (смена лидера, повтор задания) ничего не меняет.
	n, err = e.svc.Trials().ExpireTrials(ctx)
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Len(t, statusEvents(t, e, other.TenantID), 2)
}

// Организации вне пробного периода задание не трогает: неподтверждённая
// (пробный период не начат) и платная.
func TestExpireTrials_SkipsOtherStatuses(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	pending := register(t, e, uuid.New())
	paid, err := e.svc.CreateTenant(ctx, port.CreateTenantRequest{Name: "Завод", Plan: port.PlanPro})
	require.NoError(t, err)
	e.clock.Advance(60 * 24 * time.Hour)
	n, err := e.svc.Trials().ExpireTrials(ctx)
	require.NoError(t, err)
	assert.Zero(t, n)
	for id, want := range map[uuid.UUID]port.Status{pending.TenantID: port.StatusPendingVerification, paid.Tenant.TenantID: port.StatusActive} {
		got, err := e.svc.GetTenant(ctx, port.GetTenantRequest{TenantID: id})
		require.NoError(t, err)
		assert.Equal(t, want, got.Tenant.Status)
	}
}

// Периодическое задание очереди tenants (river): при запуске клиента
// задание ставится сразу (RunOnStart) и переводит организацию с истёкшим
// пробным периодом.
func TestTrialExpiryJob(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tn := trialTenant(t, e)
	e.clock.Set(tn.TrialEndsAt.Add(time.Hour))

	c, err := jobs.New(e.pool, jobs.Config{Schema: "tenants", Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	require.NoError(t, tenantjobs.Register(c, e.svc.Trials()))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	require.Eventually(t, func() bool {
		got, err := e.svc.GetTenant(t.Context(), port.GetTenantRequest{TenantID: tn.TenantID})
		return err == nil && got.Tenant.Status == port.StatusPendingPayment
	}, 30*time.Second, 200*time.Millisecond, "задание перевело организацию")
	cancel()
	require.NoError(t, <-done)
}
