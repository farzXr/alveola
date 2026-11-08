//go:build integration

package pg

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
	"alveola/internal/platform/testkit"
)

// Таблица-образец testkit.tenant_probe (internal/platform/testkit/sql)
// защищена так же, как будет защищена каждая таблица организации.

type fixture struct {
	db   testkit.PostgresDB
	pool *Pool
	a, b uuid.UUID
}

func newFixture(t *testing.T, maxConns int32) fixture {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: maxConns})
	require.NoError(t, err)
	t.Cleanup(closePool)
	return fixture{db: db, pool: pool, a: uuid.New(), b: uuid.New()}
}

func insertProbe(t *testing.T, p *Pool, tenant uuid.UUID, payload string) {
	t.Helper()
	require.NoError(t, p.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(),
			`INSERT INTO testkit.tenant_probe (probe_id, tenant_id, payload) VALUES ($1, $2, $3)`,
			uuid.New(), tenant, payload)
		return err
	}))
}

// tenantsVisible возвращает tenant_id всех строк, видимых в tx.
func tenantsVisible(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `SELECT tenant_id FROM testkit.tenant_probe`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// admin — соединение суперпользователя: обходит RLS и права, нужно для
// подготовки строк, которые приложение вставить не может (tenant_id IS
// NULL), и для изменения политик в базе теста.
func admin(t *testing.T, db testkit.PostgresDB) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close(context.Background())) })
	return conn
}

func pgCode(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

func TestInTenantTx_MissingTenant(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 2)
	called := false
	err := f.pool.InTenantTx(t.Context(), uuid.Nil, func(pgx.Tx) error { called = true; return nil })
	require.ErrorIs(t, err, ErrMissingTenantContext)
	assert.False(t, called, "без контекста транзакция не открывается")
}

// Шаг 5 tenant-isolation.md, раздел 6: запрос с app.tenant_id = A не
// возвращает ни строки B.
func TestInTenantTx_SeesOnlyOwnRows(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 4)
	insertProbe(t, f.pool, f.a, "a-1")
	insertProbe(t, f.pool, f.a, "a-2")
	insertProbe(t, f.pool, f.b, "b-1")

	for tenant, want := range map[uuid.UUID]int{f.a: 2, f.b: 1} {
		require.NoError(t, f.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
			got, err := tenantsVisible(t.Context(), tx)
			require.NoError(t, err)
			assert.Len(t, got, want)
			for _, id := range got {
				assert.Equal(t, tenant, id, "чужая строка в выборке")
			}
			return nil
		}))
	}
}

// WITH CHECK: вставить строку с чужим tenant_id нельзя, даже не имея
// возможности её прочитать.
func TestInTenantTx_WithCheckRejectsForeignRow(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 2)
	err := f.pool.InTenantTx(t.Context(), f.a, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(),
			`INSERT INTO testkit.tenant_probe (probe_id, tenant_id, payload) VALUES ($1, $2, 'отравление')`,
			uuid.New(), f.b)
		return err
	})
	require.Error(t, err)
	assert.Equal(t, "42501", pgCode(err), "new row violates row-level security policy")

	// И переписать свою строку на чужую организацию — тоже нельзя.
	insertProbe(t, f.pool, f.a, "своя")
	err = f.pool.InTenantTx(t.Context(), f.a, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `UPDATE testkit.tenant_probe SET tenant_id = $1`, f.b)
		return err
	})
	assert.Equal(t, "42501", pgCode(err))
}

// Ошибка fn откатывает транзакцию.
func TestInTenantTx_RollbackOnError(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 2)
	boom := errors.New("сбой сценария")
	err := f.pool.InTenantTx(t.Context(), f.a, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(),
			`INSERT INTO testkit.tenant_probe (probe_id, tenant_id, payload) VALUES ($1, $2, 'x')`, uuid.New(), f.a)
		require.NoError(t, err)
		return boom
	})
	require.ErrorIs(t, err, boom)
	require.NoError(t, f.pool.InTenantTx(t.Context(), f.a, func(tx pgx.Tx) error {
		got, err := tenantsVisible(t.Context(), tx)
		assert.Empty(t, got, "вставка откачена")
		return err
	}))

	assert.Panics(t, func() {
		_ = f.pool.InTenantTx(t.Context(), f.a, func(pgx.Tx) error { panic("паника сценария") }) //nolint:errcheck // паника
	})
	// Соединение после паники вернулось в пул: следующая транзакция
	// получает его (MaxConns = 2, третья не дождалась бы).
	for range 3 {
		require.NoError(t, f.pool.InTenantTx(t.Context(), f.a, func(pgx.Tx) error { return nil }))
	}
}

