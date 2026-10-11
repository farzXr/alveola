//go:build integration

package app_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/tenant/domain"
	"alveola/internal/tenant/port"
)

// US-209 (уровень модуля): подписка до оплаты — пробный период не начат
// до подтверждения адреса владельца; после подтверждения — пробный
// период с границами; по его истечении — ожидание оплаты с границами
// истёкшего. Организация платного тарифа — действующая подписка без
// периода. Чужая и несуществующая организация — 404.
func TestGetSubscription_Lifecycle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)

	got, err := e.svc.GetSubscription(ctx, port.GetSubscriptionRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	assert.Equal(t, port.SubscriptionInfo{
		SubscriptionID: tn.TenantID, TenantID: tn.TenantID, Plan: port.PlanTrial, Status: port.SubscriptionTrial,
	}, got.Subscription, "пробный период не начат")

	e.clock.Advance(time.Hour)
	_, err = e.svc.ConfirmOwnerEmail(ctx, port.ConfirmOwnerEmailRequest{TenantID: tn.TenantID, UserID: owner})
	require.NoError(t, err)
	got, err = e.svc.GetSubscription(ctx, port.GetSubscriptionRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	assert.Equal(t, port.SubscriptionTrial, got.Subscription.Status)
	assert.Equal(t, e.clock.Now(), got.Subscription.PeriodStart)
	assert.Equal(t, e.clock.Now().Add(domain.TrialPeriod), got.Subscription.PeriodEnd)

	e.clock.Advance(domain.TrialPeriod)
	n, err := e.svc.Trials().ExpireTrials(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	expired, err := e.svc.GetSubscription(ctx, port.GetSubscriptionRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	assert.Equal(t, port.SubscriptionPendingPayment, expired.Subscription.Status)
	assert.Equal(t, got.Subscription.PeriodEnd, expired.Subscription.PeriodEnd)

	paid, err := e.svc.CreateTenant(ctx, port.CreateTenantRequest{Name: "Завод", Plan: port.PlanBasic})
	require.NoError(t, err)
	got, err = e.svc.GetSubscription(ctx, port.GetSubscriptionRequest{TenantID: paid.Tenant.TenantID})
	require.NoError(t, err)
	assert.Equal(t, port.SubscriptionActive, got.Subscription.Status)
	assert.Equal(t, port.PlanBasic, got.Subscription.Plan)
	assert.True(t, got.Subscription.PeriodStart.IsZero())

	_, err = e.svc.GetSubscription(ctx, port.GetSubscriptionRequest{TenantID: uuid.New()})
	assert.True(t, apperr.Is(err, apperr.NotFound), "%v", err)
	_, err = e.svc.GetSubscription(ctx, port.GetSubscriptionRequest{})
	assert.True(t, apperr.Is(err, apperr.Invalid), "%v", err)
}
