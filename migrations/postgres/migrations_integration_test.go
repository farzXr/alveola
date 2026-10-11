//go:build integration

package postgres_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	identitydomain "alveola/internal/identity/domain"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/testkit"
	tenantdomain "alveola/internal/tenant/domain"
	pgmigrations "alveola/migrations/postgres"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// База теста клонируется из шаблона, к которому testkit уже применил
// миграции: status показывает их применёнными, повторный up ничего не
// делает.
func TestRun_StatusAndIdempotentUp(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)

	var out bytes.Buffer
	require.NoError(t, pgmigrations.Run(t.Context(), db.OwnerDSN, pgmigrations.CommandStatus, &out))
	entries, err := pgmigrations.FS.ReadDir(".")
	require.NoError(t, err)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") {
			assert.Contains(t, out.String(), e.Name())
		}
	}
	assert.NotContains(t, out.String(), "не применена")

	out.Reset()
	require.NoError(t, pgmigrations.Run(t.Context(), db.OwnerDSN, pgmigrations.CommandUp, &out))
	assert.Contains(t, out.String(), "новых миграций нет")
}

// Миграция журнала аудита откат отвергает: down не удаляет журнал
// (NFR-AUD-1). Миграции после неё откатываются по одной, пока откат не
// дойдёт до журнала; сама она и все предшествующие остаются применёнными.
func TestRun_DownRefusedForAuditLog(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)
	var out bytes.Buffer

	var err error
	for range 100 { // больше, чем миграций: цикл кончается ошибкой отката
		if err = pgmigrations.Run(t.Context(), db.OwnerDSN, pgmigrations.CommandDown, &out); err != nil {
			break
		}
	}
	require.Error(t, err)
	assert.Contains(t, err.Error(), "журнал аудита не удаляется откатом миграции")

	out.Reset()
	require.NoError(t, pgmigrations.Run(t.Context(), db.OwnerDSN, pgmigrations.CommandStatus, &out))
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		// Номер миграции — до первого подчёркивания; номера одной длины
		// сравниваются как строки.
		if version, _, _ := strings.Cut(line, "_"); version <= "0020701" {
			assert.NotContains(t, line, "не применена", "миграция до журнала аудита включительно применена")
		}
	}
}

// Схема platform существует, её USAGE есть у рабочей роли и нет у PUBLIC;
// новая функция владельца не исполняется рабочей ролью без явного права.
func TestPlatformSchemaAndFunctionDefaults(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)
	owner, err := pgx.Connect(t.Context(), db.OwnerDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, owner.Close(context.Background())) })

	var appUsage, publicUsage bool
	require.NoError(t, owner.QueryRow(t.Context(), `
		SELECT has_schema_privilege('alveola_app', 'platform', 'USAGE'),
		       EXISTS (SELECT 1 FROM pg_namespace n, aclexplode(n.nspacl) a
		               WHERE n.nspname = 'platform' AND a.grantee = 0)`).Scan(&appUsage, &publicUsage))
	assert.True(t, appUsage)
	assert.False(t, publicUsage)

	_, err = owner.Exec(t.Context(), `CREATE FUNCTION platform.probe() RETURNS int LANGUAGE sql AS 'SELECT 1'`)
	require.NoError(t, err)
	var canExecute bool
	require.NoError(t, owner.QueryRow(t.Context(),
		`SELECT has_function_privilege('alveola', 'platform.probe()', 'EXECUTE')`).Scan(&canExecute))
	assert.False(t, canExecute, "EXECUTE не выдаётся PUBLIC по умолчанию (И-2)")
}

func TestRun_UnknownCommand(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)
	err := pgmigrations.Run(t.Context(), db.OwnerDSN, "redo", &bytes.Buffer{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `неизвестная команда миграций "redo"`)
}

