package crypto

import (
	"bytes"
	"context"
	"encoding/base64"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
)

// memStore — хранилище ключей в памяти; destroy — уничтожение ключа
// организации (то, что сделает R1.5.4).
type memStore struct {
	mu   sync.Mutex
	keys map[uuid.UUID][]WrappedKey
}

func newMemStore() *memStore { return &memStore{keys: map[uuid.UUID][]WrappedKey{}} }

func (s *memStore) Latest(_ context.Context, tenantID uuid.UUID) (WrappedKey, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ks := s.keys[tenantID]
	if len(ks) == 0 {
		return WrappedKey{}, false, nil
	}
	return ks[len(ks)-1], true, nil
}

func (s *memStore) Version(_ context.Context, tenantID uuid.UUID, version int32) (WrappedKey, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range s.keys[tenantID] {
		if k.Version == version {
			return k, true, nil
		}
	}
	return WrappedKey{}, false, nil
}

func (s *memStore) Insert(_ context.Context, tenantID uuid.UUID, k WrappedKey) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.keys[tenantID] {
		if e.Version == k.Version {
			return false, nil
		}
	}
	s.keys[tenantID] = append(s.keys[tenantID], k)
	return true, nil
}

func (s *memStore) destroy(tenantID uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.keys, tenantID)
}

func newTenantKeys(t *testing.T, store KeyStore) *TenantKeys {
	t.Helper()
	k, err := NewTenantKeys(testKey(), store)
	require.NoError(t, err)
	return k
}

// FR-28c, US-611: значение шифруется ключом организации (формат 2, версия
// 1 создаётся при первом шифровании), открытого текста в шифротексте нет,
// обёрнутый ключ — не сам ключ, расшифровка возвращает исходное.
func TestTenantKeys_SealOpen(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	k := newTenantKeys(t, store)
	tenant := uuid.New()
	plain := []byte("owner@example.test")

	sealed, err := k.Seal(t.Context(), tenant, plain, []byte("channel-1"))
	require.NoError(t, err)
	assert.Equal(t, formatTenant, sealed[0])
	assert.Equal(t, []byte{0, 0, 0, 1}, sealed[1:5], "версия ключа — в заголовке")
	assert.NotContains(t, string(sealed), "owner@example.test")

	wk, ok, err := store.Latest(t.Context(), tenant)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, int32(1), wk.Version)
	assert.Equal(t, KEKID(testKey()), wk.KEKID)
	assert.Len(t, wk.Wrapped, 1+12+KeySize+16, "ключ хранится обёрнутым")

	got, err := k.Open(t.Context(), tenant, sealed, []byte("channel-1"))
	require.NoError(t, err)
	assert.Equal(t, plain, got)
}

// Шифротекст привязан к организации и к связанным данным: перенесённый в
// строку другой организации или в другую строку не открывается, даже
// если у другой организации ключ той же версии.
func TestTenantKeys_BoundToTenantAndAAD(t *testing.T) {
	t.Parallel()
	k := newTenantKeys(t, newMemStore())
	a, b := uuid.New(), uuid.New()
	sealed, err := k.Seal(t.Context(), a, []byte("a@example.test"), []byte("row-1"))
	require.NoError(t, err)
	_, err = k.Seal(t.Context(), b, []byte("b@example.test"), []byte("row-1"))
	require.NoError(t, err)

	_, err = k.Open(t.Context(), b, sealed, []byte("row-1"))
	require.ErrorIs(t, err, ErrDecrypt, "другая организация")
	_, err = k.Open(t.Context(), a, sealed, []byte("row-2"))
	require.ErrorIs(t, err, ErrDecrypt, "другая строка")

	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 1
	_, err = k.Open(t.Context(), a, tampered, []byte("row-1"))
	require.ErrorIs(t, err, ErrDecrypt, "повреждение")
}

// Ротация: новая версия шифрует новые значения, значения прежней версии
// читаются без перешифрования.
func TestTenantKeys_Rotate(t *testing.T) {
	t.Parallel()
	k := newTenantKeys(t, newMemStore())
	tenant := uuid.New()
	v1, err := k.Seal(t.Context(), tenant, []byte("old"), nil)
	require.NoError(t, err)

	version, err := k.Rotate(t.Context(), tenant)
	require.NoError(t, err)
	assert.Equal(t, int32(2), version)
	v2, err := k.Seal(t.Context(), tenant, []byte("new"), nil)
	require.NoError(t, err)
	assert.Equal(t, []byte{0, 0, 0, 2}, v2[1:5])

	for sealed, want := range map[string]string{string(v1): "old", string(v2): "new"} {
		got, err := k.Open(t.Context(), tenant, []byte(sealed), nil)
		require.NoError(t, err)
		assert.Equal(t, want, string(got))
	}
}

