package domain

import (
	"bytes"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Код — 10 символов алфавита Crockford base32 (50 бит, FR-14b);
// повторов на тысяче кодов нет.
func TestGenerateClaimCode(t *testing.T) {
	t.Parallel()
	seen := map[ClaimCode]bool{}
	for range 1000 {
		c, err := GenerateClaimCode(rand.Reader)
		require.NoError(t, err)
		require.Len(t, string(c), ClaimCodeLength)
		for _, r := range string(c) {
			require.True(t, strings.ContainsRune(claimAlphabet, r), "символ %q вне алфавита", r)
		}
		parsed, err := ParseClaimCode(string(c))
		require.NoError(t, err)
		assert.Equal(t, c, parsed, "выпущенный код разбирается сам в себя")
		assert.False(t, seen[c], "повтор кода")
		seen[c] = true
	}
	assert.Len(t, claimAlphabet, 32, "5 бит на символ")
}

// Каждый байт источника даёт один символ: младшие 5 бит — индекс в
// алфавите (равномерность: 256 делится на 32).
func TestGenerateClaimCode_Deterministic(t *testing.T) {
	t.Parallel()
	src := bytes.NewReader([]byte{0, 1, 31, 32, 255, 10, 17, 18, 21, 26})
	c, err := GenerateClaimCode(src)
	require.NoError(t, err)
	assert.Equal(t, ClaimCode("01Z0ZAHJNT"), c)

	_, err = GenerateClaimCode(bytes.NewReader([]byte{1, 2, 3}))
	require.Error(t, err, "источник иссяк — ошибка, а не короткий код")
}

func TestParseClaimCode(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]ClaimCode{
		"ABCDE-FGHJK":   "ABCDEFGHJK",
		" abcde fghjk ": "ABCDEFGHJK",
		"0123456789":    "0123456789",
	} {
		got, err := ParseClaimCode(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	got, err := ParseClaimCode("OIL01-23456")
	require.NoError(t, err)
	assert.Equal(t, ClaimCode("0110123456"), got, "O → 0, I и L → 1 (Crockford)")

	for _, in := range []string{"", "ABCDE", "ABCDEFGHJKM", "o1il-23456 789", "ABCDE-FGHJU", "ABCDÉFGHJK", "ABCDE_FGHJK"} {
		_, err := ParseClaimCode(in)
		assert.ErrorIs(t, err, ErrInvalidClaimCode, in)
	}
}

func TestClaimCode_Display(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "ABCDE-FGHJK", ClaimCode("ABCDEFGHJK").Display())
	c, err := ParseClaimCode(ClaimCode("ABCDEFGHJK").Display())
	require.NoError(t, err)
	assert.Equal(t, ClaimCode("ABCDEFGHJK"), c, "напечатанный код вводится как есть")
}

// Сообщение имитовставки различает устройства и коды: имитовставку кода
// одного устройства нельзя перенести в строку другого.
func TestClaimMessage(t *testing.T) {
	t.Parallel()
	a, b := uuid.New(), uuid.New()
	assert.NotEqual(t, ClaimMessage(a, "ABCDEFGHJK"), ClaimMessage(b, "ABCDEFGHJK"))
	assert.NotEqual(t, ClaimMessage(a, "ABCDEFGHJK"), ClaimMessage(a, "ABCDEFGHJ0"))
	assert.True(t, bytes.HasPrefix(ClaimMessage(a, "ABCDEFGHJK"), []byte("alveola.claim-code.v1\x00")))
}

func TestNormalizeSerial(t *testing.T) {
	t.Parallel()
	got, err := NormalizeSerial("  ALV-0001 ")
	require.NoError(t, err)
	assert.Equal(t, "ALV-0001", got)
	for _, in := range []string{"", "   ", "ALV 0001", "ALV\t1", strings.Repeat("x", MaxSerialLength+1), "ALV\x00"} {
		_, err := NormalizeSerial(in)
		assert.ErrorIs(t, err, ErrInvalidSerial, "%q", in)
	}
	_, err = NormalizeSerial(strings.Repeat("я", MaxSerialLength))
	require.NoError(t, err, "предел — в символах, а не в байтах")
}

func TestNewProvisionedDevice(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.FixedZone("MSK", 3*3600))
	id := uuid.New()
	d, err := NewProvisionedDevice(id, " SN-1 ", now)
	require.NoError(t, err)
	assert.Equal(t, Device{
		ID: id, Serial: "SN-1", Status: StatusProvisioned, RequestedTelemetryIntervalSec: 30,
		ProvisionedAt: now.UTC(),
	}, d, "без организации, номер привязки 0")
	_, err = NewProvisionedDevice(id, "", now)
	assert.True(t, errors.Is(err, ErrInvalidSerial))
}
