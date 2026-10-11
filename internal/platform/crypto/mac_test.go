package crypto

import (
	"bytes"
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
)

var testMACKey = []byte("0123456789abcdef0123456789abcdef")

// Имитовставка детерминирована при одном ключе и различна при разных:
// без ключа значение из базы к коду не возвращается (FR-14b).
func TestMAC_KeyDependent(t *testing.T) {
	t.Parallel()
	m, err := NewMAC(testMACKey)
	require.NoError(t, err)
	other, err := NewMAC(bytes.Repeat([]byte{'k'}, 48))
	require.NoError(t, err)

	msg := []byte("alveola.claim.v1|ABCDE12345")
	sum := m.Sum(msg)
	assert.Len(t, sum, MACSize)
	assert.Equal(t, sum, m.Sum(msg), "одно сообщение — одна имитовставка")
	assert.NotEqual(t, sum, other.Sum(msg), "другой ключ — другая имитовставка")
	assert.NotEqual(t, sum, m.Sum([]byte("alveola.claim.v1|ABCDE12346")))
	assert.NotContains(t, string(sum), "ABCDE12345", "открытого текста в имитовставке нет")

	assert.True(t, m.Equal(sum, m.Sum(msg)))
	assert.False(t, m.Equal(sum, other.Sum(msg)))
	assert.False(t, m.Equal(sum, sum[:16]), "разная длина — не равны")
}

// Ключ копируется: изменение исходного среза после создания не меняет
// имитовставку.
func TestMAC_KeyCopied(t *testing.T) {
	t.Parallel()
	key := append([]byte(nil), testMACKey...)
	m, err := NewMAC(key)
	require.NoError(t, err)
	before := m.Sum([]byte("x"))
	key[0] ^= 0xff
	assert.Equal(t, before, m.Sum([]byte("x")))
}

func TestNewMAC_KeySize(t *testing.T) {
	t.Parallel()
	_, err := NewMAC(testMACKey[:31])
	require.ErrorIs(t, err, ErrMACKeySize)
	_, err = NewMAC(bytes.Repeat([]byte{1}, 64))
	require.NoError(t, err, "ключ длиннее 32 байт допустим")
}

func TestMACFromConfig(t *testing.T) {
	t.Parallel()
	_, err := MACFromConfig(config.Crypto{})
	require.ErrorContains(t, err, "crypto.hmac_key: обязательное значение")
	_, err = MACFromConfig(config.Crypto{HMACKey: "не-base64"})
	require.ErrorContains(t, err, "crypto.hmac_key: не base64")
	_, err = MACFromConfig(config.Crypto{HMACKey: config.Secret(base64.StdEncoding.EncodeToString(testMACKey[:16]))})
	require.ErrorIs(t, err, ErrMACKeySize)

	m, err := MACFromConfig(config.Crypto{HMACKey: config.Secret(base64.StdEncoding.EncodeToString(testMACKey))})
	require.NoError(t, err)
	direct, err := NewMAC(testMACKey)
	require.NoError(t, err)
	assert.Equal(t, direct.Sum([]byte("x")), m.Sum([]byte("x")))
}
