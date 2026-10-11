package crypto

import (
	"bytes"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Поле персональных данных (FR-28c): шифротекст открывается только в
// своей строке и организации; значения в шифротексте нет; имитовставка
// одна для одного значения в организации, разная в разных организациях
// и в разных областях (метках); без ключей — ErrFieldUnavailable.
func TestField(t *testing.T) {
	t.Parallel()
	keys, err := NewTenantKeys(bytes.Repeat([]byte{7}, KeySize), newMemStore())
	require.NoError(t, err)
	mac, err := NewMAC(bytes.Repeat([]byte{9}, MinMACKeySize))
	require.NoError(t, err)
	f := NewField(keys, mac, "alveola.test-email.v1")
	tenant, other, row := uuid.New(), uuid.New(), uuid.New()
	ctx := t.Context()

	sealed, err := f.Seal(ctx, tenant, row, "owner@example.test")
	require.NoError(t, err)
	assert.NotContains(t, string(sealed), "owner@example.test", "значения в шифротексте нет")
	got, err := f.Open(ctx, tenant, row, sealed)
	require.NoError(t, err)
	assert.Equal(t, "owner@example.test", got)
	_, err = f.Open(ctx, tenant, uuid.New(), sealed)
	require.ErrorIs(t, err, ErrDecrypt, "шифротекст, перенесённый в другую строку, не открывается")
	_, err = NewField(keys, mac, "alveola.other.v1").Open(ctx, tenant, row, sealed)
	require.ErrorIs(t, err, ErrDecrypt, "и в колонку другой области")

	a1, err := f.Lookup(tenant, "owner@example.test")
	require.NoError(t, err)
	a2, err := f.Lookup(tenant, "owner@example.test")
	require.NoError(t, err)
	b, err := f.Lookup(other, "owner@example.test")
	require.NoError(t, err)
	c, err := NewField(keys, mac, "alveola.other.v1").Lookup(tenant, "owner@example.test")
	require.NoError(t, err)
	assert.True(t, f.Equal(a1, a2), "одно значение в организации — одна имитовставка")
	assert.False(t, f.Equal(a1, b), "в другой организации — другая")
	assert.False(t, f.Equal(a1, c), "в другой области — другая")
	assert.False(t, f.Equal(nil, nil), "пустая имитовставка не равна ничему")

	empty := NewField(nil, nil, "alveola.test-email.v1")
	_, err = empty.Seal(ctx, tenant, row, "x@example.test")
	require.ErrorIs(t, err, ErrFieldUnavailable)
	_, err = empty.Open(ctx, tenant, row, sealed)
	require.ErrorIs(t, err, ErrFieldUnavailable)
	_, err = empty.Lookup(tenant, "x@example.test")
	require.ErrorIs(t, err, ErrFieldUnavailable)
}
