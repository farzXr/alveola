//go:build integration

package app_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/tenant/port"
)

// siteRolePayload — тело записи RELATION выдачи роли role пользователю
// user на площадке site: удаление всех его отношений с площадкой и запись
// новой роли одной записью ключа SiteRoleKey.
func siteRolePayload(site, user uuid.UUID, role string) string {
	return `{"delete":{"entity_type":"site","entity_ids":["` + site.String() + `"],"subject_type":"user",
	  "subject_ids":["` + user.String() + `"]},
	  "write":{"entity":{"type":"site","id":"` + site.String() + `"},"relation":"` + role + `",
	  "subject":{"type":"user","id":"` + user.String() + `"}}}`
}

// siteRoleRemoval — тело записи RELATION удаления роли пользователя на
// площадке.
func siteRoleRemoval(site, user uuid.UUID) string {
	return `{"delete":{"entity_type":"site","entity_ids":["` + site.String() + `"],"subject_type":"user",
	  "subject_ids":["` + user.String() + `"]}}`
}

// FR-55, FR-60, US-207 (уровень модуля): Owner выдаёт участнику роль на
// площадке — строка, отношение site:S#admin@user:U с ключом пары
// «площадка, пользователь» и событие SITE_ROLES_CHANGED в одной
// транзакции; повторная выдача другой роли заменяет её (одна роль на
// площадке), той же — без записей; роль owner — Invalid (FR-60), чужой
// участник или площадка — NotFound; отзыв — приоритетное удаление
// отношения.
func TestGrantSiteRole_ReplaceRevoke(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)
	site := createSite(t, e, tn.TenantID, "Корпус А")
	user := join(t, e, tn.TenantID, owner, "engineer@example.test", port.RoleViewer)
	admin := adminConn(t, e)

	resp, err := e.svc.GrantSiteRole(ctx, port.GrantSiteRoleRequest{
		TenantID: tn.TenantID, UserID: user, SiteID: site.SiteID, Role: port.SiteRoleAdmin, GrantedByUserID: owner})
	require.NoError(t, err)
	assert.Equal(t, port.SiteRoleAdmin, resp.Grant.Role)
	assert.Equal(t, owner, resp.Grant.GrantedByUserID, "автор выдачи фиксируется (FR-55)")
	assert.Equal(t, byte(7), byte(resp.Grant.GrantID.Version()))
	key := relation.SiteRoleKey(site.SiteID, user)
	assertRelation(t, admin, tn.TenantID, key, "WRITE", siteRolePayload(site.SiteID, user, "admin"))
	events := memberEvents(t, e, user)
	last := events[len(events)-1]
	assert.Equal(t, port.MemberSiteRolesChanged, last.ChangeKind)
	assert.Equal(t, port.RoleViewer, last.OrgRole)
	require.NotNil(t, last.PreviousOrgRole)
	assert.Equal(t, port.RoleViewer, *last.PreviousOrgRole, "роль организации не меняется")

	// Та же роль — без новой записи; другая — замена той же строкой.
	var before int
	require.NoError(t, admin.QueryRow(ctx, `SELECT count(*) FROM tenants.outbox WHERE relation_key = $1`, key).Scan(&before))
	_, err = e.svc.GrantSiteRole(ctx, port.GrantSiteRoleRequest{
		TenantID: tn.TenantID, UserID: user, SiteID: site.SiteID, Role: port.SiteRoleAdmin, GrantedByUserID: owner})
	require.NoError(t, err)
	var after int
	require.NoError(t, admin.QueryRow(ctx, `SELECT count(*) FROM tenants.outbox WHERE relation_key = $1`, key).Scan(&after))
	assert.Equal(t, before, after, "повтор той же роли идемпотентен")
	replaced, err := e.svc.GrantSiteRole(ctx, port.GrantSiteRoleRequest{
		TenantID: tn.TenantID, UserID: user, SiteID: site.SiteID, Role: port.SiteRoleViewer, GrantedByUserID: owner})
	require.NoError(t, err)
	assert.Equal(t, resp.Grant.GrantID, replaced.Grant.GrantID, "замена — та же строка, а не вторая роль")
	assertRelation(t, admin, tn.TenantID, key, "WRITE", siteRolePayload(site.SiteID, user, "viewer"))
	var rows int
	require.NoError(t, admin.QueryRow(ctx, `SELECT count(*) FROM tenants.user_site_roles WHERE user_id = $1`, user).Scan(&rows))
	assert.Equal(t, 1, rows)

	// FR-60 и неразличимость чужого.
	_, err = e.svc.GrantSiteRole(ctx, port.GrantSiteRoleRequest{
		TenantID: tn.TenantID, UserID: user, SiteID: site.SiteID, Role: port.SiteRole("OWNER"), GrantedByUserID: owner})
	require.True(t, apperr.Is(err, apperr.Invalid), "OWNER на площадку: %v", err)
	assert.Equal(t, "/role", apperr.ViolationsOf(err)[0].Pointer)
	other := register(t, e, uuid.New())
	foreignSite := createSite(t, e, other.TenantID, "Чужой корпус")
	for _, req := range []port.GrantSiteRoleRequest{
		{TenantID: tn.TenantID, UserID: user, SiteID: foreignSite.SiteID, Role: port.SiteRoleViewer, GrantedByUserID: owner},
		{TenantID: tn.TenantID, UserID: uuid.New(), SiteID: site.SiteID, Role: port.SiteRoleViewer, GrantedByUserID: owner},
		{TenantID: other.TenantID, UserID: user, SiteID: foreignSite.SiteID, Role: port.SiteRoleViewer, GrantedByUserID: owner},
	} {
		_, err = e.svc.GrantSiteRole(ctx, req)
		assert.True(t, apperr.Is(err, apperr.NotFound), "чужой участник или площадка: %v", err)
	}

	// Отзыв.
	_, err = e.svc.RevokeSiteRole(ctx, port.RevokeSiteRoleRequest{TenantID: tn.TenantID, UserID: user,
		SiteID: site.SiteID, RevokedByUserID: owner})
	require.NoError(t, err)
	assertRelation(t, admin, tn.TenantID, key, "DELETE", siteRoleRemoval(site.SiteID, user))
	var priority int16
	require.NoError(t, admin.QueryRow(ctx, `
		SELECT priority FROM tenants.outbox WHERE relation_key = $1 ORDER BY seq DESC LIMIT 1`, key).Scan(&priority))
	assert.Equal(t, relation.PriorityRevoke, priority, "отзыв публикуется приоритетно")
	_, err = e.svc.RevokeSiteRole(ctx, port.RevokeSiteRoleRequest{TenantID: tn.TenantID, UserID: user,
		SiteID: site.SiteID, RevokedByUserID: owner})
	assert.True(t, apperr.Is(err, apperr.NotFound), "роли уже нет: %v", err)
}

