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

func register(t *testing.T, e *env, owner uuid.UUID) port.TenantInfo {
	t.Helper()
	resp, err := e.svc.CreateTenant(t.Context(), port.CreateTenantRequest{
		Name: "Гимназия № 1", OwnerEmail: "Owner@Example.Test", OwnerUserID: owner, OwnerDisplayName: "Анна Смирнова",
	})
	require.NoError(t, err)
	return resp.Tenant
}

// US-101 (уровень модуля): регистрация создаёт организацию в
// PENDING_VERIFICATION без начатого пробного периода, владельца с ролью
// OWNER и событие tenant.member.changed (ADDED) — в одной транзакции.
func TestRegister_PendingVerificationWithOwner(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)
	assert.Equal(t, port.StatusPendingVerification, tn.Status)
	assert.Equal(t, port.PlanTrial, tn.Plan)
	assert.True(t, tn.TrialEndsAt.IsZero(), "пробный период начнётся с подтверждения адреса")

	var sealed, mac []byte
	require.NoError(t, e.pool.InTenantTx(ctx, tn.TenantID, func(tx pgx.Tx) error {
		var role, status, subject string
		require.NoError(t, tx.QueryRow(ctx,
			`SELECT email_ciphertext, email_hmac, org_role, status, idp_subject_id FROM tenants.users WHERE user_id = $1`, owner).
			Scan(&sealed, &mac, &role, &status, &subject))
		assert.Equal(t, "OWNER", role)
		assert.Equal(t, "ACTIVE", status)
		assert.Equal(t, owner.String(), subject)
		return nil
	}))
	// FR-28c (R0.10.8): адрес владельца — шифротекстом этой строки и
	// имитовставкой адреса в нижнем регистре; открытого адреса в строке нет.
	assert.NotContains(t, string(sealed), "owner@example.test")
	email, err := e.emails.Open(ctx, tn.TenantID, owner, sealed)
	require.NoError(t, err)
	assert.Equal(t, "owner@example.test", email, "адрес в нижнем регистре")
	want, err := e.emails.Lookup(tn.TenantID, "owner@example.test")
	require.NoError(t, err)
	assert.Equal(t, want, mac)

	// Исходящую таблицу рабочая роль только пополняет (R0.2.8): запись
	// читается суперпользователем.
	admin, err := pgx.Connect(ctx, e.db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	var topic, eventType string
	var payload []byte
	require.NoError(t, admin.QueryRow(ctx,
		`SELECT topic, event_type, payload FROM tenants.outbox WHERE tenant_id = $1 AND kind = 'DOMAIN_EVENT'`, tn.TenantID).
		Scan(&topic, &eventType, &payload))
	assert.Equal(t, port.TopicTenantMemberChanged, topic)
	assert.Equal(t, port.EventTypeTenantMemberChanged, eventType)
	var ev port.TenantMemberChanged
	require.NoError(t, json.Unmarshal(payload, &ev))
	assert.Equal(t, port.MemberAdded, ev.ChangeKind)
	assert.Equal(t, owner, ev.UserID)
	assert.Equal(t, port.RoleOwner, ev.OrgRole)
	assert.Nil(t, ev.PreviousOrgRole)

	// Отношение владельца для движка авторизации — в той же транзакции
	// (R1.3.2): organization:T#owner@user:U вместо любой прежней роли.
	assertRelation(t, admin, tn.TenantID, relation.OrgRoleKey(tn.TenantID, owner), "WRITE",
		`{"delete":{"entity_type":"organization","entity_ids":["`+tn.TenantID.String()+`"],"subject_type":"user","subject_ids":["`+owner.String()+`"]},
		  "write":{"entity":{"type":"organization","id":"`+tn.TenantID.String()+`"},"relation":"owner","subject":{"type":"user","id":"`+owner.String()+`"}}}`)
}

// assertRelation — последняя запись RELATION ключа key организации tenant:
// операция и тело.
func assertRelation(t *testing.T, admin *pgx.Conn, tenant uuid.UUID, key, op, payload string) {
	t.Helper()
	var gotOp string
	var gotPayload []byte
	require.NoError(t, admin.QueryRow(t.Context(), `
		SELECT op, payload FROM tenants.outbox
		WHERE tenant_id = $1 AND kind = 'RELATION' AND relation_key = $2 ORDER BY seq DESC LIMIT 1`, tenant, key).
		Scan(&gotOp, &gotPayload))
	assert.Equal(t, op, gotOp)
	assert.JSONEq(t, payload, string(gotPayload))
}