// Ни одна роль базы не имеет BYPASSRLS (tenant-isolation.md, раздел 5,
// правило 1). Исключены суперпользователь контейнера (в testcontainers и
// при initdb он всегда имеет rolbypassrls) и предопределённые роли pg_*.
func TestNoRoleBypassesRLS(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 1)
	rows, err := admin(t, f.db).Query(t.Context(), `
		SELECT rolname FROM pg_roles
		WHERE rolbypassrls AND NOT rolsuper AND rolname NOT LIKE 'pg\_%'`)
	require.NoError(t, err)
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Empty(t, names)
}

// Роли из миграции: NOLOGIN; alveola входит в alveola_app с
// наследованием, в служебные — без наследования, но с SET.
func TestRoles_Membership(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 1)
	type membership struct {
		role             string
		login            bool
		inherit, setRole bool
	}
	rows, err := admin(t, f.db).Query(t.Context(), `
		SELECT r.rolname, r.rolcanlogin, m.inherit_option, m.set_option
		FROM pg_auth_members m
		JOIN pg_roles r ON r.oid = m.roleid
		JOIN pg_roles u ON u.oid = m.member
		WHERE u.rolname = 'alveola'`)
	require.NoError(t, err)
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (membership, error) {
		var m membership
		err := row.Scan(&m.role, &m.login, &m.inherit, &m.setRole)
		return m, err
	})
	require.NoError(t, err)
	byRole := map[string]membership{}
	for _, m := range got {
		byRole[m.role] = m
	}

	app, ok := byRole[AppRole]
	require.True(t, ok, "alveola входит в alveola_app")
	assert.True(t, app.inherit, "рабочая роль — с наследованием")
	assert.False(t, app.login)

	service := append([]string{}, "alveola_audit_writer")
	for _, r := range SystemRoles {
		service = append(service, string(r))
	}
	for _, name := range service {
		m, ok := byRole[name]
		if !assert.True(t, ok, "alveola входит в %s", name) {
			continue
		}
		assert.False(t, m.inherit, "%s — без наследования", name)
		assert.True(t, m.setRole, "%s — с правом SET ROLE", name)
		assert.False(t, m.login, "%s — NOLOGIN", name)
	}
	// Группа схемы notifications: монолит читает схему, пока модуль в
	// его процессе. Наследование, как у рабочей роли, и без SET ROLE:
	// отдельной роли для переключения здесь нет (migrate service-access).
	group, ok := byRole[NotificationsGroup]
	require.True(t, ok, "alveola входит в %s, пока модуль не выделен", NotificationsGroup)
	assert.True(t, group.inherit, "группа схемы — с наследованием")
	assert.False(t, group.setRole, "группа схемы — без SET ROLE")
	assert.False(t, group.login)
	// Группы схем ingestion (R2.5.3), rules и runtime (R2.5.4) — так же,
	// пока модули в процессе.
	for _, g := range []string{IngestionGroup, RulesGroup, RuntimeGroup} {
		m, ok := byRole[g]
		require.True(t, ok, "alveola входит в %s, пока модуль не выделен", g)
		assert.True(t, m.inherit, "%s — с наследованием", g)
		assert.False(t, m.setRole, "%s — без SET ROLE", g)
	}
	assert.Len(t, byRole, len(service)+len(ServiceGroups)+1, "других членств у alveola нет")
}

