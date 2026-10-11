//go:build integration

package pg

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit/models"
)

// Модели Bob, порождённые make gen-db, работают поверх pgx.Tx единицы
// работы: запросы выполняются в транзакции с контекстом организации и
// подчиняются RLS так же, как SQL-строки (R0.2.5).
func TestBob_OverTenantTx(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 2)
	ctx := t.Context()

	probeSetter := func(tenant uuid.UUID, payload string) *models.TenantProbeSetter {
		id := uuid.New()
		tid := sql.Null[uuid.UUID]{V: tenant, Valid: true}
		return &models.TenantProbeSetter{ProbeID: &id, TenantID: &tid, Payload: &payload}
	}

	// Вставка с RETURNING — модель возвращается заполненной.
	var created *models.TenantProbe
	require.NoError(t, f.pool.InTenantTx(ctx, f.a, func(tx pgx.Tx) error {
		var err error
		created, err = models.TenantProbes.Insert(probeSetter(f.a, "показание A")).One(ctx, Bob(tx))
		return err
	}))
	assert.Equal(t, f.a, created.TenantID.V)
	assert.False(t, created.CreatedAt.IsZero(), "значение по умолчанию прочитано из базы")

	require.NoError(t, f.pool.InTenantTx(ctx, f.b, func(tx pgx.Tx) error {
		_, err := models.TenantProbes.Insert(probeSetter(f.b, "показание B")).Exec(ctx, Bob(tx))
		return err
	}))

	require.NoError(t, f.pool.InTenantTx(ctx, f.a, func(tx pgx.Tx) error {
		all, err := models.TenantProbes.Query().All(ctx, Bob(tx))
		require.NoError(t, err)
		require.Len(t, all, 1, "RLS действует на запросы Bob")
		assert.Equal(t, created.ProbeID, all[0].ProbeID)

		// Даже явный фильтр по чужой организации ничего не возвращает.
		foreign, err := models.TenantProbes.Query(
			models.SelectWhere.TenantProbes.TenantID.EQ(f.b),
		).All(ctx, Bob(tx))
		require.NoError(t, err)
		assert.Empty(t, foreign)

		// Изменение через модель.
		payload := "исправлено"
		require.NoError(t, all[0].Update(ctx, Bob(tx), &models.TenantProbeSetter{Payload: &payload}))
		n, err := models.TenantProbes.Query(
			models.SelectWhere.TenantProbes.Payload.EQ("исправлено"),
		).Count(ctx, Bob(tx))
		require.NoError(t, err)
		assert.Equal(t, int64(1), n)
		return nil
	}))

	// WITH CHECK отвергает чужую организацию и в построителе Bob.
	err := f.pool.InTenantTx(ctx, f.a, func(tx pgx.Tx) error {
		_, err := models.TenantProbes.Insert(probeSetter(f.b, "отравление")).Exec(ctx, Bob(tx))
		return err
	})
	assert.Equal(t, "42501", pgCode(err))
}

// Запрос Bob читаем на ревью и содержит полное имя таблицы со схемой:
// без схемы он зависел бы от search_path соединения.
func TestBob_QueryIsSchemaQualified(t *testing.T) {
	t.Parallel()
	query, args, err := models.TenantProbes.Query(
		models.SelectWhere.TenantProbes.Payload.EQ("x"),
	).Build(t.Context())
	require.NoError(t, err)
	assert.Contains(t, query, `FROM "testkit"."tenant_probe" AS "testkit.tenant_probe"`)
	assert.Contains(t, query, `WHERE ("testkit.tenant_probe"."payload" = $1)`, "значение — параметром, не склейкой")
	assert.Equal(t, []any{"x"}, args)
}
