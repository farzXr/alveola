package domain_test

import (
	"crypto/rand"
	"crypto/rsa"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/testkit"
)

// Дайджест ключа совпадает с тем, что считает espsecure.py
// digest_sbv2_public_key (и прожигается в eFuse): образ, подписанный
// espsecure этим ключом, показывает в блоке подписи тот же дайджест
// (TestInspectImage_Espsecure), и для ключей подписи тестов — тот, что
// возвращает проверка подписи образа.
func TestKeyDigest(t *testing.T) {
	t.Parallel()
	pub := publicKey(t, filepath.Join("testdata", "espsecure-pub.pem"))
	d, err := domain.KeyDigest(pub)
	require.NoError(t, err)
	assert.Equal(t, "e96403772dae206cd15591475ce11d0a218338c44e72cf8a0847a3fc2603395e", d)

	key := testkit.FirmwareSigningKey(t, 1)
	img := testkit.SignFirmware(t, testkit.FirmwareImage{Version: "1.0.0", SecureVersion: 1}.Build(), key)
	signer, err := domain.VerifySignature(img, []*rsa.PublicKey{&key.PublicKey})
	require.NoError(t, err)
	d, err = domain.KeyDigest(&key.PublicKey)
	require.NoError(t, err)
	assert.Equal(t, signer, d)

	small, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	_, err = domain.KeyDigest(&small.PublicKey)
	require.Error(t, err, "Secure Boot v2 ESP32-S3 — только RSA-3072")
}

// Загрузчик устройства принимает подпись ключом, дайджест которого
// прожжён; другой ключ — как не доверенный.
func TestVerifyBurned(t *testing.T) {
	t.Parallel()
	k0, k1 := testkit.FirmwareSigningKey(t, 0), testkit.FirmwareSigningKey(t, 1)
	d0, err := domain.KeyDigest(&k0.PublicKey)
	require.NoError(t, err)
	d1, err := domain.KeyDigest(&k1.PublicKey)
	require.NoError(t, err)
	img := testkit.SignFirmware(t, testkit.FirmwareImage{Version: "1.0.0", SecureVersion: 1}.Build(), k1)
	got, err := domain.VerifyBurned(img, []string{d0, d1})
	require.NoError(t, err)
	assert.Equal(t, d1, got)
	_, err = domain.VerifyBurned(img, []string{d0})
	assert.ErrorIs(t, err, domain.ErrSignerUntrusted)
	info, err := domain.AppDescription(img)
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", info.Version.String())
	assert.Equal(t, 1, info.SecureVersion)
}

func TestParseKeyDigests(t *testing.T) {
	t.Parallel()
	a := "e96403772dae206cd15591475ce11d0a218338c44e72cf8a0847a3fc2603395e"
	b := "0000000000000000000000000000000000000000000000000000000000000001"
	got, err := domain.ParseKeyDigests("E96403772DAE206CD15591475CE11D0A218338C44E72CF8A0847A3FC2603395E\n\n " + b + " \r\n" + a + "\n")
	require.NoError(t, err)
	assert.Equal(t, []string{a, b}, got, "digests.txt: строка на ключ, регистр и пробелы не важны, без дублей")
	got, err = domain.ParseKeyDigests(a + "," + b)
	require.NoError(t, err)
	assert.Len(t, got, 2)
	for _, bad := range []string{"", "\n\n", "e964", a + "zz", "not hex"} {
		_, err := domain.ParseKeyDigests(bad)
		assert.ErrorIs(t, err, domain.ErrKeyDigests, bad)
	}
}

func TestCheckSigner(t *testing.T) {
	t.Parallel()
	r := domain.Release{SignerKeyDigest: "aa"}
	require.NoError(t, domain.CheckSigner(r, []string{"bb", "aa"}))
	assert.ErrorIs(t, domain.CheckSigner(r, []string{"bb"}), domain.ErrSignerNotBurned)
}

// R1.0.3, 4.6.1: ниже выкаченного — нельзя; выше — только с
// подтверждением числом; равный — без подтверждения.
func TestCheckSecureVersion(t *testing.T) {
	t.Parallel()
	r := func(sv int) domain.Release {
		return domain.Release{Version: domain.Version{Major: 1}, SecureVersion: sv}
	}
	require.NoError(t, domain.CheckSecureVersion(r(1), domain.FactorySecureVersion, 0))
	require.NoError(t, domain.CheckSecureVersion(r(2), 2, 0))
	assert.ErrorIs(t, domain.CheckSecureVersion(r(0), domain.FactorySecureVersion, 0), domain.ErrSecureVersionBelow)
	assert.ErrorIs(t, domain.CheckSecureVersion(r(2), 3, 2), domain.ErrSecureVersionBelow)
	assert.ErrorIs(t, domain.CheckSecureVersion(r(2), 1, 0), domain.ErrSecureVersionUnconfirmed)
	assert.ErrorIs(t, domain.CheckSecureVersion(r(3), 1, 2), domain.ErrSecureVersionUnconfirmed, "подтверждено не то число")
	require.NoError(t, domain.CheckSecureVersion(r(2), 1, 2))
}

func TestRollout_ShouldPause(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		r                   domain.Rollout
		failures, succeeded int
		want                bool
	}{
		"без отказов":                    {domain.Rollout{MaxFailures: 1}, 0, 10, false},
		"абсолютный порог":               {domain.Rollout{MaxFailures: 1}, 1, 10, true},
		"ниже абсолютного порога":        {domain.Rollout{MaxFailures: 3}, 2, 0, false},
		"доля ровно порог":               {domain.Rollout{MaxFailurePercent: 25}, 1, 3, false},
		"доля выше порога":               {domain.Rollout{MaxFailurePercent: 25}, 2, 2, true},
		"отказ раньше первого успеха":    {domain.Rollout{MaxFailurePercent: 50}, 1, 0, true},
		"доля и абсолютный — любой":      {domain.Rollout{MaxFailures: 5, MaxFailurePercent: 10}, 2, 8, true},
		"доля и абсолютный — ни один":    {domain.Rollout{MaxFailures: 5, MaxFailurePercent: 30}, 2, 8, false},
		"порогов нет — не останавливать": {domain.Rollout{}, 3, 0, false},
	} {
		assert.Equal(t, tc.want, tc.r.ShouldPause(tc.failures, tc.succeeded), name)
	}
}