// Участник одной организации вторую не регистрирует: 409, а не вторая
// организация (токен несёт одну организацию). Платный тариф и чужой
// формат адреса при регистрации — 422.
func TestRegister_Rejections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	owner := uuid.New()
	register(t, e, owner)
	_, err := e.svc.CreateTenant(t.Context(), port.CreateTenantRequest{
		Name: "Вторая", OwnerEmail: "owner@example.test", OwnerUserID: owner,
	})
	assert.True(t, apperr.Is(err, apperr.Conflict), "%v", err)

	_, err = e.svc.CreateTenant(t.Context(), port.CreateTenantRequest{
		Name: "Платная", Plan: port.PlanPro, OwnerEmail: "a@example.test", OwnerUserID: uuid.New(),
	})
	require.True(t, apperr.Is(err, apperr.Invalid))
	assert.Equal(t, "/plan", apperr.ViolationsOf(err)[0].Pointer)

	_, err = e.svc.CreateTenant(t.Context(), port.CreateTenantRequest{
		Name: "Школа", OwnerEmail: "Иван <a@example.test>", OwnerUserID: uuid.New(),
	})
	require.True(t, apperr.Is(err, apperr.Invalid))
	assert.Equal(t, "/ownerEmail", apperr.ViolationsOf(err)[0].Pointer)
}

// Подтверждение адреса владельца: PENDING_VERIFICATION → TRIAL, пробный
// период — 14 дней от подтверждения (FR-5, FR-42); повтор ничего не
// меняет; не владелец и не участник — отказ.
func TestConfirmOwnerEmail(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)
	e.clock.Advance(3 * time.Hour)

	resp, err := e.svc.ConfirmOwnerEmail(ctx, port.ConfirmOwnerEmailRequest{TenantID: tn.TenantID, UserID: owner})
	require.NoError(t, err)
	assert.True(t, resp.Confirmed)
	assert.Equal(t, port.StatusTrial, resp.Tenant.Status)
	assert.Equal(t, e.clock.Now().Add(14*24*time.Hour), resp.Tenant.TrialEndsAt)

	again, err := e.svc.ConfirmOwnerEmail(ctx, port.ConfirmOwnerEmailRequest{TenantID: tn.TenantID, UserID: owner})
	require.NoError(t, err)
	assert.False(t, again.Confirmed, "повтор не продлевает пробный период")
	assert.Equal(t, resp.Tenant.TrialEndsAt, again.Tenant.TrialEndsAt)

	_, err = e.svc.ConfirmOwnerEmail(ctx, port.ConfirmOwnerEmailRequest{TenantID: tn.TenantID, UserID: uuid.New()})
	assert.True(t, apperr.Is(err, apperr.NotFound), "не участник")
	got, err := e.svc.GetTenant(ctx, port.GetTenantRequest{TenantID: tn.TenantID})
	require.NoError(t, err)
	assert.Equal(t, port.StatusTrial, got.Tenant.Status)
}

// Источник ролей движка авторизации (authz.RoleSource) и область действия
// для отображения: роль владельца из tenants.users; не участник —
// ролей нет, без ошибки.
func TestRoles_FromMembers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)

	roles, err := e.svc.RoleSource().Roles(ctx, tn.TenantID, owner)
	require.NoError(t, err)
	assert.Equal(t, authz.OrgOwner, roles.Org)
	none, err := e.svc.RoleSource().Roles(ctx, tn.TenantID, uuid.New())
	require.NoError(t, err)
	assert.Empty(t, none.Org)

	a := authz.NewEmbedded(e.svc.RoleSource(), authz.Locators{})
	require.NoError(t, authz.Require(ctx, a, authz.Subject{TenantID: tn.TenantID, UserID: owner},
		authz.PermView, authz.Organization(tn.TenantID)))
	err = authz.Require(ctx, a, authz.Subject{TenantID: tn.TenantID, UserID: uuid.New()},
		authz.PermView, authz.Organization(tn.TenantID))
	assert.True(t, apperr.Is(err, apperr.NotFound), "не участник организации её не видит")

	scope, err := e.svc.GetEffectiveScope(ctx, port.GetEffectiveScopeRequest{TenantID: tn.TenantID, UserID: owner})
	require.NoError(t, err)
	assert.Equal(t, port.RoleOwner, scope.Scope.OrgRole)
	assert.True(t, scope.Scope.OrgWide)
}

// Участник виден только своей организации; строку участника чужой
// организации политика WITH CHECK не пропускает.
func TestUsersTable_Isolation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	tn := register(t, e, uuid.New())
	require.NoError(t, e.pool.InTenantTx(ctx, uuid.New(), func(tx pgx.Tx) error {
		var n int
		require.NoError(t, tx.QueryRow(ctx, `SELECT count(*) FROM tenants.users`).Scan(&n))
		assert.Zero(t, n)
		return nil
	}))
	user := uuid.New()
	err := e.pool.InTenantTx(ctx, tn.TenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO tenants.users (user_id, tenant_id, idp_subject_id, email_ciphertext, email_hmac, org_role, status)
			VALUES ($1, $2, $3, '\x01', '\x02', 'VIEWER', 'ACTIVE')`, user, uuid.New(), user.String())
		return err
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "row-level security")
}
