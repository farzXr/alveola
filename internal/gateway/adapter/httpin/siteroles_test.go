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

// FR-55 (Gateway): владелец выдаёт роль на площадке — 200 с выданной
// ролью, автор — из токена; перечень ролей площадки — страница с адресом и
// следующим курсором; отзыв — 204.
func TestSiteRoles_GrantListRevoke(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	e.siteFound()
	tenant, owner, site, user, grant := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	token := e.idp.Token(t, owner, tenant)
	at := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	info := tenantport.SiteRoleGrantInfo{GrantID: grant, TenantID: tenant, UserID: user, SiteID: site,
		Role: tenantport.SiteRoleAdmin, GrantedByUserID: owner, GrantedAt: at}
	e.tenants.EXPECT().GrantSiteRole(mock.Anything, tenantport.GrantSiteRoleRequest{TenantID: tenant, UserID: user,
		SiteID: site, Role: tenantport.SiteRoleAdmin, GrantedByUserID: owner}).
		Return(tenantport.GrantSiteRoleResponse{Grant: info}, nil).Once()
	listed := info
	listed.Email = "engineer@example.test"
	e.tenants.EXPECT().ListSiteRoles(mock.Anything, tenantport.ListSiteRolesRequest{TenantID: tenant, SiteID: site,
		Page: tenantport.PageRequest{Limit: 1}}).
		Return(tenantport.ListSiteRolesResponse{Grants: []tenantport.SiteRoleGrantInfo{listed},
			Page: tenantport.PageResponse{NextCursor: "next"}}, nil).Once()
	e.tenants.EXPECT().RevokeSiteRole(mock.Anything, tenantport.RevokeSiteRoleRequest{TenantID: tenant, UserID: user,
		SiteID: site, RevokedByUserID: owner}).Return(tenantport.RevokeSiteRoleResponse{Revoked: true}, nil).Once()

	path := "/api/v1/organizations/" + tenant.String() + "/sites/" + site.String() + "/members"
	status, _, body := e.do(t, http.MethodPut, path+"/"+user.String(), token, `{"role":"admin"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"userId":"`+user.String()+`","siteId":"`+site.String()+`","role":"admin",
		"grantedByUserId":"`+owner.String()+`","grantedAt":"2026-10-05T09:00:00Z"}`, string(body))

	status, _, body = e.get(t, path+"?limit=1", token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"items":[{"userId":"`+user.String()+`","siteId":"`+site.String()+`","role":"admin",
		"email":"engineer@example.test","grantedByUserId":"`+owner.String()+`","grantedAt":"2026-10-05T09:00:00Z"}],
		"nextCursor":"next"}`, string(body))

	status, _, body = e.do(t, http.MethodDelete, path+"/"+user.String(), token, "")
	assert.Equal(t, http.StatusNoContent, status, string(body))
}

// FR-60 и Р-5 (Gateway): роль owner на площадку — 400 с пояснением,
// неизвестная роль — 422 /role, порт не вызывается; выдавать роли может
// только роль уровня организации с правом administer — Admin площадки
// получает 404 (организация целиком не в его области действия), Viewer
// организации — 403.
func TestGrantSiteRole_Rejections(t *testing.T) {
	t.Parallel()
	tenant, site, user := uuid.New(), uuid.New(), uuid.New()
	path := "/api/v1/organizations/" + tenant.String() + "/sites/" + site.String() + "/members/" + user.String()

	e := newEnv(t)
	e.owner()
	token := e.idp.Token(t, uuid.New(), tenant)
	status, _, body := e.do(t, http.MethodPut, path, token, `{"role":"owner"}`)
	require.Equal(t, http.StatusBadRequest, status, string(body))
	p := problemOf(t, body)
	assert.Equal(t, "https://api.alveola.ru/problems/bad-request", p["type"])
	assert.Equal(t, "Роль владельца назначается только на уровне организации.", p["detail"])
	status, _, body = e.do(t, http.MethodPut, path, token, `{"role":"superuser"}`)
	require.Equal(t, http.StatusUnprocessableEntity, status, string(body))
	assert.Contains(t, string(body), `"pointer":"/role"`)

	siteAdmin := newEnv(t)
	siteAdmin.roles.EXPECT().Roles(mock.Anything, tenant, mock.Anything).
		Return(authz.Roles{Sites: map[uuid.UUID]authz.SiteRole{site: authz.SiteAdmin}}, nil).Maybe()
	status, _, body = siteAdmin.do(t, http.MethodPut, path, siteAdmin.idp.Token(t, uuid.New(), tenant), `{"role":"viewer"}`)
	assert.Equal(t, http.StatusNotFound, status, "Admin площадки ролей не выдаёт: %s", body)

	viewer := newEnv(t)
	viewer.role(authz.OrgViewer)
	status, _, body = viewer.do(t, http.MethodPut, path, viewer.idp.Token(t, uuid.New(), tenant), `{"role":"viewer"}`)
	assert.Equal(t, http.StatusForbidden, status, string(body))
}

// listSiteRoles требует site.administer: Admin площадки видит роли своей
// площадки, Viewer площадки получает 403, площадка вне области — 404.
func TestListSiteRoles_SiteAdministers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.siteFound()
	tenant, mine, viewed, foreign := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	e.roles.EXPECT().Roles(mock.Anything, tenant, mock.Anything).Return(authz.Roles{
		Sites: map[uuid.UUID]authz.SiteRole{mine: authz.SiteAdmin, viewed: authz.SiteViewer}}, nil).Maybe()
	e.tenants.EXPECT().ListSiteRoles(mock.Anything, mock.MatchedBy(func(r tenantport.ListSiteRolesRequest) bool {
		return r.SiteID == mine
	})).Return(tenantport.ListSiteRolesResponse{Grants: []tenantport.SiteRoleGrantInfo{}}, nil).Once()
	token := e.idp.Token(t, uuid.New(), tenant)
	base := "/api/v1/organizations/" + tenant.String() + "/sites/"

	status, _, body := e.get(t, base+mine.String()+"/members", token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"items":[]}`, string(body))
	status, _, _ = e.get(t, base+viewed.String()+"/members", token)
	assert.Equal(t, http.StatusForbidden, status)
	status, _, _ = e.get(t, base+foreign.String()+"/members", token)
	assert.Equal(t, http.StatusNotFound, status)
}

// PATCH участника с ролью none — пустая роль порта; ответ без поля role
// (участник только с ролями на площадках, контракт 1.3.24).
func TestUpdateMemberRole_None(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, owner, user := uuid.New(), uuid.New(), uuid.New()
	e.tenants.EXPECT().AssignRole(mock.Anything, tenantport.AssignRoleRequest{TenantID: tenant, UserID: user,
		ChangedByUserID: owner}).Return(tenantport.AssignRoleResponse{Membership: tenantport.MembershipInfo{
		TenantID: tenant, UserID: user, Email: "engineer@example.test", Status: tenantport.MemberStatusActive}}, nil).Once()
	status, _, body := e.do(t, http.MethodPatch, "/api/v1/organizations/"+tenant.String()+"/members/"+user.String(),
		e.idp.Token(t, owner, tenant), `{"role":"none"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"userId":"`+user.String()+`","email":"engineer@example.test","status":"active"}`, string(body))
}
