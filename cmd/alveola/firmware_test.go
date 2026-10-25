package main

import (
	"crypto/rsa"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/testkit"
)

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// Файл партии (R1.8.5) — тот же CSV, что у alveola device import:
// серийные номера из колонки serial_number в порядке файла, без повторов
// и пустых строк.
func TestBatchSerials(t *testing.T) {
	t.Parallel()
	got, err := batchSerials(writeFile(t, "batch.csv", "serial_number,device_id\nAL-0001,\n AL-0002, 0199c0a0-7b1e-7c3a-9d6e-2f1a4b5c6d7e\n\nAL-0001,\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{"AL-0001", "AL-0002"}, got)

	got, err = batchSerials("")
	require.NoError(t, err)
	assert.Nil(t, got)
	for name, content := range map[string]string{
		"нет колонки":  "device_id\nx\n",
		"пустой номер": "serial_number,device_id\n,0199c0a0-7b1e-7c3a-9d6e-2f1a4b5c6d7e\n",
		"только шапка": "serial_number\n",
		"пустой файл":  "",
	} {
		_, err := batchSerials(writeFile(t, "b.csv", content))
		assert.Error(t, err, name)
	}
	_, err = batchSerials(filepath.Join(t.TempDir(), "absent.csv"))
	assert.Error(t, err)
}

// Дайджесты — файлом digests.txt либо перечнем.
func TestReadKeyDigests(t *testing.T) {
	t.Parallel()
	a := strings.Repeat("a", 64)
	b := strings.Repeat("b", 64)
	got, err := readKeyDigests(writeFile(t, "digests.txt", a+"\n"+strings.ToUpper(b)+"\n"))
	require.NoError(t, err)
	assert.Equal(t, []string{a, b}, got)
	got, err = readKeyDigests(a + "," + b)
	require.NoError(t, err)
	assert.Equal(t, []string{a, b}, got)
	_, err = readKeyDigests("no-such-file")
	assert.ErrorIs(t, err, domain.ErrKeyDigests)
}

// firmware keys: дайджесты ключей сервера и сверка с выжженными в партии —
// набор обязан совпасть в обе стороны.
func TestCheckKeys(t *testing.T) {
	t.Parallel()
	k0, k1 := testkit.FirmwareSigningKey(t, 0), testkit.FirmwareSigningKey(t, 1)
	d0, err := domain.KeyDigest(&k0.PublicKey)
	require.NoError(t, err)
	d1, err := domain.KeyDigest(&k1.PublicKey)
	require.NoError(t, err)
	trusted := []*rsa.PublicKey{&k0.PublicKey, &k1.PublicKey}

	var out strings.Builder
	require.NoError(t, checkKeys(&out, trusted, ""))
	assert.Equal(t, "key 0: "+d0+"\nkey 1: "+d1+"\n", out.String())

	out.Reset()
	require.NoError(t, checkKeys(&out, trusted, writeFile(t, "digests.txt", d0+"\n"+d1+"\n")))
	assert.Contains(t, out.String(), "совпадают с выжженными")

	err = checkKeys(&out, trusted, writeFile(t, "digests.txt", d0+"\n"+strings.Repeat("c", 64)+"\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ключ сервера не выжжен в партии: "+d1)
	assert.Contains(t, err.Error(), "выжженного ключа нет в firmware.signing_keys_file")
}