// FR-56 (источник ролей встроенной реализации): RoleSource отдаёт роль
// организации и роли на площадках; участник без роли уровня организации
// (AssignRole с пустой ролью, R1.3.6) видит только свою площадку и не
// видит организацию целиком; область действия для отображения — те же
// роли.
func TestSiteRoles_RoleSourceAndScope(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)
	setSiteLimit(t, e, tn.TenantID, 2)
	a := createSite(t, e, tn.TenantID, "Корпус А")
	b := createSite(t, e, tn.TenantID, "Корпус Б")
	user := join(t, e, tn.TenantID, owner, "engineer@example.test", port.RoleViewer)
	for site, role := range map[uuid.UUID]port.SiteRole{a.SiteID: port.SiteRoleAdmin, b.SiteID: port.SiteRoleViewer} {
		_, err := e.svc.GrantSiteRole(ctx, port.GrantSiteRoleRequest{
			TenantID: tn.TenantID, UserID: user, SiteID: site, Role: role, GrantedByUserID: owner})
		require.NoError(t, err)
	}

	// Снять роль уровня организации — отношения с организацией удаляются.
	m, err := e.svc.AssignRole(ctx, port.AssignRoleRequest{TenantID: tn.TenantID, UserID: user, ChangedByUserID: owner})
	require.NoError(t, err)
	assert.Empty(t, m.Membership.Role)
	assertRelation(t, adminConn(t, e), tn.TenantID, relation.OrgRoleKey(tn.TenantID, user), "DELETE",
		`{"delete":{"entity_type":"organization","entity_ids":["`+tn.TenantID.String()+`"],"subject_type":"user",
		  "subject_ids":["`+user.String()+`"]}}`)

	roles, err := e.svc.RoleSource().Roles(ctx, tn.TenantID, user)
	require.NoError(t, err)
	assert.Empty(t, roles.Org)
	assert.Equal(t, map[uuid.UUID]authz.SiteRole{a.SiteID: authz.SiteAdmin, b.SiteID: authz.SiteViewer}, roles.Sites)

	emb := authz.NewEmbedded(e.svc.RoleSource(), authz.Locators{Site: e.svc.SiteLocator()})
	subj := authz.Subject{TenantID: tn.TenantID, UserID: user}
	require.NoError(t, authz.Require(ctx, emb, subj, authz.PermAdminister, authz.Site(a.SiteID)))
	err = authz.Require(ctx, emb, subj, authz.PermAdminister, authz.Site(b.SiteID))
	assert.True(t, apperr.Is(err, apperr.Forbidden), "площадка Б видна, но только для чтения (US-208): %v", err)
	err = authz.Require(ctx, emb, subj, authz.PermView, authz.Organization(tn.TenantID))
	assert.True(t, apperr.Is(err, apperr.NotFound), "организация целиком не в области действия: %v", err)
	scope, err := emb.AccessibleSites(ctx, subj, authz.PermView)
	require.NoError(t, err)
	assert.False(t, scope.OrgWide)
	assert.ElementsMatch(t, []uuid.UUID{a.SiteID, b.SiteID}, scope.SiteIDs)

	eff, err := e.svc.GetEffectiveScope(ctx, port.GetEffectiveScopeRequest{TenantID: tn.TenantID, UserID: user})
	require.NoError(t, err)
	assert.False(t, eff.Scope.OrgWide)
	assert.Empty(t, eff.Scope.OrgRole)
	require.Len(t, eff.Scope.SiteGrants, 2)

	members, err := e.svc.ListMembers(ctx, port.ListMembersRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	require.Len(t, members.Members, 2, "участник без роли организации остаётся участником")
}

