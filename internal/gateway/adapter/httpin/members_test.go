package httpin_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	tenantport "alveola/internal/tenant/port"
)

// Перечень участников доступен любой роли организации (organization.view):
// имя — если есть, курсор — как есть.
func TestListMembers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user, member := uuid.New(), uuid.New(), uuid.New()
	joined := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	e.tenants.EXPECT().ListMembers(mock.Anything, tenantport.ListMembersRequest{TenantID: tenant, Limit: 10}).
		Return(tenantport.ListMembersResponse{Members: []tenantport.MembershipInfo{
			{TenantID: tenant, UserID: user, Email: "owner@example.test", DisplayName: "Анна", Role: tenantport.RoleOwner,
				Status: tenantport.MemberStatusActive, JoinedAt: joined},
			{TenantID: tenant, UserID: member, Email: "viewer@example.test", Role: tenantport.RoleViewer,
				Status: tenantport.MemberStatusActive, JoinedAt: joined},
		}, NextCursor: "n"}, nil).Once()
	status, _, body := e.get(t, "/api/v1/organizations/"+tenant.String()+"/members?limit=10", e.idp.Token(t, member, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"items":[
		{"userId":"`+user.String()+`","email":"owner@example.test","displayName":"Анна","role":"owner","status":"active","joinedAt":"2026-10-01T09:00:00Z"},
		{"userId":"`+member.String()+`","email":"viewer@example.test","role":"viewer","status":"active","joinedAt":"2026-10-01T09:00:00Z"}
	],"nextCursor":"n"}`, string(body))
}

// US-211 (Gateway): владелец меняет роль участника — в порт уходят
// организация и меняющий из токена, участник — из пути; ответ — участник
// с новой ролью. Исключение — 204.
func TestUpdateMemberRoleAndRemove(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.owner()
	tenant, owner, member := uuid.New(), uuid.New(), uuid.New()
	path := "/api/v1/organizations/" + tenant.String() + "/members/" + member.String()
	e.tenants.EXPECT().AssignRole(mock.Anything, tenantport.AssignRoleRequest{
		TenantID: tenant, UserID: member, Role: tenantport.RoleAdmin, ChangedByUserID: owner,
	}).Return(tenantport.AssignRoleResponse{Membership: tenantport.MembershipInfo{
		TenantID: tenant, UserID: member, Email: "m@example.test", Role: tenantport.RoleAdmin, Status: tenantport.MemberStatusActive,
	}}, nil).Once()
	status, _, body := e.do(t, http.MethodPatch, path, e.idp.Token(t, owner, tenant), `{"role":"admin"}`)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"userId":"`+member.String()+`","email":"m@example.test","role":"admin","status":"active"}`, string(body))

	e.tenants.EXPECT().RemoveMember(mock.Anything, tenantport.RemoveMemberRequest{
		TenantID: tenant, UserID: member, RemovedByUserID: owner,
	}).Return(tenantport.RemoveMemberResponse{Removed: true}, nil).Once()
	status, _, body = e.do(t, http.MethodDelete, path, e.idp.Token(t, owner, tenant), "")
	assert.Equal(t, http.StatusNoContent, status, string(body))
}

// Права и отказы: Operator видит организацию, но ролями не управляет
// (403); чужая организация, неразбираемый и несуществующий участник —
// 404 с одним телом (FR-51); неизвестная роль — 422; роль Owner от
// администратора — 403 модуля.
func TestMembers_AccessAndErrors(t *testing.T) {
	t.Parallel()
	tenant, user := uuid.New(), uuid.New()
	path := "/api/v1/organizations/" + tenant.String() + "/members/"

	t.Run("оператор", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.role(authz.OrgOperator)
		status, _, _ := e.do(t, http.MethodPatch, path+uuid.NewString(), e.idp.Token(t, user, tenant), `{"role":"viewer"}`)
		assert.Equal(t, http.StatusForbidden, status)
		status, _, _ = e.do(t, http.MethodDelete, path+uuid.NewString(), e.idp.Token(t, user, tenant), "")
		assert.Equal(t, http.StatusForbidden, status)
	})
	t.Run("не найден", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.role(authz.OrgAdmin)
		foreign, _, fbody := e.do(t, http.MethodDelete, path+uuid.NewString(), e.idp.Token(t, user, uuid.New()), "")
		bad, _, bbody := e.do(t, http.MethodDelete, path+"не-идентификатор", e.idp.Token(t, user, tenant), "")
		e.tenants.EXPECT().RemoveMember(mock.Anything, mock.Anything).
			Return(tenantport.RemoveMemberResponse{}, apperr.Wrap(apperr.NotFound, assert.AnError)).Once()
		missing, _, mbody := e.do(t, http.MethodDelete, path+uuid.NewString(), e.idp.Token(t, user, tenant), "")
		for _, s := range []int{foreign, bad, missing} {
			assert.Equal(t, http.StatusNotFound, s)
		}
		assert.Equal(t, problemOf(t, fbody), problemOf(t, mbody))
		assert.Equal(t, problemOf(t, fbody), problemOf(t, bbody))
	})
	t.Run("роль", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.role(authz.OrgAdmin)
		status, _, body := e.do(t, http.MethodPatch, path+uuid.NewString(), e.idp.Token(t, user, tenant), `{"role":"god"}`)
		assert.Equal(t, http.StatusUnprocessableEntity, status, string(body))
		e.tenants.EXPECT().AssignRole(mock.Anything, mock.Anything).RunAndReturn(
			func(_ context.Context, req tenantport.AssignRoleRequest) (tenantport.AssignRoleResponse, error) {
				assert.Equal(t, tenantport.RoleOwner, req.Role)
				return tenantport.AssignRoleResponse{}, apperr.Wrap(apperr.Forbidden, assert.AnError)
			}).Once()
		status, _, _ = e.do(t, http.MethodPatch, path+uuid.NewString(), e.idp.Token(t, user, tenant), `{"role":"owner"}`)
		assert.Equal(t, http.StatusForbidden, status, "роль Owner назначает только владелец")
	})
}
