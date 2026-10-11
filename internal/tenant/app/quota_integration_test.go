//go:build integration

package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/tenant/port"
)

// adminExec — запрос суперпользователем в обход прикладного слоя:
// смена тарифа (R3) и индивидуальное расширение (консоль поддержки, R1)
// здесь ещё не реализованы.
func adminExec(t *testing.T, e *env, sql string, args ...any) {
	t.Helper()
	admin, err := pgx.Connect(t.Context(), e.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, admin.Close(context.Background())) }()
	_, err = admin.Exec(t.Context(), sql, args...)
	require.NoError(t, err)
}

// setUserLimit — предел пользователей организации n индивидуальным
// расширением (FR-45) со сроком ttl от часов теста. Тестам, которым нужно
// больше мест, чем у пробного тарифа (3), — с R0.4.11 предел проверяется
// при каждом приглашении.
func setUserLimit(t *testing.T, e *env, tenant uuid.UUID, n int, ttl time.Duration) {
	t.Helper()
	adminExec(t, e, `
		UPDATE tenants.tenants
		SET custom_limit_override = jsonb_build_object(
		    'user_limit', $2::int, 'reason_code', 'TEST',
		    'granted_by', jsonb_build_object('type', 'PLATFORM_OPERATOR', 'id', 'test'),
		    'expires_at', $3::timestamptz)
		WHERE tenant_id = $1`, tenant, n, e.clock.Now().Add(ttl))
}

// quotaExceeded проверяет отказ 429 по пределу пользователей: ресурс,
// занятое и предел — в apperr.Quota, пояснение — для человека.
func quotaExceeded(t *testing.T, err error, current, limit int32) {
	t.Helper()
	require.True(t, apperr.Is(err, apperr.QuotaExceeded), "%v", err)
	q, ok := apperr.QuotaOf(err)
	require.True(t, ok)
	assert.Equal(t, apperr.Quota{Resource: "users", Current: current, Limit: limit}, q)
	assert.Contains(t, apperr.DetailOf(err), fmt.Sprintf("пользователей: занято %d из %d", current, limit))
}

// US-214 (уровень модуля): «Given тариф допускает до 5 пользователей,
// When предпринята попытка создать пользователя сверх предела, Then
// операция отклонена с указанием исчерпанного предела и его значения (код
// 429), а не с сообщением о конфликте». Тариф Basic: владелец, три
// участника и действующее приглашение занимают все 5 мест — следующее
// приглашение отклоняется. Отзыв приглашения, истечение его срока и
// исключение участника освобождают место.
func TestUS214_UserLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)
	adminExec(t, e, `UPDATE tenants.tenants SET plan = 'BASIC', status = 'ACTIVE', trial_ends_at = NULL WHERE tenant_id = $1`, tn.TenantID)
	var members []uuid.UUID
	for i := range 3 {
		members = append(members, join(t, e, tn.TenantID, owner, fmt.Sprintf("m%d@example.test", i), port.RoleViewer))
	}
	pending, _ := invite(t, e, tn.TenantID, owner, "pending@example.test", port.RoleViewer)

	_, err := e.svc.InviteUser(ctx, port.InviteUserRequest{TenantID: tn.TenantID, Email: "sixth@example.test", InvitedByUserID: owner})
	quotaExceeded(t, err, 5, 5)
	assert.False(t, apperr.Is(err, apperr.Conflict), "не конфликт")

	// Отзыв приглашения освобождает место.
	_, err = e.svc.RevokeInvitation(ctx, port.RevokeInvitationRequest{InvitationID: pending.InvitationID, TenantID: tn.TenantID, RevokedByUserID: owner})
	require.NoError(t, err)
	_, err = e.svc.InviteUser(ctx, port.InviteUserRequest{TenantID: tn.TenantID, Email: "sixth@example.test", InvitedByUserID: owner})
	require.NoError(t, err, "место отозванного приглашения свободно")

	// Истёкшее приглашение места не занимает.
	e.clock.Advance(8 * 24 * time.Hour)
	_, err = e.svc.InviteUser(ctx, port.InviteUserRequest{TenantID: tn.TenantID, Email: "seventh@example.test", InvitedByUserID: owner})
	require.NoError(t, err, "место истёкшего приглашения свободно")
	_, err = e.svc.InviteUser(ctx, port.InviteUserRequest{TenantID: tn.TenantID, Email: "eighth@example.test", InvitedByUserID: owner})
	quotaExceeded(t, err, 5, 5)

	// Исключение участника освобождает место.
	_, err = e.svc.RemoveMember(ctx, port.RemoveMemberRequest{TenantID: tn.TenantID, UserID: members[0], RemovedByUserID: owner})
	require.NoError(t, err)
	_, err = e.svc.InviteUser(ctx, port.InviteUserRequest{TenantID: tn.TenantID, Email: "eighth@example.test", InvitedByUserID: owner})
	require.NoError(t, err, "место исключённого свободно")
}