// Перечень ролей площадки: страницы в порядке выдачи с адресами
// участников; роли пользователя по всем площадкам; ровно одно из
// площадки и пользователя.
func TestListSiteRoles_Pages(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)
	setUserLimit(t, e, tn.TenantID, 10, 24*time.Hour)
	site := createSite(t, e, tn.TenantID, "Корпус А")
	var users []uuid.UUID
	for _, email := range []string{"a@example.test", "b@example.test", "c@example.test"} {
		u := join(t, e, tn.TenantID, owner, email, port.RoleViewer)
		e.clock.Advance(time.Second)
		_, err := e.svc.GrantSiteRole(ctx, port.GrantSiteRoleRequest{
			TenantID: tn.TenantID, UserID: u, SiteID: site.SiteID, Role: port.SiteRoleOperator, GrantedByUserID: owner})
		require.NoError(t, err)
		users = append(users, u)
	}

	first, err := e.svc.ListSiteRoles(ctx, port.ListSiteRolesRequest{TenantID: tn.TenantID, SiteID: site.SiteID,
		Page: port.PageRequest{Limit: 2}})
	require.NoError(t, err)
	require.Len(t, first.Grants, 2)
	assert.Equal(t, "a@example.test", first.Grants[0].Email)
	assert.Equal(t, users[0], first.Grants[0].UserID)
	require.NotEmpty(t, first.Page.NextCursor)
	second, err := e.svc.ListSiteRoles(ctx, port.ListSiteRolesRequest{TenantID: tn.TenantID, SiteID: site.SiteID,
		Page: port.PageRequest{Limit: 2, Cursor: first.Page.NextCursor}})
	require.NoError(t, err)
	require.Len(t, second.Grants, 1)
	assert.Equal(t, users[2], second.Grants[0].UserID)
	assert.Empty(t, second.Page.NextCursor)

	mine, err := e.svc.ListSiteRoles(ctx, port.ListSiteRolesRequest{TenantID: tn.TenantID, UserID: users[1]})
	require.NoError(t, err)
	require.Len(t, mine.Grants, 1)
	assert.Equal(t, site.SiteID, mine.Grants[0].SiteID)

	_, err = e.svc.ListSiteRoles(ctx, port.ListSiteRolesRequest{TenantID: tn.TenantID})
	assert.True(t, apperr.Is(err, apperr.Invalid))
	_, err = e.svc.ListSiteRoles(ctx, port.ListSiteRolesRequest{TenantID: tn.TenantID, SiteID: uuid.New()})
	assert.True(t, apperr.Is(err, apperr.NotFound))
}

