//go:build integration

package app_test

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/tenant/port"
)

// owners — действующие владельцы организации.
func owners(t *testing.T, e *env, tenant uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT count(*) FROM tenants.users WHERE org_role = 'OWNER' AND status = 'ACTIVE'`).Scan(&n)
	}))
	return n
}

// US-210 (уровень модуля): единственного владельца нельзя ни понизить, ни
// исключить — 409 с пояснением причины, роль и состояние не меняются,
// событий нет. При втором владельце первый понижается.
func TestUS210_LastOwner(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	owner := uuid.New()
	tn := register(t, e, owner)
	conflict := func(err error) {
		t.Helper()
		require.True(t, apperr.Is(err, apperr.Conflict), "%v", err)
		assert.Contains(t, apperr.DetailOf(err), "последнего владельца нельзя исключить или понизить")
	}

	_, err := e.svc.AssignRole(ctx, port.AssignRoleRequest{TenantID: tn.TenantID, UserID: owner, Role: port.RoleAdmin, ChangedByUserID: owner})
	conflict(err)
	_, err = e.svc.RemoveMember(ctx, port.RemoveMemberRequest{TenantID: tn.TenantID, UserID: owner, RemovedByUserID: owner})
	conflict(err)
	assert.Equal(t, 1, owners(t, e, tn.TenantID))
	assert.Len(t, memberEvents(t, e, owner), 1, "только ADDED: отклонённые операции событий не дают")

	second := join(t, e, tn.TenantID, owner, "co-owner@example.test", port.RoleOwner)
	_, err = e.svc.AssignRole(ctx, port.AssignRoleRequest{TenantID: tn.TenantID, UserID: owner, Role: port.RoleAdmin, ChangedByUserID: owner})
	require.NoError(t, err, "при втором владельце первый понижается")
	_, err = e.svc.RemoveMember(ctx, port.RemoveMemberRequest{TenantID: tn.TenantID, UserID: second, RemovedByUserID: second})
	conflict(err)
	assert.Equal(t, 1, owners(t, e, tn.TenantID))
}

// Гонка 10e/08 (lastOwnerRule): два последних владельца одновременно
// понижают каждый себя — и так много раз подряд. Без блокировки строк
// владельцев каждая транзакция видела бы второго владельца, и обе
// проходили бы. С блокировкой проходит ровно одна, вторая получает 409
// (последний владелец), и владелец всегда остаётся. То же — для
// одновременного выхода (исключения себя) обоих.
func TestLastOwner_ConcurrentDemotions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a := uuid.New()
	tn := register(t, e, a)
	b := join(t, e, tn.TenantID, a, "b-owner@example.test", port.RoleOwner)

	race := func(opA, opB func() error) (ok, conflicts int) {
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, op := range []func() error{opA, opB} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = op()
			}()
		}
		wg.Wait()
		for _, err := range errs {
			switch {
			case err == nil:
				ok++
			case apperr.Is(err, apperr.Conflict):
				conflicts++
			default:
				t.Errorf("неожиданная ошибка: %v", err)
			}
		}
		return ok, conflicts
	}
	demote := func(target, by uuid.UUID) func() error {
		return func() error {
			_, err := e.svc.AssignRole(context.Background(), port.AssignRoleRequest{
				TenantID: tn.TenantID, UserID: target, Role: port.RoleAdmin, ChangedByUserID: by,
			})
			return err
		}
	}
	for i := range 20 {
		ok, conflicts := race(demote(a, a), demote(b, b))
		require.Equal(t, 1, ok, "итерация %d", i)
		require.Equal(t, 1, conflicts, "итерация %d", i)
		require.Equal(t, 1, owners(t, e, tn.TenantID), "итерация %d: владелец остался ровно один", i)
		// Вернуть второму роль владельца: тот, кто остался владельцем.
		keeper, demoted := a, b
		roles, err := e.svc.RoleSource().Roles(ctx, tn.TenantID, a)
		require.NoError(t, err)
		if roles.Org != "OWNER" {
			keeper, demoted = b, a
		}
		_, err = e.svc.AssignRole(ctx, port.AssignRoleRequest{TenantID: tn.TenantID, UserID: demoted, Role: port.RoleOwner, ChangedByUserID: keeper})
		require.NoError(t, err)
	}

	remove := func(target, by uuid.UUID) func() error {
		return func() error {
			_, err := e.svc.RemoveMember(context.Background(), port.RemoveMemberRequest{TenantID: tn.TenantID, UserID: target, RemovedByUserID: by})
			return err
		}
	}
	ok, conflicts := race(remove(a, a), remove(b, b))
	assert.Equal(t, 1, ok)
	assert.Equal(t, 1, conflicts, "второй выход: последний владелец (409)")
	assert.Equal(t, 1, owners(t, e, tn.TenantID))
}