// 00-conventions.md, раздел 10.1: разрешительная политика служебной
// роли НЕ действует на запросы рабочей роли. Политика привязки (И-1)
// открывает непривязанные строки alveola_binder; под InTenantTx они
// невидимы, под InSystemTx(RoleBinder) — видимы.
func TestServiceRolePolicyIsNotInherited(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 2)
	adm := admin(t, f.db)
	_, err := adm.Exec(t.Context(), `
		GRANT USAGE ON SCHEMA testkit TO alveola_binder;
		GRANT SELECT ON testkit.tenant_probe TO alveola_binder;
		CREATE POLICY binder_unbound ON testkit.tenant_probe
			FOR SELECT TO alveola_binder USING (tenant_id IS NULL);
		INSERT INTO testkit.tenant_probe (probe_id, tenant_id, payload)
			VALUES (gen_random_uuid(), NULL, 'непривязанное')`)
	require.NoError(t, err)
	insertProbe(t, f.pool, f.a, "привязанное к A")

	require.NoError(t, f.pool.InTenantTx(t.Context(), f.a, func(tx pgx.Tx) error {
		got, err := tenantsVisible(t.Context(), tx)
		require.NoError(t, err)
		assert.Equal(t, []uuid.UUID{f.a}, got, "рабочая роль не видит непривязанных строк")
		return nil
	}))

	// И-1 tenant-isolation.md: служебная роль видит только непривязанные.
	require.NoError(t, f.pool.InSystemTx(t.Context(), RoleBinder, func(tx pgx.Tx) error {
		var n int
		require.NoError(t, tx.QueryRow(t.Context(),
			`SELECT count(*) FROM testkit.tenant_probe WHERE tenant_id IS NULL`).Scan(&n))
		assert.Equal(t, 1, n)
		var total int
		require.NoError(t, tx.QueryRow(t.Context(), `SELECT count(*) FROM testkit.tenant_probe`).Scan(&total))
		assert.Equal(t, 1, total, "привязанные строки служебной роли не видны")
		return nil
	}))
}

// InSystemTenantTx: служебная роль с контекстом — привязка присваивает
// только текущую организацию (политика И-1 WITH CHECK).
//
// Политика разбита на две, а не записана одной FOR ALL, как в строке И-1
// реестра: UPDATE с условием WHERE требует права чтения, и PostgreSQL
// проверяет НОВУЮ строку ещё и по USING политик SELECT. При USING
// (tenant_id IS NULL) привязанная строка этой проверки не проходит, и
// привязка невозможна (ошибка 42501). Поэтому чтение разрешено для
// непривязанных строк и строк текущей организации, а изменение — только
// непривязанных.
func TestInSystemTenantTx_BinderAssignsOnlyContextTenant(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 2)
	adm := admin(t, f.db)
	probe := uuid.New()
	_, err := adm.Exec(t.Context(), `
		GRANT USAGE ON SCHEMA testkit TO alveola_binder;
		GRANT SELECT, UPDATE ON testkit.tenant_probe TO alveola_binder;
		CREATE POLICY binder_read ON testkit.tenant_probe
			FOR SELECT TO alveola_binder
			USING (tenant_id IS NULL
			       OR tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
		CREATE POLICY binder_bind ON testkit.tenant_probe
			FOR UPDATE TO alveola_binder
			USING (tenant_id IS NULL)
			WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)`)
	require.NoError(t, err)
	_, err = adm.Exec(t.Context(),
		`INSERT INTO testkit.tenant_probe (probe_id, tenant_id, payload) VALUES ($1, NULL, 'x')`, probe)
	require.NoError(t, err)

	bind := func(to uuid.UUID) error {
		// И-1 tenant-isolation.md: привязка непривязанной строки.
		return f.pool.InSystemTenantTx(t.Context(), RoleBinder, f.a, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(),
				`UPDATE testkit.tenant_probe SET tenant_id = $1 WHERE probe_id = $2`, to, probe)
			return err
		})
	}
	assert.Equal(t, "42501", pgCode(bind(f.b)), "чужая организация отвергается WITH CHECK")
	require.NoError(t, bind(f.a))

	require.NoError(t, f.pool.InTenantTx(t.Context(), f.a, func(tx pgx.Tx) error {
		got, err := tenantsVisible(t.Context(), tx)
		assert.Equal(t, []uuid.UUID{f.a}, got, "строка привязана к A")
		return err
	}))
}

