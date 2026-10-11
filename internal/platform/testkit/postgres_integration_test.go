//go:build integration

package testkit_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// Пользователь приложения входит в свою базу и не имеет атрибутов,
// которые запрещает модель изоляции: ни SUPERUSER, ни BYPASSRLS
// (tenant-isolation.md, раздел 3). Пользователи созданы тем же
// bootstrap.sql, что и в dev.
func TestPostgres_AppUserFromBootstrap(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)

	conn, err := pgx.Connect(t.Context(), db.AppDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close(context.Background())) })

	var user, database string
	var super, bypassRLS bool
	err = conn.QueryRow(t.Context(), `
		SELECT current_user, current_database(), r.rolsuper, r.rolbypassrls
		FROM pg_roles r WHERE r.rolname = current_user`).Scan(&user, &database, &super, &bypassRLS)
	require.NoError(t, err)
	assert.Equal(t, "alveola", user)
	assert.Equal(t, db.Name, database)
	assert.False(t, super, "alveola не суперпользователь")
	assert.False(t, bypassRLS, "alveola не обходит RLS")

	// Создавать объекты может только владелец схем: у приложения нет
	// CREATE в public (PostgreSQL 15+), таблицы создают миграции.
	_, err = conn.Exec(t.Context(), `CREATE TABLE public.forbidden (id int)`)
	var pgErr *pgconn.PgError
	require.True(t, errors.As(err, &pgErr), "ожидалась ошибка PostgreSQL, получено %v", err)
	assert.Equal(t, "42501", pgErr.Code, "insufficient_privilege")
}

// Каждый вызов даёт отдельную базу: таблица одного теста не видна в базе
// другого, поэтому параллельные тесты не влияют друг на друга.
func TestPostgres_DatabasesAreIsolated(t *testing.T) {
	t.Parallel()
	first := testkit.PostgresDatabase(t)
	second := testkit.PostgresDatabase(t)
	require.NotEqual(t, first.Name, second.Name)

	owner, err := pgx.Connect(t.Context(), first.OwnerDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, owner.Close(context.Background())) })
	_, err = owner.Exec(t.Context(), `CREATE TABLE public.probe (id int)`)
	require.NoError(t, err, "владелец схем создаёт таблицы")

	other, err := pgx.Connect(t.Context(), second.OwnerDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, other.Close(context.Background())) })
	var found *string
	require.NoError(t, other.QueryRow(t.Context(), `SELECT to_regclass('public.probe')::text`).Scan(&found))
	assert.Nil(t, found, "таблица первой базы не видна во второй")
}

// Права на базу из bootstrap.sql воспроизведены у клона: CONNECT не
// выдан PUBLIC. Шаблон их не копирует, и без явного повтора тест работал
// бы с более слабой конфигурацией, чем dev.
func TestPostgres_ConnectNotGrantedToPublic(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)

	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })

	var publicConnect, appConnect bool
	err = admin.QueryRow(t.Context(), `
		SELECT
			EXISTS (SELECT 1 FROM pg_database d, aclexplode(d.datacl) a
			        WHERE d.datname = $1 AND a.grantee = 0 AND a.privilege_type = 'CONNECT'),
			has_database_privilege('alveola', $1, 'CONNECT')`, db.Name).Scan(&publicConnect, &appConnect)
	require.NoError(t, err)
	assert.False(t, publicConnect, "CONNECT у PUBLIC отозван")
	assert.True(t, appConnect, "CONNECT у alveola выдан")
}
