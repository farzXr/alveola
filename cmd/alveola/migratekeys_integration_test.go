//go:build integration

package main

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/baokeys"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/openbao"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

// TC-KEYS-02 (R2.1.4, G5-19): alveola data migrate-keys переносит ключи организаций из
// platform.tenant_keys в OpenBao. У организации A — версии 1 и 2, у B —
// версия 1, а в OpenBao у B уже лежит другая версия 1 (её создал процесс
// с другим хранилищем во время переключения). Перенос: версии A — в
// OpenBao и из базы удалены, шифротексты обеих версий читаются через
// OpenBao; строка B в базе оставлена, подкоманда завершается ошибкой
// конфликта. Повтор ничего не переносит заново.
func TestData_MigrateKeys(t *testing.T) {
	db := testkit.PostgresDatabase(t)
	t.Setenv("ALVEOLA_PG__DSN", db.AppDSN)
	bao := testkit.OpenBao(t)
	t.Setenv("ALVEOLA_CRYPTO__KEYSTORE", "openbao")
	t.Setenv("ALVEOLA_OPENBAO__ADDR", bao.Addr)
	t.Setenv("ALVEOLA_OPENBAO__TOKEN", bao.Token.Reveal())
	t.Setenv("ALVEOLA_OPENBAO__KEYS_MOUNT", bao.KeysMount)
	tenants := testkit.TwoTenants(t, db)
	ctx := t.Context()
	pool, closePool, err := pg.New(ctx, config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	defer closePool()

	legacy, err := crypto.NewTenantKeys(testkit.TestMasterKey, pgkeys.New(pool))
	require.NoError(t, err)
	a, b := tenants.A.ID, tenants.B.ID
	first, err := legacy.Seal(ctx, a, []byte("owner@example.test"), []byte("email"))
	require.NoError(t, err)
	_, err = legacy.Rotate(ctx, a)
	require.NoError(t, err)
	second, err := legacy.Seal(ctx, a, []byte("ops@example.test"), []byte("email"))
	require.NoError(t, err)

	c, err := openbao.New(bao)
	require.NoError(t, err)
	direct := baokeys.New(c.KV(bao.KeysMount), nil)
	_, err = direct.Insert(ctx, b, crypto.WrappedKey{Version: 1, Wrapped: []byte("другой ключ"), KEKID: "kek"})
	require.NoError(t, err)

	admin, err := pgx.Connect(ctx, db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, admin.Close(context.Background())) }()
	rows := func(tenant any) (n int) {
		require.NoError(t, admin.QueryRow(ctx, `SELECT count(*) FROM platform.tenant_keys WHERE tenant_id = $1`, tenant).Scan(&n))
		return n
	}
	require.Equal(t, 2, rows(a))
	require.Equal(t, 1, rows(b))

	for i, wantMoved := range []string{"2", "0"} {
		var out strings.Builder
		err := run(ctx, []string{"data", "migrate-keys"}, &out)
		require.ErrorContains(t, err, "конфликтов версий — 1", "запуск %d", i+1)
		assert.Equal(t, "2", field(t, out.String(), "tenants"))
		assert.Equal(t, wantMoved, field(t, out.String(), "moved"))
		assert.Equal(t, "1", field(t, out.String(), "conflicts"))
	}
	assert.Zero(t, rows(a), "перенесённое удалено из базы")
	assert.Equal(t, 1, rows(b), "конфликтная версия оставлена")
	vs, err := direct.Versions(ctx, a)
	require.NoError(t, err)
	assert.Equal(t, []int32{1, 2}, vs)

	moved, err := crypto.NewTenantKeys(testkit.TestMasterKey, direct)
	require.NoError(t, err)
	for want, sealed := range map[string][]byte{"owner@example.test": first, "ops@example.test": second} {
		plain, err := moved.Open(ctx, a, sealed, []byte("email"))
		require.NoError(t, err)
		assert.Equal(t, want, string(plain), "шифротекст читается ключом из OpenBao")
	}
}
