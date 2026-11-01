//go:build integration

package baokeys_test

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/baokeys"
	"alveola/internal/platform/openbao"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

func newStore(t *testing.T, legacy crypto.KeyStore) *baokeys.Store {
	t.Helper()
	cfg := testkit.OpenBao(t)
	c, err := openbao.New(cfg)
	require.NoError(t, err)
	return baokeys.New(c.KV(cfg.KeysMount), legacy)
}

// memStore — прежнее хранилище ключей (platform.tenant_keys) в памяти.
type memStore struct {
	mu   sync.Mutex
	keys map[uuid.UUID][]crypto.WrappedKey
}

func (m *memStore) Latest(_ context.Context, t uuid.UUID) (crypto.WrappedKey, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ks := m.keys[t]
	if len(ks) == 0 {
		return crypto.WrappedKey{}, false, nil
	}
	return ks[len(ks)-1], true, nil
}

func (m *memStore) Version(_ context.Context, t uuid.UUID, v int32) (crypto.WrappedKey, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range m.keys[t] {
		if k.Version == v {
			return k, true, nil
		}
	}
	return crypto.WrappedKey{}, false, nil
}

func (m *memStore) Insert(_ context.Context, t uuid.UUID, k crypto.WrappedKey) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys[t] = append(m.keys[t], k)
	return true, nil
}

// TC-KEYS-01. Версия записывается один раз: повторная запись с другим содержимым
// отвергается (created = false), прочитанное — первое записанное;
// последняя — старшая; ключ другой организации не виден.
func TestStore_InsertOnce(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	ctx := t.Context()
	tenant, other := uuid.New(), uuid.New()
	_, ok, err := s.Latest(ctx, tenant)
	require.NoError(t, err)
	assert.False(t, ok)

	v1 := crypto.WrappedKey{Version: 1, Wrapped: []byte("wrapped-1"), KEKID: "kek-a"}
	created, err := s.Insert(ctx, tenant, v1)
	require.NoError(t, err)
	assert.True(t, created)
	created, err = s.Insert(ctx, tenant, crypto.WrappedKey{Version: 1, Wrapped: []byte("другой"), KEKID: "kek-b"})
	require.NoError(t, err)
	assert.False(t, created, "версия уже есть")
	got, ok, err := s.Version(ctx, tenant, 1)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, v1, got, "записанная версия не перезаписана")

	v2 := crypto.WrappedKey{Version: 2, Wrapped: []byte("wrapped-2"), KEKID: "kek-a"}
	_, err = s.Insert(ctx, tenant, v2)
	require.NoError(t, err)
	latest, ok, err := s.Latest(ctx, tenant)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, v2, latest)
	vs, err := s.Versions(ctx, tenant)
	require.NoError(t, err)
	assert.Equal(t, []int32{1, 2}, vs)

	_, ok, err = s.Latest(ctx, other)
	require.NoError(t, err)
	assert.False(t, ok, "ключ другой организации не виден")
}

// TC-KEYS-01. crypto.TenantKeys над OpenBao: шифрование, ротация (прежняя версия
// читается), уничтожение — шифротексты всех версий нечитаемы, следующая
// запись создаёт ключ заново (версия 1).
func TestStore_TenantKeys(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	ctx := t.Context()
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, s)
	require.NoError(t, err)
	tenant := uuid.New()
	first, err := keys.Seal(ctx, tenant, []byte("owner@example.test"), []byte("email"))
	require.NoError(t, err)
	version, err := keys.Rotate(ctx, tenant)
	require.NoError(t, err)
	assert.Equal(t, int32(2), version)
	second, err := keys.Seal(ctx, tenant, []byte("ops@example.test"), []byte("email"))
	require.NoError(t, err)
	for want, sealed := range map[string][]byte{"owner@example.test": first, "ops@example.test": second} {
		plain, err := keys.Open(ctx, tenant, sealed, []byte("email"))
		require.NoError(t, err)
		assert.Equal(t, want, string(plain))
	}

	require.NoError(t, s.Destroy(ctx, tenant))
	for _, sealed := range [][]byte{first, second} {
		_, err := keys.Open(ctx, tenant, sealed, []byte("email"))
		require.ErrorIs(t, err, crypto.ErrKeyUnavailable)
	}
	vs, err := s.Versions(ctx, tenant)
	require.NoError(t, err)
	assert.Empty(t, vs)
	require.NoError(t, s.Destroy(ctx, tenant), "повтор уничтожения — не ошибка")
}

// Ключи, ещё не перенесённые из базы: чтение версии, которой нет в
// OpenBao, — из прежнего хранилища; последняя — старшая из обоих (перенос
// прерван после версии 1 — версия 2 только в базе, следующая — 3);
// запись — только в OpenBao.
func TestStore_LegacyFallback(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()
	v1 := crypto.WrappedKey{Version: 1, Wrapped: []byte("w1"), KEKID: "kek"}
	v2 := crypto.WrappedKey{Version: 2, Wrapped: []byte("w2"), KEKID: "kek"}
	legacy := &memStore{keys: map[uuid.UUID][]crypto.WrappedKey{tenant: {v1, v2}}}
	s := newStore(t, legacy)
	ctx := t.Context()

	latest, ok, err := s.Latest(ctx, tenant)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, v2, latest, "в OpenBao пусто — последняя из базы")
	got, ok, err := s.Version(ctx, tenant, 1)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, v1, got)

	_, err = s.Insert(ctx, tenant, v1)
	require.NoError(t, err)
	latest, _, err = s.Latest(ctx, tenant)
	require.NoError(t, err)
	assert.Equal(t, v2, latest, "перенесена только версия 1 — последняя всё ещё версия 2 из базы")

	v3 := crypto.WrappedKey{Version: 3, Wrapped: []byte("w3"), KEKID: "kek"}
	_, err = s.Insert(ctx, tenant, v3)
	require.NoError(t, err)
	latest, _, err = s.Latest(ctx, tenant)
	require.NoError(t, err)
	assert.Equal(t, v3, latest)
	assert.Len(t, legacy.keys[tenant], 2, "запись — не в базу")
}

// Пометка уничтожения: первая попытка записывает свой идентификатор,
// повтор получает его же; после стирания ключей пометки нет.
func TestStore_DestructionMarker(t *testing.T) {
	t.Parallel()
	s := newStore(t, nil)
	ctx := t.Context()
	tenant := uuid.New()
	_, err := s.Insert(ctx, tenant, crypto.WrappedKey{Version: 1, Wrapped: []byte("w"), KEKID: "kek"})
	require.NoError(t, err)
	first, second := uuid.New(), uuid.New()
	got, err := s.Destruction(ctx, tenant, first)
	require.NoError(t, err)
	assert.Equal(t, first, got)
	got, err = s.Destruction(ctx, tenant, second)
	require.NoError(t, err)
	assert.Equal(t, first, got, "повтор — идентификатор первой попытки")
	vs, err := s.Versions(ctx, tenant)
	require.NoError(t, err)
	assert.Equal(t, []int32{1}, vs, "пометка — не версия ключа")

	require.NoError(t, s.Destroy(ctx, tenant))
	third := uuid.New()
	got, err = s.Destruction(ctx, tenant, third)
	require.NoError(t, err)
	assert.Equal(t, third, got, "после стирания пометки нет")
}
