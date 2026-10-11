//go:build integration

package app_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/tenant/port"
)

// Признак revoked события tenant.member.changed (R1.3.11) — только у
// изменений, сужающих права: по нему Gateway измеряет окно отзыва.
// Выдача и повышение — false; понижение и снятие роли организации,
// понижение и отзыв роли на площадке, исключение — true.
func TestMemberChanged_RevokedFlag(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)
	site := createSite(t, e, tn.TenantID, "Корпус А")
	user := join(t, e, tn.TenantID, owner, "engineer@example.test", port.RoleViewer)
	grant := func(role port.SiteRole) {
		_, err := e.svc.GrantSiteRole(ctx, port.GrantSiteRoleRequest{TenantID: tn.TenantID, UserID: user,
			SiteID: site.SiteID, Role: role, GrantedByUserID: owner})
		require.NoError(t, err)
	}
	assign := func(role port.OrgRole) {
		_, err := e.svc.AssignRole(ctx, port.AssignRoleRequest{TenantID: tn.TenantID, UserID: user, Role: role,
			ChangedByUserID: owner})
		require.NoError(t, err)
	}
	grant(port.SiteRoleAdmin)
	grant(port.SiteRoleViewer)
	_, err := e.svc.RevokeSiteRole(ctx, port.RevokeSiteRoleRequest{TenantID: tn.TenantID, UserID: user,
		SiteID: site.SiteID, RevokedByUserID: owner})
	require.NoError(t, err)
	assign(port.RoleAdmin)
	assign("")
	_, err = e.svc.RemoveMember(ctx, port.RemoveMemberRequest{TenantID: tn.TenantID, UserID: user, RemovedByUserID: owner})
	require.NoError(t, err)

	var got []bool
	for _, ev := range memberEvents(t, e, user)[1:] { // [0] — вступление
		got = append(got, ev.Revoked)
	}
	assert.Equal(t, []bool{false, true, true, false, true, true}, got,
		"выдача admin, понижение до viewer, отзыв, повышение до admin, снятие роли, исключение")
}
