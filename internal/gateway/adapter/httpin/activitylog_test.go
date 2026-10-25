package httpin_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	adminport "alveola/internal/admin/port"
	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

// US-705, TC-FR35a-01 (Gateway): владелец организации на тарифе Pro видит
// журнал действий — субъект (участник с именем либо автоматика), вид
// действия в записи контракта, объект, площадка, код основания, время;
// отбор по пользователю, виду действия и интервалу передаётся порту;
// исключённый участник — без имени.
func TestListActivityLog_Owner(t *testing.T) {
	t.Parallel()
	e := newEnvPlan(t, tenantport.PlanPro)
	e.owner()
	tenant, user, member, gone, site := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	at := from.Add(time.Hour)
	e.activity.EXPECT().QueryActivityLog(mock.Anything, adminport.QueryActivityLogRequest{TenantID: tenant,
		Actions: []adminport.ActivityAction{adminport.ActivitySiteRoleGranted}, ActorUserID: member,
		Range: adminport.TimeRange{From: from, To: to}, Page: adminport.PageRequest{Cursor: "c1", Limit: 2}}).
		Return(adminport.QueryActivityLogResponse{Entries: []adminport.ActivityLogEntry{
			{ID: uuid.New(), TenantID: tenant, ActorType: adminport.ActivityActorUser, ActorID: member.String(),
				Action: adminport.ActivitySiteRoleGranted, TargetType: adminport.TargetMember, TargetID: gone.String(),
				SiteID: site, OccurredAt: at},
			{ID: uuid.New(), TenantID: tenant, ActorType: adminport.ActivityActorUser, ActorID: gone.String(),
				Action: adminport.ActivitySiteRoleGranted, TargetType: adminport.TargetMember, TargetID: member.String(),
				SiteID: site, OccurredAt: at.Add(-time.Minute)},
		}, Page: adminport.PageResponse{NextCursor: "c2"}}, nil).Once()
	e.tenants.EXPECT().ListMembers(mock.Anything, tenantport.ListMembersRequest{TenantID: tenant, Limit: 200}).
		Return(tenantport.ListMembersResponse{Members: []tenantport.MembershipInfo{
			{TenantID: tenant, UserID: member, DisplayName: "Анна"}}}, nil).Once()

	status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/audit-log?actorUserId="+member.String()+
		"&action=site_role.granted&from=2026-10-01T00:00:00Z&to=2026-10-02T00:00:00Z&cursor=c1&limit=2",
		e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	var page struct {
		Items []struct {
			ActorType        string  `json:"actorType"`
			ActorID          string  `json:"actorId"`
			ActorDisplayName *string `json:"actorDisplayName"`
			Action           string  `json:"action"`
			TargetType       string  `json:"targetType"`
			SiteID           string  `json:"siteId"`
		} `json:"items"`
		NextCursor string `json:"nextCursor"`
	}
	require.NoError(t, json.Unmarshal(body, &page))
	require.Len(t, page.Items, 2)
	assert.Equal(t, "c2", page.NextCursor)
	assert.Equal(t, "user", page.Items[0].ActorType)
	assert.Equal(t, "site_role.granted", page.Items[0].Action)
	assert.Equal(t, "member", page.Items[0].TargetType)
	assert.Equal(t, site.String(), page.Items[0].SiteID)
	require.NotNil(t, page.Items[0].ActorDisplayName)
	assert.Equal(t, "Анна", *page.Items[0].ActorDisplayName)
	assert.Equal(t, gone.String(), page.Items[1].ActorID)
	assert.Nil(t, page.Items[1].ActorDisplayName, "исключённый участник — без имени")
}

// Действие автоматики — actorType system с именем процесса; перечень
// участников не читается, если на странице нет действий пользователей.
func TestListActivityLog_System(t *testing.T) {
	t.Parallel()
	e := newEnvPlan(t, tenantport.PlanEnterprise)
	e.owner()
	tenant, user := uuid.New(), uuid.New()
	e.activity.EXPECT().QueryActivityLog(mock.Anything, mock.Anything).Return(adminport.QueryActivityLogResponse{
		Entries: []adminport.ActivityLogEntry{{ID: uuid.New(), TenantID: tenant, ActorType: adminport.ActivityActorSystem,
			ActorID: "monitoring", Action: adminport.ActivityAlertResolved, TargetType: adminport.TargetAlert,
			TargetID: uuid.NewString(), ReasonCode: "VALUE_NORMALIZED", OccurredAt: time.Now().UTC()}},
	}, nil).Once()

	status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/audit-log", e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), `"actorType":"system"`)
	assert.Contains(t, string(body), `"actorId":"monitoring"`)
	assert.Contains(t, string(body), `"action":"alert.resolved"`)
	assert.Contains(t, string(body), `"reasonCode":"VALUE_NORMALIZED"`)
	assert.NotContains(t, string(body), "actorDisplayName")
}

// TC-FR35a-03 (Gateway): журнал — только владельцу (SA/10; право
// organization.manage_billing): администратору — 403; на тарифах Trial и
// Basic — 403 plan-feature-unavailable, порт журнала не вызывается;
// неизвестный вид действия — 400.
func TestListActivityLog_Refusals(t *testing.T) {
	t.Parallel()
	t.Run("администратор", func(t *testing.T) {
		t.Parallel()
		e := newEnvPlan(t, tenantport.PlanPro)
		e.role(authz.OrgAdmin)
		tenant := uuid.New()
		status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/audit-log", e.idp.Token(t, uuid.New(), tenant))
		assert.Equal(t, http.StatusForbidden, status, string(body))
		assert.NotContains(t, string(body), "plan-feature-unavailable")
	})
	for _, plan := range []tenantport.Plan{tenantport.PlanTrial, tenantport.PlanBasic} {
		t.Run(string(plan), func(t *testing.T) {
			t.Parallel()
			e := newEnvPlan(t, plan)
			e.owner()
			tenant := uuid.New()
			status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/audit-log", e.idp.Token(t, uuid.New(), tenant))
			assert.Equal(t, http.StatusForbidden, status, string(body))
			assert.Contains(t, string(body), "plan-feature-unavailable")
		})
	}
	t.Run("неизвестный вид действия", func(t *testing.T) {
		t.Parallel()
		e := newEnvPlan(t, tenantport.PlanPro)
		e.owner()
		tenant := uuid.New()
		status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/audit-log?action=device.stolen",
			e.idp.Token(t, uuid.New(), tenant))
		assert.Equal(t, http.StatusBadRequest, status, string(body))
	})
}
