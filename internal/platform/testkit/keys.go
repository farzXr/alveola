package testkit

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/crypto"
)

// Ключи тестов (R0.8.1): мастер-ключ платформы crypto.master_key и ключ
// имитовставки crypto.hmac_key, которыми пользуются фикстура двух
// организаций и тесты, проверяющие её строки настоящими модулями.
// Только для тестов: значения открыты в исходном коде.
var (
	// TestMasterKey — 32 байта: ключи организаций фикстуры обёрнуты им.
	TestMasterKey = []byte("alveola-test-master-key-32-bytes")
	// TestHMACKey — 32 байта.
	TestHMACKey = []byte("alveola-test-hmac-key-0123456789")
)

// txKeyStore — хранилище ключей организаций (crypto.KeyStore) в
// транзакции фикстуры: ключ организации создаётся той же транзакцией,
// что и её строки, и тем же путём, что pgkeys.Store, — рабочей ролью с
// контекстом организации. pgkeys фикстуре недоступен: он импортирует pg,
// а тесты pg импортируют testkit.
type txKeyStore struct {
	tx pgx.Tx
}

var _ crypto.KeyStore = txKeyStore{}

// Предикат по организации — в запросе, как у pgkeys.Store: фикстура
// работает и под мутацией набора изоляции, снявшей RLS (make
// mutate-isolation), и мутацию убивают проверки изоляции, а не отказ
// фикстуры.
func (s txKeyStore) Latest(ctx context.Context, tenantID uuid.UUID) (crypto.WrappedKey, bool, error) {
	return s.one(ctx, `SELECT version, wrapped_key, kek_id FROM platform.tenant_keys
		WHERE tenant_id = $1 ORDER BY version DESC LIMIT 1`, tenantID)
}

func (s txKeyStore) Version(ctx context.Context, tenantID uuid.UUID, version int32) (crypto.WrappedKey, bool, error) {
	return s.one(ctx, `SELECT version, wrapped_key, kek_id FROM platform.tenant_keys
		WHERE tenant_id = $1 AND version = $2`, tenantID, version)
}

func (s txKeyStore) Insert(ctx context.Context, _ uuid.UUID, k crypto.WrappedKey) (bool, error) {
	tag, err := s.tx.Exec(ctx, `
		INSERT INTO platform.tenant_keys (tenant_id, version, wrapped_key, kek_id)
		VALUES (NULLIF(current_setting('app.tenant_id', true), '')::uuid, $1, $2, $3)
		ON CONFLICT (tenant_id, version) DO NOTHING`, k.Version, k.Wrapped, k.KEKID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (s txKeyStore) one(ctx context.Context, query string, args ...any) (crypto.WrappedKey, bool, error) {
	var k crypto.WrappedKey
	err := s.tx.QueryRow(ctx, query, args...).Scan(&k.Version, &k.Wrapped, &k.KEKID)
	if errors.Is(err, pgx.ErrNoRows) {
		return crypto.WrappedKey{}, false, nil
	}
	return k, err == nil, err
}
