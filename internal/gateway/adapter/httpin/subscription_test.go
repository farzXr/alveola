package httpin_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

// subscriptionChanges — изменяющие операции подписки с допустимыми по
// схеме телами (R3; до неё — проверка права и 404).
var subscriptionChanges = []struct{ method, suffix, body string }{
	{http.MethodPut, "/subscription", `{"plan":"basic"}`},
	{http.MethodPost, "/subscription/checkout", `{"plan":"pro","billingPeriod":"monthly"}`},
	{http.MethodPost, "/subscription/cancel", ""},
	{http.MethodPost, "/subscription/resume", ""},
}

// US-209 (Gateway): владелец читает подписку — пробный период с
// границами; организация — из токена; поля оплаты отсутствуют.
func TestGetSubscription_Owner(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user := uuid.New(), uuid.New()
	start := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	e.tenants.EXPECT().GetSubscription(mock.Anything, tenantport.GetSubscriptionRequest{TenantID: tenant}).
		Return(tenantport.GetSubscriptionResponse{Subscription: tenantport.SubscriptionInfo{
			SubscriptionID: tenant, TenantID: tenant, Plan: tenantport.PlanTrial, Status: tenantport.SubscriptionTrial,
			PeriodStart: start, PeriodEnd: start.Add(14 * 24 * time.Hour),
		}}, nil).Once()
	status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/subscription", e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"id":"`+tenant.String()+`","plan":"trial","status":"trial",
		"periodStart":"2026-10-01T09:00:00Z","periodEnd":"2026-10-15T09:00:00Z"}`, string(body))

	// Период не определён (адрес владельца не подтверждён) — null.
	e.tenants.EXPECT().GetSubscription(mock.Anything, mock.Anything).Return(tenantport.GetSubscriptionResponse{
		Subscription: tenantport.SubscriptionInfo{SubscriptionID: tenant, TenantID: tenant, Plan: tenantport.PlanTrial,
			Status: tenantport.SubscriptionTrial},
	}, nil).Once()
	status, _, body = e.get(t, "/api/v1/organizations/"+tenant.String()+"/subscription", e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"id":"`+tenant.String()+`","plan":"trial","status":"trial","periodStart":null,"periodEnd":null}`, string(body))
}

// US-209: «Given у меня роль Admin, When я открываю раздел подписки, Then
// операции изменения недоступны и попытка вызова отклоняется». Admin,
// Operator и Viewer получают 403 и на чтение, и на каждую изменяющую
// операцию; порт не вызывается.
func TestSubscription_OnlyOwner(t *testing.T) {
	t.Parallel()
	for _, role := range []authz.OrgRole{authz.OrgAdmin, authz.OrgOperator, authz.OrgViewer} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.role(role)
			tenant, user := uuid.New(), uuid.New()
			base := "/api/v1/organizations/" + tenant.String()
			token := e.idp.Token(t, user, tenant)
			status, _, body := e.get(t, base+"/subscription", token)
			assert.Equal(t, http.StatusForbidden, status, string(body))
			for _, op := range subscriptionChanges {
				status, _, body := e.do(t, op.method, base+op.suffix, token, op.body)
				assert.Equal(t, http.StatusForbidden, status, "%s %s: %s", op.method, op.suffix, body)
				assert.Equal(t, "https://api.alveola.ru/problems/forbidden", problemOf(t, body)["type"])
			}
		})
	}
}

// Владельцу изменяющие операции отвечают 404 нереализованной операции
// (до R3); ответ совпадает с ответом для чужой организации — и у
// владельца, и у администратора чужая организация — 404, а не 403.
func TestSubscription_ChangesNotImplementedForOwner(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, user := uuid.New(), uuid.New()
	token := e.idp.Token(t, user, tenant)
	foreign := "/api/v1/organizations/" + uuid.NewString()
	for _, op := range subscriptionChanges {
		status, _, body := e.do(t, op.method, "/api/v1/organizations/"+tenant.String()+op.suffix, token, op.body)
		assert.Equal(t, http.StatusNotFound, status, "%s %s: %s", op.method, op.suffix, body)
		fstatus, _, fbody := e.do(t, op.method, foreign+op.suffix, token, op.body)
		assert.Equal(t, http.StatusNotFound, fstatus, "чужая организация")
		assert.Equal(t, problemOf(t, fbody), problemOf(t, body), "%s %s", op.method, op.suffix)
	}
	status, _, _ := e.get(t, foreign+"/subscription", token)
	assert.Equal(t, http.StatusNotFound, status, "чтение подписки чужой организации")
}