// FR-47a (задел R1.5.4): уничтоженный ключ организации делает её
// шифротексты нечитаемыми — без перешифрования и без поиска копий;
// данные другой организации не затронуты.
func TestTenantKeys_DestroyedKeyMakesDataUnreadable(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	k := newTenantKeys(t, store)
	gone, kept := uuid.New(), uuid.New()
	sealedGone, err := k.Seal(t.Context(), gone, []byte("x"), nil)
	require.NoError(t, err)
	sealedKept, err := k.Seal(t.Context(), kept, []byte("y"), nil)
	require.NoError(t, err)

	store.destroy(gone)
	_, err = k.Open(t.Context(), gone, sealedGone, nil)
	require.ErrorIs(t, err, ErrKeyUnavailable)
	got, err := k.Open(t.Context(), kept, sealedKept, nil)
	require.NoError(t, err)
	assert.Equal(t, "y", string(got))
}

// Ключ организации, обёрнутый другим мастер-ключом, не разворачивается:
// процесс с чужим crypto.master_key данных не читает.
func TestTenantKeys_ForeignKEK(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	tenant := uuid.New()
	sealed, err := newTenantKeys(t, store).Seal(t.Context(), tenant, []byte("x"), nil)
	require.NoError(t, err)

	other, err := NewTenantKeys(bytes.Repeat([]byte{8}, KeySize), store)
	require.NoError(t, err)
	_, err = other.Open(t.Context(), tenant, sealed, nil)
	require.ErrorIs(t, err, ErrForeignKEK)
}

// Формат: шифротекст ключа платформы (формат 1) и обрывки ключом
// организации не открываются; версия 0 недопустима.
func TestTenantKeys_OpenRejectsFormat(t *testing.T) {
	t.Parallel()
	k := newTenantKeys(t, newMemStore())
	platform, err := New(testKey())
	require.NoError(t, err)
	v1, err := platform.Seal([]byte("x"), nil)
	require.NoError(t, err)
	for name, sealed := range map[string][]byte{
		"формат 1":  v1,
		"короткий":  {formatTenant, 0, 0},
		"версия 0":  {formatTenant, 0, 0, 0, 0, 1, 2, 3},
		"версия >":  {formatTenant, 0xff, 0xff, 0xff, 0xff, 1},
		"без ключа": {formatTenant, 0, 0, 0, 7, 1, 2, 3},
	} {
		_, err := k.Open(t.Context(), uuid.New(), sealed, nil)
		require.Error(t, err, name)
	}
}

// Одновременное первое шифрование двумя процессами: вставка второго не
// проходит, и оба шифруют одной версией ключа — шифротексты обоих
// читаются.
func TestTenantKeys_ConcurrentFirstSeal(t *testing.T) {
	t.Parallel()
	store := newMemStore()
	k1, k2 := newTenantKeys(t, store), newTenantKeys(t, store)
	tenant := uuid.New()
	var wg sync.WaitGroup
	out := make([][]byte, 2)
	for i, k := range []*TenantKeys{k1, k2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := k.Seal(context.Background(), tenant, []byte("v"), nil)
			assert.NoError(t, err)
			out[i] = s
		}()
	}
	wg.Wait()
	for _, s := range out {
		_, err := k1.Open(t.Context(), tenant, s, nil)
		require.NoError(t, err)
	}
	assert.Len(t, store.keys[tenant], 1, "одна версия ключа")
}

func TestTenantKeysFromConfig(t *testing.T) {
	t.Parallel()
	_, err := TenantKeysFromConfig(config.Crypto{}, newMemStore())
	require.ErrorContains(t, err, "crypto.master_key: обязательное значение")
	_, err = TenantKeysFromConfig(config.Crypto{MasterKey: "%%%"}, newMemStore())
	require.ErrorContains(t, err, "не base64")
	k, err := TenantKeysFromConfig(config.Crypto{MasterKey: config.Secret(base64.StdEncoding.EncodeToString(testKey()))},
		newMemStore())
	require.NoError(t, err)
	assert.Equal(t, KEKID(testKey()), k.kekID)
	assert.Len(t, KEKID(testKey()), 16)
	assert.NotEqual(t, KEKID(testKey()), KEKID(bytes.Repeat([]byte{8}, KeySize)))
}
