package crypto

import (
	"bytes"
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
)

func testKey() []byte { return bytes.Repeat([]byte{7}, KeySize) }

func TestCipher_SealOpen(t *testing.T) {
	t.Parallel()
	c, err := New(testKey())
	require.NoError(t, err)
	plain := []byte(`{"device_id":"d-1","pm25":"не JSON`)
	aad := []byte("row-1")

	sealed, err := c.Seal(plain, aad)
	require.NoError(t, err)
	assert.Equal(t, formatV1, sealed[0])
	assert.NotContains(t, string(sealed), "device_id", "шифротекст не содержит открытого текста")

	got, err := c.Open(sealed, aad)
	require.NoError(t, err)
	assert.Equal(t, plain, got)

	again, err := c.Seal(plain, aad)
	require.NoError(t, err)
	assert.NotEqual(t, sealed, again, "случайный nonce: одинаковый текст — разные шифротексты")
}

// Шифротекст не расшифровывается другим ключом, с другими связанными
// данными, повреждённым и в неизвестном формате.
func TestCipher_OpenRejects(t *testing.T) {
	t.Parallel()
	c, err := New(testKey())
	require.NoError(t, err)
	sealed, err := c.Seal([]byte("payload"), []byte("row-1"))
	require.NoError(t, err)

	other, err := New(bytes.Repeat([]byte{8}, KeySize))
	require.NoError(t, err)
	_, err = other.Open(sealed, []byte("row-1"))
	assert.ErrorIs(t, err, ErrDecrypt, "другой ключ")

	_, err = c.Open(sealed, []byte("row-2"))
	assert.ErrorIs(t, err, ErrDecrypt, "перенос в другую строку")

	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 1
	_, err = c.Open(tampered, []byte("row-1"))
	assert.ErrorIs(t, err, ErrDecrypt, "повреждение")

	wrongFormat := bytes.Clone(sealed)
	wrongFormat[0] = 2
	_, err = c.Open(wrongFormat, []byte("row-1"))
	assert.ErrorIs(t, err, ErrDecrypt, "неизвестная версия формата")

	_, err = c.Open([]byte{formatV1, 1, 2}, nil)
	assert.ErrorIs(t, err, ErrDecrypt, "короткий шифротекст")
}

func TestNew_KeySize(t *testing.T) {
	t.Parallel()
	_, err := New(make([]byte, 16))
	assert.ErrorIs(t, err, ErrKeySize)
}

func TestFromConfig(t *testing.T) {
	t.Parallel()
	c, err := FromConfig(config.Crypto{MasterKey: config.Secret(base64.StdEncoding.EncodeToString(testKey()))})
	require.NoError(t, err)
	assert.NotNil(t, c)

	_, err = FromConfig(config.Crypto{})
	assert.ErrorContains(t, err, "crypto.master_key: обязательное значение")

	_, err = FromConfig(config.Crypto{MasterKey: "%%%"})
	assert.ErrorContains(t, err, "не base64")

	_, err = FromConfig(config.Crypto{MasterKey: config.Secret(base64.StdEncoding.EncodeToString(make([]byte, 16)))})
	assert.ErrorIs(t, err, ErrKeySize)
}
