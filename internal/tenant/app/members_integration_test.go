//go:build integration

package app_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/tenant/port"
)

// join приглашает адрес с ролью от владельца и принимает приглашение
// новым пользователем; возвращает его идентификатор.
func join(t *testing.T, e *env, tenant, owner uuid.UUID, email string, role port.OrgRole) uuid.UUID {
	t.Helper()
	_, token := invite(t, e, tenant, owner, email, role)
	user := uuid.New()
	_, err := accept(t, e, token, user, email)
	require.NoError(t, err)
	return user
}

// memberEvents — события tenant.member.changed участника user в
// tenants.outbox в порядке записи.
func memberEvents(t *testing.T, e *env, user uuid.UUID) []port.TenantMemberChanged {
	t.Helper()
	admin, err := pgx.Connect(t.Context(), e.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, admin.Close(context.Background())) }()
	rows, err := admin.Query(t.Context(), `
		SELECT payload FROM tenants.outbox WHERE topic = $1 AND payload->>'user_id' = $2 ORDER BY created_at, id`,
		port.TopicTenantMemberChanged, user.String())
	require.NoError(t, err)
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	require.NoError(t, err)
	out := make([]port.TenantMemberChanged, 0, len(payloads))
	for _, p := range payloads {
		var ev port.TenantMemberChanged
		require.NoError(t, json.Unmarshal(p, &ev))
		out = append(out, ev)
	}
	return out
}

// US-211 (уровень модуля): владелец меняет роль участника — источник
// ролей движка авторизации отдаёт новую роль на следующий же запрос (кэша
// нет), в исходящей таблице — ROLE_CHANGED с прежней ролью. Та же роль —
// без изменений и без события.
func TestUS211_AssignRole(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)
	member := join(t, e, tn.TenantID, owner, "member@example.test", port.RoleViewer)

	roles, err := e.svc.RoleSource().Roles(ctx, tn.TenantID, member)
	require.NoError(t, err)
	assert.Equal(t, authz.OrgViewer, roles.Org)

	resp, err := e.svc.AssignRole(ctx, port.AssignRoleRequest{
		TenantID: tn.TenantID, UserID: member, Role: port.RoleAdmin, ChangedByUserID: owner,
	})
	require.NoError(t, err)
	assert.Equal(t, port.RoleAdmin, resp.Membership.Role)
	assert.Equal(t, "member@example.test", resp.Membership.Email)
	roles, err = e.svc.RoleSource().Roles(ctx, tn.TenantID, member)
	require.NoError(t, err)
	assert.Equal(t, authz.OrgAdmin, roles.Org, "новая роль — на следующий же запрос")

	_, err = e.svc.AssignRole(ctx, port.AssignRoleRequest{
		TenantID: tn.TenantID, UserID: member, Role: port.RoleAdmin, ChangedByUserID: owner,
	})
	require.NoError(t, err)
	events := memberEvents(t, e, member)
	require.Len(t, events, 2, "ADDED и один ROLE_CHANGED: та же роль события не даёт")
	assert.Equal(t, port.MemberRoleChanged, events[1].ChangeKind)
	assert.Equal(t, port.RoleAdmin, events[1].OrgRole)
	require.NotNil(t, events[1].PreviousOrgRole)
	assert.Equal(t, port.RoleViewer, *events[1].PreviousOrgRole)

	// Отношение движка (R1.3.2): прежняя роль удаляется и новая
	// записывается одной записью ключа роли участника.
	org, user := tn.TenantID.String(), member.String()
	assertRelation(t, adminConn(t, e), tn.TenantID, relation.OrgRoleKey(tn.TenantID, member), "WRITE",
		`{"delete":{"entity_type":"organization","entity_ids":["`+org+`"],"subject_type":"user","subject_ids":["`+user+`"]},
		  "write":{"entity":{"type":"organization","id":"`+org+`"},"relation":"admin","subject":{"type":"user","id":"`+user+`"}}}`)
}

