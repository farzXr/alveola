//go:build integration

package app_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/tenant/port"
)

// Перечень организаций консоли поддержки (ListTenants, FR-32, R1.4.1):
// организации всех сторон под ролью перебора (И-6) — название, тариф,
// статус и дата создания; отбор по статусу, по части названия без учёта
// регистра (символы шаблона LIKE — текст) и по идентификатору; страницы
// по курсору без повторов и пропусков.
func TestListTenants_Console(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	var ids []uuid.UUID
	for _, c := range []struct {
		name string
		plan port.Plan
	}{{"Школа № 42", port.PlanTrial}, {"Гимназия 100%", port.PlanBasic}, {"школа искусств", port.PlanPro}} {
		created, err := e.svc.CreateTenant(ctx, port.CreateTenantRequest{Name: c.name, Plan: c.plan})
		require.NoError(t, err)
		ids = append(ids, created.Tenant.TenantID)
	}
	const op = "operator-1"

	all, err := e.svc.ListTenants(ctx, port.ListTenantsRequest{SupportOperatorID: op})
	require.NoError(t, err)
	require.Len(t, all.Result.Tenants, 3)
	assert.Empty(t, all.Result.NextCursor)
	first := all.Result.Tenants[0]
	assert.Equal(t, ids[0], first.TenantID, "порядок — по идентификатору (времени создания)")
	assert.Equal(t, "Школа № 42", first.Name)
	assert.Equal(t, port.PlanTrial, first.Plan)
	assert.Equal(t, port.StatusTrial, first.Status)
	assert.Equal(t, e.clock.Now(), first.CreatedAt)
	assert.False(t, first.TrialEndsAt.IsZero())

	byName, err := e.svc.ListTenants(ctx, port.ListTenantsRequest{SupportOperatorID: op, Query: "ШКОЛА"})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{ids[0], ids[2]}, tenantIDs(byName), "часть названия без учёта регистра")

	percent, err := e.svc.ListTenants(ctx, port.ListTenantsRequest{SupportOperatorID: op, Query: "100%"})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{ids[1]}, tenantIDs(percent), "% запроса — символ, а не шаблон")
	underscore, err := e.svc.ListTenants(ctx, port.ListTenantsRequest{SupportOperatorID: op, Query: "_"})
	require.NoError(t, err)
	assert.Empty(t, underscore.Result.Tenants, "_ запроса — символ, а не любой символ")

	byID, err := e.svc.ListTenants(ctx, port.ListTenantsRequest{SupportOperatorID: op, Query: " " + ids[2].String() + " "})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{ids[2]}, tenantIDs(byID))

	active, err := e.svc.ListTenants(ctx, port.ListTenantsRequest{SupportOperatorID: op,
		Statuses: []port.Status{port.StatusActive, port.StatusBlockedAdmin}})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{ids[1], ids[2]}, tenantIDs(active), "платные тарифы — ACTIVE")

	p1, err := e.svc.ListTenants(ctx, port.ListTenantsRequest{SupportOperatorID: op, Limit: 2})
	require.NoError(t, err)
	assert.Equal(t, ids[:2], tenantIDs(p1))
	require.Equal(t, ids[1].String(), p1.Result.NextCursor)
	p2, err := e.svc.ListTenants(ctx, port.ListTenantsRequest{SupportOperatorID: op, Limit: 2, Cursor: p1.Result.NextCursor})
	require.NoError(t, err)
	assert.Equal(t, ids[2:], tenantIDs(p2))
	assert.Empty(t, p2.Result.NextCursor)
}

// Перечень выдаётся только сотруднику поддержки (оператор обязателен для
// журнала аудита, FR-35); курсор не из выданных — неверный запрос.
func TestListTenants_Refusals(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, err := e.svc.ListTenants(t.Context(), port.ListTenantsRequest{})
	assert.True(t, apperr.Is(err, apperr.Invalid), "без оператора")
	_, err = e.svc.ListTenants(t.Context(), port.ListTenantsRequest{SupportOperatorID: "op", Cursor: "страница-2"})
	assert.True(t, apperr.Is(err, apperr.BadRequest), "чужой курсор")
}

func tenantIDs(r port.ListTenantsResponse) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(r.Result.Tenants))
	for _, t := range r.Result.Tenants {
		out = append(out, t.TenantID)
	}
	return out
}
