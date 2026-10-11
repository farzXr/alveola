package httpin_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

// US-202 (Gateway): отчёт об использовании доступен любой роли
// организации (organization.view); предупреждение — ресурсы на 80 % и
// выше: устройства 8 из 10 (порог), пользователи 5 из 5 (исчерпан);
// площадки 0 из 1 — без предупреждения.
func TestGetUsage_Warnings(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user := uuid.New(), uuid.New()
	e.tenants.EXPECT().GetUsageReport(mock.Anything, tenantport.GetUsageReportRequest{TenantID: tenant}).
		Return(tenantport.GetUsageReportResponse{Usage: tenantport.UsageReport{
			TenantID:               tenant,
			Plan:                   tenantport.PlanBasic,
			Devices:                tenantport.Usage{Resource: tenantport.QuotaDevices, Current: 8, Limit: 10},
			Users:                  tenantport.Usage{Resource: tenantport.QuotaUsers, Current: 5, Limit: 5},
			PendingInvitations:     2,
			Sites:                  tenantport.Usage{Resource: tenantport.QuotaSites, Current: 0, Limit: 1},
			RulesPerDeviceLimit:    3,
			MaxRulesOnSingleDevice: 2,
			TotalRuleCount:         5,
			HistoryRetentionDays:   90,
		}}, nil).Once()
	status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/usage", e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"plan":"basic","deviceCount":8,"deviceLimit":10,"userCount":5,"userLimit":5,
		"pendingInvitationCount":2,"siteCount":0,"siteLimit":1,"rulesPerDeviceLimit":3,"historyRetentionDays":90,
		"maxRulesOnSingleDevice":2,"totalRuleCount":5,
		"limitsOverridden":false,"warnings":[
			{"resource":"devices","current":8,"limit":10,"utilization":0.8,"exhausted":false},
			{"resource":"users","current":5,"limit":5,"utilization":1,"exhausted":true}
		]}`, string(body))
}

// Ниже порога предупреждений нет — пустой перечень, а не отсутствие
// поля; чужая организация и не участник — 404 с одним телом (FR-51).
func TestGetUsage_NoWarningsAndNotFound(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, user := uuid.New(), uuid.New()
	e.roles.EXPECT().Roles(mock.Anything, tenant, user).Return(authz.Roles{Org: authz.OrgOwner}, nil).Once()
	e.tenants.EXPECT().GetUsageReport(mock.Anything, mock.Anything).Return(tenantport.GetUsageReportResponse{
		Usage: tenantport.UsageReport{TenantID: tenant, Plan: tenantport.PlanTrial,
			Devices: tenantport.Usage{Resource: tenantport.QuotaDevices, Current: 3, Limit: 5},
			Users:   tenantport.Usage{Resource: tenantport.QuotaUsers, Current: 1, Limit: 3},
			Sites:   tenantport.Usage{Resource: tenantport.QuotaSites, Limit: 1}},
	}, nil).Once()
	status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/usage", e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), `"warnings":[]`)

	foreign, _, fbody := e.get(t, "/api/v1/organizations/"+uuid.NewString()+"/usage", e.idp.Token(t, user, tenant))
	stranger := uuid.New()
	e.roles.EXPECT().Roles(mock.Anything, tenant, stranger).Return(authz.Roles{}, nil).Once()
	notMember, _, nbody := e.get(t, "/api/v1/organizations/"+tenant.String()+"/usage", e.idp.Token(t, stranger, tenant))
	assert.Equal(t, http.StatusNotFound, foreign)
	assert.Equal(t, http.StatusNotFound, notMember)
	assert.Equal(t, problemOf(t, fbody), problemOf(t, nbody))
}