// 10e/08, removeFlow, шаг 4 (сверка R0.10.6, G3-30) и FR-59: исключение
// участника удаляет его роли на площадках, удаление площадки — роли на
// ней; удаление отношений — по ключу каждой роли, а не только общим
// удалением, иначе ожидающая выдача прошла бы после него.
func TestSiteRoles_RemovedWithMemberAndSite(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)
	setSiteLimit(t, e, tn.TenantID, 2)
	a := createSite(t, e, tn.TenantID, "Корпус А")
	b := createSite(t, e, tn.TenantID, "Корпус Б")
	leaving := join(t, e, tn.TenantID, owner, "leaving@example.test", port.RoleViewer)
	staying := join(t, e, tn.TenantID, owner, "staying@example.test", port.RoleViewer)
	for _, u := range []uuid.UUID{leaving, staying} {
		for _, s := range []uuid.UUID{a.SiteID, b.SiteID} {
			_, err := e.svc.GrantSiteRole(ctx, port.GrantSiteRoleRequest{
				TenantID: tn.TenantID, UserID: u, SiteID: s, Role: port.SiteRoleViewer, GrantedByUserID: owner})
			require.NoError(t, err)
		}
	}
	admin := adminConn(t, e)

	_, err := e.svc.RemoveMember(ctx, port.RemoveMemberRequest{TenantID: tn.TenantID, UserID: leaving, RemovedByUserID: owner})
	require.NoError(t, err)
	for _, s := range []uuid.UUID{a.SiteID, b.SiteID} {
		assertRelation(t, admin, tn.TenantID, relation.SiteRoleKey(s, leaving), "DELETE", siteRoleRemoval(s, leaving))
	}
	var n int
	require.NoError(t, admin.QueryRow(ctx, `SELECT count(*) FROM tenants.user_site_roles WHERE user_id = $1`, leaving).Scan(&n))
	assert.Zero(t, n, "повторно приглашённый не вернётся со старыми правами")

	_, err = e.svc.DeleteSite(ctx, port.DeleteSiteRequest{TenantID: tn.TenantID, SiteID: a.SiteID, DeletedByUserID: owner})
	require.NoError(t, err)
	assertRelation(t, admin, tn.TenantID, relation.SiteRoleKey(a.SiteID, staying), "DELETE", siteRoleRemoval(a.SiteID, staying))
	require.NoError(t, admin.QueryRow(ctx, `SELECT count(*) FROM tenants.user_site_roles WHERE user_id = $1`, staying).Scan(&n))
	assert.Equal(t, 1, n, "роль на другой площадке остаётся")
	events := memberEvents(t, e, staying)
	assert.Equal(t, port.MemberSiteRolesChanged, events[len(events)-1].ChangeKind, "кэш решений участника сбрасывается")
}

// Ограничения таблицы — второй рубеж за прикладным слоем: OWNER на
// площадке и роль на площадке чужой организации база не принимает.
func TestUserSiteRolesTable_Constraints(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	owner := uuid.New()
	tn := register(t, e, owner)
	site := createSite(t, e, tn.TenantID, "Корпус А")
	other := register(t, e, uuid.New())
	admin := adminConn(t, e)
	insert := `INSERT INTO tenants.user_site_roles (grant_id, tenant_id, user_id, site_id, role, granted_by_user_id, granted_at)
		VALUES ($1, $2, $3, $4, $5, $3, now())`
	_, err := admin.Exec(t.Context(), insert, uuid.New(), tn.TenantID, owner, site.SiteID, "OWNER")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "user_site_roles_role_check")
	_, err = admin.Exec(t.Context(), insert, uuid.New(), other.TenantID, owner, site.SiteID, "ADMIN")
	require.Error(t, err, "пользователь и площадка — разных организаций")
	assert.Contains(t, err.Error(), "user_site_roles_")
}