// LeaveSystemRole (R0.5.2): после служебной части транзакция продолжается
// от пользователя приложения с тем же контекстом организации — видны
// только её строки, и запись чужой организации отвергается политикой, как
// в InTenantTx. Служебная роль на соединении не остаётся.
func TestLeaveSystemRole(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 1)
	insertProbe(t, f.pool, f.a, "a")
	insertProbe(t, f.pool, f.b, "b")

	// И-1 tenant-isolation.md: служебная часть, затем возврат к рабочей роли.
	require.NoError(t, f.pool.InSystemTenantTx(t.Context(), RoleBinder, f.a, func(tx pgx.Tx) error {
		var user string
		require.NoError(t, tx.QueryRow(t.Context(), `SELECT current_user`).Scan(&user))
		assert.Equal(t, "alveola_binder", user)

		require.NoError(t, LeaveSystemRole(t.Context(), tx))
		require.NoError(t, tx.QueryRow(t.Context(), `SELECT current_user`).Scan(&user))
		assert.Equal(t, "alveola", user)
		got, err := tenantsVisible(t.Context(), tx)
		require.NoError(t, err)
		assert.Equal(t, []uuid.UUID{f.a}, got, "общая политика с контекстом A")
		_, err = tx.Exec(t.Context(), `INSERT INTO testkit.tenant_probe (probe_id, tenant_id, payload) VALUES ($1, $2, 'x')`,
			uuid.New(), f.a)
		return err
	}))
	err := f.pool.InSystemTenantTx(t.Context(), RoleBinder, f.a, func(tx pgx.Tx) error {
		require.NoError(t, LeaveSystemRole(t.Context(), tx))
		_, err := tx.Exec(t.Context(), `INSERT INTO testkit.tenant_probe (probe_id, tenant_id, payload) VALUES ($1, $2, 'x')`,
			uuid.New(), f.b)
		return err
	})
	assert.Equal(t, "42501", pgCode(err), "запись чужой организации отвергается WITH CHECK")

	require.NoError(t, f.pool.InPlatformTx(t.Context(), func(tx pgx.Tx) error {
		var user string
		require.NoError(t, tx.QueryRow(t.Context(), `SELECT current_user`).Scan(&user))
		assert.Equal(t, "alveola", user, "следующая транзакция соединения — от alveola")
		return nil
	}))
}

func TestInSystemTx_UnknownRole(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 1)
	for _, role := range []SystemRole{"postgres", "alveola_owner", "alveola_app", "alveola_audit_writer", ""} {
		err := f.pool.InSystemTx(t.Context(), role, func(pgx.Tx) error { return nil })
		assert.ErrorIs(t, err, ErrUnknownSystemRole, "роль %q", role)
		err = f.pool.InSystemTenantTx(t.Context(), role, f.a, func(pgx.Tx) error { return nil })
		assert.ErrorIs(t, err, ErrUnknownSystemRole, "роль %q", role)
	}
}

// SET LOCAL ROLE действует только внутри транзакции: следующая
// транзакция того же соединения снова выполняется от alveola.
func TestInSystemTx_RoleEndsWithTransaction(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 1)
	for _, role := range SystemRoles {
		var inside string
		require.NoError(t, f.pool.InSystemTx(t.Context(), role, func(tx pgx.Tx) error {
			return tx.QueryRow(t.Context(), `SELECT current_user`).Scan(&inside)
		}))
		assert.Equal(t, string(role), inside)
	}
	var after string
	require.NoError(t, f.pool.InTenantTx(t.Context(), f.a, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT current_user`).Scan(&after)
	}))
	assert.Equal(t, "alveola", after)
}

// Шаг 7 tenant-isolation.md, раздел 6: утечка контекста через пул.
// После InTenantTx(A) на ТОМ ЖЕ соединении выполняется запрос в обход
// InTenantTx — ожидается нуль строк без ошибки. Без NULLIF запрос упал
// бы с ошибкой разбора uuid (настройка вернулась к пустой строке), с
// set_config(..., false) — вернул бы строки A.
func TestPoolDoesNotLeakTenantContext(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 1) // одно соединение: следующий запрос — на нём же
	insertProbe(t, f.pool, f.a, "строка A")

	var pidInside int32
	require.NoError(t, f.pool.InTenantTx(t.Context(), f.a, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT pg_backend_pid()`).Scan(&pidInside)
	}))

	conn, err := f.pool.pool.Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	var pidOutside int32
	var setting *string
	require.NoError(t, conn.QueryRow(t.Context(),
		`SELECT pg_backend_pid(), current_setting('app.tenant_id', true)`).Scan(&pidOutside, &setting))
	require.Equal(t, pidInside, pidOutside, "запрос выполняется на том же соединении")
	require.NotNil(t, setting)
	assert.Empty(t, *setting, "настройка вернулась к пустой строке, а не к NULL")

	var n int
	err = conn.QueryRow(t.Context(), `SELECT count(*) FROM testkit.tenant_probe`).Scan(&n)
	require.NoError(t, err, "без контекста — пустая выборка, а не ошибка разбора uuid")
	assert.Zero(t, n, "строки A не видны в обход InTenantTx")
}

