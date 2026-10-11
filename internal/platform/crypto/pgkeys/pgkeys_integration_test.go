//go:build integration

package pgkeys_test

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

func pool(t *testing.T) (*pg.Pool, testkit.PostgresDB) {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	p, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	return p, db
}

// Ключи организаций над platform.tenant_keys: шифрование создаёт версию
// 1, ротация — версию 2, оба значения читаются; в таблице — только
// обёрнутые ключи с отпечатком мастер-ключа, по строке на версию.
func TestStore_TenantKeys(t *testing.T) {
	t.Parallel()
	p, db := pool(t)
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, pgkeys.New(p))
	require.NoError(t, err)
	tenant := uuid.New()

	v1, err := keys.Seal(t.Context(), tenant, []byte("first"), []byte("row"))
	require.NoError(t, err)
	version, err := keys.Rotate(t.Context(), tenant)
	require.NoError(t, err)
	assert.Equal(t, int32(2), version)
	v2, err := keys.Seal(t.Context(), tenant, []byte("second"), []byte("row"))
	require.NoError(t, err)
	for sealed, want := range map[string]string{string(v1): "first", string(v2): "second"} {
		got, err := keys.Open(t.Context(), tenant, []byte(sealed), []byte("row"))
		require.NoError(t, err)
		assert.Equal(t, want, string(got))
	}

	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	rows, err := admin.Query(t.Context(),
		`SELECT version, octet_length(wrapped_key), kek_id FROM platform.tenant_keys WHERE tenant_id = $1 ORDER BY version`, tenant)
	require.NoError(t, err)
	type row struct {
		version, length int32
		kek             string
	}
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		return x, r.Scan(&x.version, &x.length, &x.kek)
	})
	require.NoError(t, err)
	kek := crypto.KEKID(testkit.TestMasterKey)
	assert.Equal(t, []row{{1, 61, kek}, {2, 61, kek}}, got, "обёрнутый ключ: формат, nonce, 32 байта ключа, тег")
}

// Изоляция и неизменяемость (tenant-isolation.md, раздел 3): ключ
// организации A не виден в контексте B; изменить или удалить ключ
// рабочая роль не может — уничтожение ключа не в её власти (R1.5.4).
func TestStore_IsolatedAndImmutable(t *testing.T) {
	t.Parallel()
	p, _ := pool(t)
	store := pgkeys.New(p)
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, store)
	require.NoError(t, err)
	a, b := uuid.New(), uuid.New()
	_, err = keys.Seal(t.Context(), a, []byte("a"), nil)
	require.NoError(t, err)

	_, ok, err := store.Latest(t.Context(), b)
	require.NoError(t, err)
	assert.False(t, ok, "ключ A не виден в контексте B")
	err = p.InTenantTx(t.Context(), b, func(tx pgx.Tx) error {
		var n int
		require.NoError(t, tx.QueryRow(t.Context(), `SELECT count(*) FROM platform.tenant_keys`).Scan(&n))
		assert.Zero(t, n)
		return nil
	})
	require.NoError(t, err)

	for _, q := range []string{
		`UPDATE platform.tenant_keys SET kek_id = 'x'`,
		`DELETE FROM platform.tenant_keys`,
	} {
		err := p.InTenantTx(t.Context(), a, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), q)
			return err
		})
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr, q)
		assert.Equal(t, "42501", pgErr.Code, "%s: нет права", q)
	}

	created, err := store.Insert(t.Context(), a, crypto.WrappedKey{Version: 1, Wrapped: []byte{1}, KEKID: "x"})
	require.NoError(t, err)
	assert.False(t, created, "существующая версия не перезаписывается")
}