// adminConn — соединение суперпользователя (исходящую таблицу рабочая
// роль только пополняет).
func adminConn(t *testing.T, e *env) *pgx.Conn {
	t.Helper()
	admin, err := pgx.Connect(t.Context(), e.db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	return admin
}

// US-211 (уровень модуля): исключение — состояние REMOVED, почта и имя
// затёрты (10e/08, anonymizationRule), ролей больше нет, событие REMOVED
// с ролью на момент исключения; повторное исключение — 404; в перечне
// участников исключённого нет.
func TestUS211_RemoveMember(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)
	member := join(t, e, tn.TenantID, owner, "leaver@example.test", port.RoleOperator)

	resp, err := e.svc.RemoveMember(ctx, port.RemoveMemberRequest{TenantID: tn.TenantID, UserID: member, RemovedByUserID: owner})
	require.NoError(t, err)
	assert.True(t, resp.Removed)

	require.NoError(t, e.pool.InTenantTx(ctx, tn.TenantID, func(tx pgx.Tx) error {
		var (
			status, role string
			email, mac   []byte
			name         *string
		)
		require.NoError(t, tx.QueryRow(ctx, `SELECT status, org_role, email_ciphertext, email_hmac, display_name
			FROM tenants.users WHERE user_id = $1`, member).Scan(&status, &role, &email, &mac, &name))
		assert.Equal(t, "REMOVED", status)
		assert.Equal(t, "OPERATOR", role, "роль на момент исключения сохранена")
		assert.Nil(t, email, "почта затёрта")
		assert.Nil(t, mac, "имитовставка почты затёрта")
		assert.Nil(t, name, "имя затёрто")
		return nil
	}))
	roles, err := e.svc.RoleSource().Roles(ctx, tn.TenantID, member)
	require.NoError(t, err)
	assert.Equal(t, authz.Roles{}, roles, "роли отозваны")
	events := memberEvents(t, e, member)
	require.Len(t, events, 2)
	assert.Equal(t, port.MemberRemoved, events[1].ChangeKind)
	assert.Equal(t, port.RoleOperator, events[1].OrgRole)
	// Шаг 5 removeFlow (10e/08; R1.3.2): все отношения участника с
	// организацией удаляются в той же транзакции.
	assertRelation(t, adminConn(t, e), tn.TenantID, relation.OrgRoleKey(tn.TenantID, member), "DELETE",
		`{"delete":{"entity_type":"organization","entity_ids":["`+tn.TenantID.String()+`"],"subject_type":"user","subject_ids":["`+member.String()+`"]}}`)

	_, err = e.svc.RemoveMember(ctx, port.RemoveMemberRequest{TenantID: tn.TenantID, UserID: member, RemovedByUserID: owner})
	assert.True(t, apperr.Is(err, apperr.NotFound), "%v", err)
	list, err := e.svc.ListMembers(ctx, port.ListMembersRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	require.Len(t, list.Members, 1)
	assert.Equal(t, owner, list.Members[0].UserID)
}

// Правила: администратор меняет роли и исключает участников, кроме
// владельцев, и владельцем никого не делает (403); неизвестная роль —
// 422; участник чужой организации и несуществующий — 404 неразличимо
// (FR-51).
func TestManageMembers_Rules(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)
	admin := join(t, e, tn.TenantID, owner, "admin@example.test", port.RoleAdmin)
	viewer := join(t, e, tn.TenantID, owner, "viewer@example.test", port.RoleViewer)
	forbidden := func(err error) { t.Helper(); assert.True(t, apperr.Is(err, apperr.Forbidden), "%v", err) }

	_, err := e.svc.AssignRole(ctx, port.AssignRoleRequest{TenantID: tn.TenantID, UserID: viewer, Role: port.RoleOperator, ChangedByUserID: admin})
	require.NoError(t, err, "администратор меняет роль наблюдателя")
	_, err = e.svc.AssignRole(ctx, port.AssignRoleRequest{TenantID: tn.TenantID, UserID: viewer, Role: port.RoleOwner, ChangedByUserID: admin})
	forbidden(err)
	_, err = e.svc.AssignRole(ctx, port.AssignRoleRequest{TenantID: tn.TenantID, UserID: admin, Role: port.RoleOwner, ChangedByUserID: admin})
	forbidden(err)
	_, err = e.svc.AssignRole(ctx, port.AssignRoleRequest{TenantID: tn.TenantID, UserID: owner, Role: port.RoleViewer, ChangedByUserID: admin})
	forbidden(err)
	_, err = e.svc.RemoveMember(ctx, port.RemoveMemberRequest{TenantID: tn.TenantID, UserID: owner, RemovedByUserID: admin})
	forbidden(err)
	_, err = e.svc.AssignRole(ctx, port.AssignRoleRequest{TenantID: tn.TenantID, UserID: viewer, Role: "GOD", ChangedByUserID: owner})
	require.True(t, apperr.Is(err, apperr.Invalid), "%v", err)
	assert.Equal(t, "/role", apperr.ViolationsOf(err)[0].Pointer)

	otherOwner := uuid.New()
	other := register(t, e, otherOwner)
	_, foreign := e.svc.AssignRole(ctx, port.AssignRoleRequest{TenantID: other.TenantID, UserID: viewer, Role: port.RoleAdmin, ChangedByUserID: otherOwner})
	_, missing := e.svc.AssignRole(ctx, port.AssignRoleRequest{TenantID: other.TenantID, UserID: uuid.New(), Role: port.RoleAdmin, ChangedByUserID: otherOwner})
	assert.True(t, apperr.Is(foreign, apperr.NotFound), "%v", foreign)
	assert.Equal(t, apperr.KindOf(foreign), apperr.KindOf(missing))
	_, err = e.svc.RemoveMember(ctx, port.RemoveMemberRequest{TenantID: other.TenantID, UserID: viewer, RemovedByUserID: otherOwner})
	assert.True(t, apperr.Is(err, apperr.NotFound), "участник чужой организации не исключается: %v", err)
	roles, err := e.svc.RoleSource().Roles(ctx, tn.TenantID, viewer)
	require.NoError(t, err)
	assert.Equal(t, authz.OrgOperator, roles.Org, "чужая организация участника не затронула")
}