// Приём приглашения перепроверяет предел: расширение истекло после
// приглашений — приглашения принимаются, пока участников меньше предела
// пробного тарифа (3), следующее — 429; участник не добавлен, приглашение
// остаётся действующим.
func TestUserLimit_AcceptRechecks(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	owner := uuid.New()
	tn := register(t, e, owner)
	setUserLimit(t, e, tn.TenantID, 10, 24*time.Hour)
	tokens := make([]string, 0, 3)
	for i := range 3 {
		_, token := invite(t, e, tn.TenantID, owner, fmt.Sprintf("a%d@example.test", i), port.RoleViewer)
		tokens = append(tokens, token)
	}
	e.clock.Advance(48 * time.Hour)

	for i, token := range tokens[:2] {
		_, err := accept(t, e, token, uuid.New(), fmt.Sprintf("a%d@example.test", i))
		require.NoError(t, err, "приглашение %d", i)
	}
	late := uuid.New()
	_, err := accept(t, e, tokens[2], late, "a2@example.test")
	quotaExceeded(t, err, 3, 3)
	roles, err := e.svc.RoleSource().Roles(t.Context(), tn.TenantID, late)
	require.NoError(t, err)
	assert.Empty(t, roles.Org, "участник не добавлен")
	list, err := e.svc.ListInvitations(t.Context(), port.ListInvitationsRequest{TenantID: tn.TenantID,
		Statuses: []port.InvitationStatus{port.InvitationPending}})
	require.NoError(t, err)
	assert.Len(t, list.Invitations, 1, "приглашение остаётся действующим")
}

// Гонка: шесть одновременных приглашений в организацию пробного тарифа
// (3 места, одно занято владельцем) — проходят ровно два, остальные —
// 429. Без консультативной блокировки каждая транзакция видела бы одно
// занятое место, и проходили бы все шесть.
func TestUserLimit_ConcurrentInvites(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	owner := uuid.New()
	tn := register(t, e, owner)

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for i := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.svc.InviteUser(context.Background(), port.InviteUserRequest{
				TenantID: tn.TenantID, Email: fmt.Sprintf("race%d@example.test", i), InvitedByUserID: owner,
			})
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
		}()
	}
	wg.Wait()
	var ok, exceeded int
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case apperr.Is(err, apperr.QuotaExceeded):
			exceeded++
		default:
			t.Errorf("неожиданная ошибка: %v", err)
		}
	}
	assert.Equal(t, 2, ok)
	assert.Equal(t, 4, exceeded)
}

// Изоляция: места считаются в своей организации — приглашения и
// участники другой организации предел не занимают.
func TestUserLimit_PerTenant(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ownerA, ownerB := uuid.New(), uuid.New()
	a, b := register(t, e, ownerA), register(t, e, ownerB)
	for i := range 2 {
		invite(t, e, b.TenantID, ownerB, fmt.Sprintf("b%d@example.test", i), port.RoleViewer)
	}
	for i := range 2 {
		invite(t, e, a.TenantID, ownerA, fmt.Sprintf("a%d@example.test", i), port.RoleViewer)
	}
	_, err := e.svc.InviteUser(t.Context(), port.InviteUserRequest{TenantID: a.TenantID, Email: "a3@example.test", InvitedByUserID: ownerA})
	quotaExceeded(t, err, 3, 3)
}

// FR-12, R1.6.5: приглашение, переведшее занятое пользователей через
// порог 80 % предела, пишет usage.threshold.reached в tenants.outbox в
// той же транзакции. Тариф Basic (5 мест): владелец и два приглашения —
// 3 из 5 (60 %), третье приглашение — 4 из 5 (80 %): одно событие с
// ресурсом users; пятое место события не даёт.
func TestInviteUser_WarningThresholdEvent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	owner := uuid.New()
	tn := register(t, e, owner)
	adminExec(t, e, `UPDATE tenants.tenants SET plan = 'BASIC', status = 'ACTIVE', trial_ends_at = NULL WHERE tenant_id = $1`, tn.TenantID)
	for i := range 4 {
		invite(t, e, tn.TenantID, owner, fmt.Sprintf("u%d@example.test", i), port.RoleViewer)
	}
	admin, err := pgx.Connect(t.Context(), e.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, admin.Close(context.Background())) }()
	rows, err := admin.Query(t.Context(),
		`SELECT payload FROM tenants.outbox WHERE tenant_id = $1 AND topic = 'usage.threshold.reached.v1'`, tn.TenantID)
	require.NoError(t, err)
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	require.NoError(t, err)
	require.Len(t, payloads, 1, "одно пересечение порога")
	var ev port.UsageThresholdReached
	require.NoError(t, json.Unmarshal(payloads[0], &ev))
	assert.Equal(t, port.UsageThresholdReached{TenantID: tn.TenantID, Resource: port.UsageResourceUsers, Current: 4, Limit: 5,
		ReachedAt: ev.ReachedAt}, ev)
}