// Таблицы river создаёт Go-миграция: status называет её по имени, у
// рабочей роли есть права на таблицы, последовательности и функции river
// и нет прав на остальные таблицы схемы platform, кроме журнала доставок
// и ключей организаций (R0.8.1: под RLS по tenant_id, только чтение и
// вставка).
func TestRiverMigration(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)

	var out bytes.Buffer
	require.NoError(t, pgmigrations.Run(t.Context(), db.OwnerDSN, pgmigrations.CommandStatus, &out))
	assert.Contains(t, out.String(), "0020902_platform_river.go")

	owner, err := pgx.Connect(t.Context(), db.OwnerDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, owner.Close(context.Background())) })
	var version int
	require.NoError(t, owner.QueryRow(t.Context(),
		`SELECT max(version) FROM platform.river_migration WHERE line = 'main'`).Scan(&version))
	assert.Equal(t, 8, version, "версия river закреплена миграцией")

	for _, obj := range []struct{ query, name string }{
		{`SELECT has_table_privilege('alveola_app', 'platform.river_job', 'SELECT,INSERT,UPDATE,DELETE')`, "river_job"},
		{`SELECT has_table_privilege('alveola_app', 'platform.river_leader', 'SELECT,INSERT,UPDATE,DELETE')`, "river_leader"},
		{`SELECT has_table_privilege('alveola_app', 'platform.river_queue', 'SELECT,INSERT,UPDATE,DELETE')`, "river_queue"},
		{`SELECT has_sequence_privilege('alveola_app', 'platform.river_job_id_seq', 'USAGE')`, "river_job_id_seq"},
		{`SELECT has_function_privilege('alveola_app',
		     'platform.river_job_state_in_bitmask(bit, platform.river_job_state)', 'EXECUTE')`, "river_job_state_in_bitmask"},
	} {
		var ok bool
		require.NoError(t, owner.QueryRow(t.Context(), obj.query).Scan(&ok))
		assert.True(t, ok, "права рабочей роли на %s", obj.name)
	}

	// Права выданы поимённо: прочие таблицы схемы рабочей роли недоступны.
	rows, err := owner.Query(t.Context(), `
		SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'platform' AND c.relkind = 'r'
		  AND has_table_privilege('alveola_app', c.oid, 'SELECT')
		ORDER BY 1`)
	require.NoError(t, err)
	readable, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	for _, name := range readable {
		assert.True(t, strings.HasPrefix(name, "river_") || name == "bus_deliveries" || name == "tenant_keys",
			"рабочая роль читает platform.%s", name)
	}
}