// Перечень участников: порядок вступления, страницы по курсору,
// нераспознанный курсор — пустая последняя страница.
func TestListMembers_Pages(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)
	setUserLimit(t, e, tn.TenantID, 10, 30*24*time.Hour) // мест больше, чем у пробного тарифа (R0.4.11)
	ids := []uuid.UUID{owner}
	for _, email := range []string{"a@example.test", "b@example.test", "c@example.test"} {
		e.clock.Advance(time.Minute)
		ids = append(ids, join(t, e, tn.TenantID, owner, email, port.RoleViewer))
	}
	first, err := e.svc.ListMembers(ctx, port.ListMembersRequest{TenantID: tn.TenantID, Limit: 3})
	require.NoError(t, err)
	require.Len(t, first.Members, 3)
	require.NotEmpty(t, first.NextCursor)
	second, err := e.svc.ListMembers(ctx, port.ListMembersRequest{TenantID: tn.TenantID, Limit: 3, Cursor: first.NextCursor})
	require.NoError(t, err)
	require.Len(t, second.Members, 1)
	assert.Empty(t, second.NextCursor)
	var got []uuid.UUID
	for _, m := range append(first.Members, second.Members...) {
		got = append(got, m.UserID)
	}
	assert.Equal(t, ids, got)
	assert.Equal(t, "Анна Смирнова", first.Members[0].DisplayName)
	assert.Equal(t, "Пётр Иванов", first.Members[1].DisplayName)

	bad, err := e.svc.ListMembers(ctx, port.ListMembersRequest{TenantID: tn.TenantID, Cursor: "не курсор"})
	require.NoError(t, err)
	assert.Empty(t, bad.Members)
}