// Шаг 8 tenant-isolation.md, раздел 6: конкурентные запросы двух
// организаций через общий пул — ни один ответ не содержит чужих строк.
func TestConcurrentTenantsShareNoRows(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 4)
	for i := range 5 {
		insertProbe(t, f.pool, f.a, "a")
		insertProbe(t, f.pool, f.b, "b")
		_ = i
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var queries, leaks atomic.Int64
	var wg sync.WaitGroup
	for w := range 8 {
		tenant := f.a
		if w%2 == 1 {
			tenant = f.b
		}
		wg.Go(func() {
			for ctx.Err() == nil {
				err := f.pool.InTenantTx(ctx, tenant, func(tx pgx.Tx) error {
					got, err := tenantsVisible(ctx, tx)
					if err != nil {
						return err
					}
					for _, id := range got {
						if id != tenant {
							leaks.Add(1)
						}
					}
					if len(got) != 5 {
						leaks.Add(1)
					}
					return nil
				})
				if err != nil && ctx.Err() == nil {
					t.Errorf("запрос организации %s: %v", tenant, err)
					return
				}
				queries.Add(1)
			}
		})
	}
	wg.Wait()
	assert.Zero(t, leaks.Load(), "ответ содержит чужие строки")
	assert.Greater(t, queries.Load(), int64(100), "нагрузка достаточна для перемешивания соединений")
}

// Консультативная блокировка: вторая транзакция с тем же ключом ждёт
// завершения первой.
func TestWithAdvisoryLock_Serializes(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 4)
	const key = 20401
	entered := make(chan struct{})
	release := make(chan struct{})
	var order []string
	var mu sync.Mutex
	record := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }

	var wg sync.WaitGroup
	wg.Go(func() {
		assert.NoError(t, f.pool.WithAdvisoryLock(t.Context(), key, func(pgx.Tx) error {
			close(entered)
			<-release
			record("первая")
			return nil
		}))
	})
	<-entered
	wg.Go(func() {
		assert.NoError(t, f.pool.WithAdvisoryLock(t.Context(), key, func(pgx.Tx) error {
			record("вторая")
			return nil
		}))
	})
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	assert.Empty(t, order, "вторая ждёт блокировку")
	mu.Unlock()
	close(release)
	wg.Wait()
	assert.Equal(t, []string{"первая", "вторая"}, order)

	// Ожидание прерывается отменой контекста.
	held := make(chan struct{})
	done := make(chan struct{})
	go func() {
		_ = f.pool.WithAdvisoryLock(t.Context(), key, func(pgx.Tx) error { //nolint:errcheck // держатель блокировки
			close(held)
			<-done
			return nil
		})
	}()
	<-held
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	err := f.pool.WithAdvisoryLock(ctx, key, func(pgx.Tx) error { return nil })
	close(done)
	assert.Error(t, err, "ожидание блокировки прерывается отменой контекста")
}

func TestNew_BadDSNDoesNotLeakSecret(t *testing.T) {
	t.Parallel()
	_, _, err := New(t.Context(), config.PG{DSN: "postgres://alveola:s3cr3t@%zz/db", MaxConns: 1})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "s3cr3t")
}
