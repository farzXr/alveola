package httpin

import (
	"context"
	"strings"
	"time"

	"alveola/api"
	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

// GetSubscription — GET /organizations/{orgId}/subscription: подписка
// организации (FR-39; US-209; x-required-permission
// organization.manage_billing — только Owner, FR-9). До оплаты (R3) —
// тариф и состояние организации: пробный период с границами, ожидание
// оплаты (domain.SubscriptionOf). Admin и остальные роли — 403, чужая
// организация — 404.
func (s *Server) GetSubscription(ctx context.Context, _ api.GetSubscriptionRequestObject) (api.GetSubscriptionResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermManageBilling)
	if err != nil {
		return nil, err
	}
	resp, err := s.tenants.GetSubscription(ctx, tenantport.GetSubscriptionRequest{TenantID: tc.TenantID})
	if err != nil {
		return nil, err
	}
	return api.GetSubscription200JSONResponse(subscription(resp.Subscription)), nil
}

// Изменяющие операции подписки — оформление (createSubscription), смена
// тарифа (changePlan), отмена и возобновление — реализуются с оплатой
// (R3). До неё они не обслуживаются, но право на них проверяется ПЕРВЫМ
// (billingNotImplemented): US-209 требует, чтобы попытка Admin изменить
// подписку отклонялась, и ответ ему — 403 forbidden (ресурс в области
// действия, права нет), а не 404 «операции нет». Владельцу, у которого
// право есть, — 404 нереализованной операции (00-conventions.md,
// раздел 14). Чужая организация — 404 до проверки права, как у любой
// операции с {orgId}.

// ChangePlan — PUT /organizations/{orgId}/subscription (R3).
func (s *Server) ChangePlan(ctx context.Context, _ api.ChangePlanRequestObject) (api.ChangePlanResponseObject, error) {
	return nil, s.billingNotImplemented(ctx, "ChangePlan")
}

// CreateSubscription — POST /organizations/{orgId}/subscription/checkout (R3).
func (s *Server) CreateSubscription(ctx context.Context, _ api.CreateSubscriptionRequestObject) (api.CreateSubscriptionResponseObject, error) {
	return nil, s.billingNotImplemented(ctx, "CreateSubscription")
}

// CancelSubscription — POST /organizations/{orgId}/subscription/cancel (R3).
func (s *Server) CancelSubscription(ctx context.Context, _ api.CancelSubscriptionRequestObject) (api.CancelSubscriptionResponseObject, error) {
	return nil, s.billingNotImplemented(ctx, "CancelSubscription")
}

// ResumeSubscription — POST /organizations/{orgId}/subscription/resume (R3).
func (s *Server) ResumeSubscription(ctx context.Context, _ api.ResumeSubscriptionRequestObject) (api.ResumeSubscriptionResponseObject, error) {
	return nil, s.billingNotImplemented(ctx, "ResumeSubscription")
}

// billingNotImplemented — отказ изменяющей операции подписки до R3: без
// права organization.manage_billing — 403 (404 для организации вне
// области действия), с правом — 404 нереализованной операции.
func (s *Server) billingNotImplemented(ctx context.Context, operation string) error {
	if _, err := s.authorize(ctx, authz.PermManageBilling); err != nil {
		return err
	}
	return notImplemented(operation)
}

// subscription — подписка в типах контракта: нулевые границы периода —
// null.
func subscription(sub tenantport.SubscriptionInfo) api.Subscription {
	return api.Subscription{
		Id:          sub.SubscriptionID.String(),
		Plan:        api.SubscriptionPlan(strings.ToLower(string(sub.Plan))),
		Status:      subscriptionStatus[sub.Status],
		PeriodStart: optionalTime(sub.PeriodStart),
		PeriodEnd:   optionalTime(sub.PeriodEnd),
	}
}

// subscriptionStatus — состояние подписки в перечне контракта.
var subscriptionStatus = map[tenantport.SubscriptionStatus]api.SubscriptionStatus{
	tenantport.SubscriptionTrial:          api.SubscriptionStatusTrial,
	tenantport.SubscriptionPendingPayment: api.SubscriptionStatusPendingPayment,
	tenantport.SubscriptionActive:         api.SubscriptionStatusActive,
	tenantport.SubscriptionPastDue:        api.SubscriptionStatusPastDue,
	tenantport.SubscriptionCancelled:      api.SubscriptionStatusCancelled,
}

// optionalTime — момент в контракте: нулевой — null.
func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