// Перенос адресов учётных записей в шифротекст (R0.10.8, FR-28c):
// база в состоянии до R0.10.8 с открытыми адресами участника,
// приглашения и профиля. Без ключей миграция переноса отказывает и
// называет, что нужно; с ключами — каждый адрес становится шифротекстом
// (и имитовставкой у участника и приглашения), который открывают поля с
// метками модулей tenant и identity, открытые колонки удалены, FORCE ROW
// LEVEL SECURITY на месте.
func TestRun_AccountEmailsSealed(t *testing.T) {
	t.Parallel()
	db := testkit.PostgresDatabase(t)
	ctx := t.Context()
	var out bytes.Buffer
	admin, err := pgx.Connect(ctx, db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	// Откат до переноса (0100803): все миграции после 0100802 — их число
	// растёт с задачами (R1.1.3 добавила 1010301), поэтому — по номеру
	// версии, а не фиксированным числом шагов.
	for {
		var current int64
		require.NoError(t, admin.QueryRow(ctx, `SELECT max(version_id) FROM goose_db_version`).Scan(&current))
		if current <= 100802 {
			break
		}
		require.NoError(t, pgmigrations.Run(ctx, db.OwnerDSN, pgmigrations.CommandDown, &out))
	}
	tenant, user, invitation := uuid.New(), uuid.New(), uuid.New()
	for _, ins := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO tenants.tenants (tenant_id, name, plan, status, trial_ends_at)
		  VALUES ($1, 'Школа', 'TRIAL', 'TRIAL', now() + interval '14 days')`, []any{tenant}},
		{`INSERT INTO tenants.users (user_id, tenant_id, idp_subject_id, email, org_role, status)
		  VALUES ($1, $2, $3, 'owner@example.test', 'OWNER', 'ACTIVE')`, []any{user, tenant, user.String()}},
		{`INSERT INTO tenants.invitations (invitation_id, tenant_id, email, role, token_hash, invited_by_user_id,
		                                  status, expires_at)
		  VALUES ($1, $2, 'guest@example.test', 'VIEWER', repeat('a', 64), $3, 'PENDING', now() + interval '7 days')`,
			[]any{invitation, tenant, user}},
		{`INSERT INTO profiles.profiles (user_id, tenant_id, idp_subject_id, email, status)
		  VALUES ($1, $2, $3, 'owner@example.test', 'ACTIVE')`, []any{user, tenant, user.String()}},
	} {
		_, err = admin.Exec(ctx, ins.query, ins.args...)
		require.NoError(t, err, ins.query)
	}

	err = pgmigrations.Run(ctx, db.OwnerDSN, pgmigrations.CommandUp, &out)
	require.Error(t, err, "без ключей перенос невозможен")
	assert.Contains(t, err.Error(), "адресов открытым текстом: 3")

	require.NoError(t, pgmigrations.Run(ctx, db.OwnerDSN, pgmigrations.CommandUp, &out,
		pgmigrations.WithFieldKeys(testkit.TestMasterKey, testkit.TestHMACKey)))
	assert.Contains(t, out.String(), "0100803_tenants_account_email_backfill.go")

	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, keyStore{conn: admin})
	require.NoError(t, err)
	mac, err := crypto.NewMAC(testkit.TestHMACKey)
	require.NoError(t, err)
	account := crypto.NewField(keys, mac, tenantdomain.AccountEmailField)
	profile := crypto.NewField(keys, nil, identitydomain.EmailField)
	for _, c := range []struct {
		query string
		row   uuid.UUID
		field *crypto.Field
		email string
	}{
		{`SELECT email_ciphertext, email_hmac FROM tenants.users WHERE user_id = $1`, user, account, "owner@example.test"},
		{`SELECT email_ciphertext, email_hmac FROM tenants.invitations WHERE invitation_id = $1`, invitation, account, "guest@example.test"},
		{`SELECT email_ciphertext, NULL::bytea FROM profiles.profiles WHERE user_id = $1`, user, profile, "owner@example.test"},
	} {
		var sealed, sum []byte
		require.NoError(t, admin.QueryRow(ctx, c.query, c.row).Scan(&sealed, &sum))
		got, err := c.field.Open(ctx, tenant, c.row, sealed)
		require.NoError(t, err, c.query)
		assert.Equal(t, c.email, got)
		if sum != nil {
			want, err := c.field.Lookup(tenant, c.email)
			require.NoError(t, err)
			assert.Equal(t, want, sum, "имитовставка адреса")
		}
	}
	var plaintext int
	require.NoError(t, admin.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE (table_schema, table_name) IN (('tenants', 'users'), ('tenants', 'invitations'), ('profiles', 'profiles'))
		  AND column_name = 'email'`).Scan(&plaintext))
	assert.Zero(t, plaintext, "открытых колонок адреса нет")
	var unforced int
	require.NoError(t, admin.QueryRow(ctx, `
		SELECT count(*) FROM pg_class
		WHERE oid IN ('tenants.users'::regclass, 'tenants.invitations'::regclass, 'profiles.profiles'::regclass,
		              'platform.tenant_keys'::regclass)
		  AND NOT relforcerowsecurity`).Scan(&unforced))
	assert.Zero(t, unforced, "FORCE ROW LEVEL SECURITY восстановлен")
}

// keyStore — ключи организаций для проверки: соединение суперпользователя
// (RLS не действует), запросы с организацией в аргументах.
type keyStore struct{ conn *pgx.Conn }

func (s keyStore) Latest(ctx context.Context, tenantID uuid.UUID) (crypto.WrappedKey, bool, error) {
	return s.one(ctx, `SELECT version, wrapped_key, kek_id FROM platform.tenant_keys WHERE tenant_id = $1
		ORDER BY version DESC LIMIT 1`, tenantID)
}

func (s keyStore) Version(ctx context.Context, tenantID uuid.UUID, version int32) (crypto.WrappedKey, bool, error) {
	return s.one(ctx, `SELECT version, wrapped_key, kek_id FROM platform.tenant_keys WHERE tenant_id = $1 AND version = $2`,
		tenantID, version)
}

func (keyStore) Insert(context.Context, uuid.UUID, crypto.WrappedKey) (bool, error) {
	return false, errors.New("проверка ключей не создаёт")
}

func (s keyStore) one(ctx context.Context, query string, args ...any) (crypto.WrappedKey, bool, error) {
	var k crypto.WrappedKey
	err := s.conn.QueryRow(ctx, query, args...).Scan(&k.Version, &k.Wrapped, &k.KEKID)
	if errors.Is(err, pgx.ErrNoRows) {
		return crypto.WrappedKey{}, false, nil
	}
	return k, err == nil, err
}
