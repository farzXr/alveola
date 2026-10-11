package domain_test

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/testkit"
)

func TestParseVersion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   string
		want domain.Version
		ok   bool
	}{
		{"0.3.0", domain.Version{Minor: 3}, true},
		{"1.12.105", domain.Version{Major: 1, Minor: 12, Patch: 105}, true},
		{"0.2", domain.Version{}, false},
		{"v0.3.0", domain.Version{}, false},
		{"0.3.0-rc1", domain.Version{}, false},
		{"0.03.0", domain.Version{}, false},
		{"0..1", domain.Version{}, false},
		{"devicesim-0.2.0", domain.Version{}, false},
		{"1.2.3.4", domain.Version{}, false},
	} {
		got, err := domain.ParseVersion(tc.in)
		if !tc.ok {
			require.ErrorIs(t, err, domain.ErrVersionFormat, tc.in)
			continue
		}
		require.NoError(t, err, tc.in)
		assert.Equal(t, tc.want, got)
		assert.Equal(t, tc.in, got.String())
	}
}

func TestVersion_Compare(t *testing.T) {
	t.Parallel()
	v := func(s string) domain.Version {
		x, err := domain.ParseVersion(s)
		require.NoError(t, err)
		return x
	}
	assert.Equal(t, -1, v("0.9.0").Compare(v("0.10.0")), "число, а не строка")
	assert.Equal(t, 1, v("1.0.0").Compare(v("0.99.99")))
	assert.Equal(t, 0, v("0.3.1").Compare(v("0.3.1")))
	assert.Equal(t, -1, v("0.3.1").Compare(v("0.3.2")))
}

func publicKey(t *testing.T, path string) *rsa.PublicKey {
	t.Helper()
	data, err := os.ReadFile(filepath.Clean(path))
	require.NoError(t, err)
	b, _ := pem.Decode(data)
	require.NotNil(t, b)
	pub, err := x509.ParsePKIXPublicKey(b.Bytes)
	require.NoError(t, err)
	k, ok := pub.(*rsa.PublicKey)
	require.True(t, ok)
	return k
}

// Образ, подписанный эталонным инструментом (espsecure.py sign_data
// --version 2, ESP-IDF 5.5.5): тот же разбор, что у загрузчика и
// espsecure.py verify_signature. Дайджест ключа — вывод espsecure.py
// digest_sbv2_public_key (значение eFuse SECURE_BOOT_DIGEST).
func TestInspectImage_Espsecure(t *testing.T) {
	t.Parallel()
	img, err := os.ReadFile(filepath.Join("testdata", "espsecure-signed.bin"))
	require.NoError(t, err)
	pub := publicKey(t, filepath.Join("testdata", "espsecure-pub.pem"))

	info, err := domain.InspectImage(img, []*rsa.PublicKey{pub})
	require.NoError(t, err)
	assert.Equal(t, "0.3.0", info.Version.String())
	assert.Equal(t, 1, info.SecureVersion)
	assert.Equal(t, domain.ProjectName, info.ProjectName)
	assert.Equal(t, "v5.5.5", info.IDFVersion)
	assert.Equal(t, len(img), info.Size)
	assert.Len(t, info.SHA256, 64)
	assert.Equal(t, "e96403772dae206cd15591475ce11d0a218338c44e72cf8a0847a3fc2603395e", info.SignerKeyDigest)

	// Ключ не из доверенных — образ не публикуется: загрузчик его не
	// запустит.
	_, err = domain.InspectImage(img, []*rsa.PublicKey{&testkit.FirmwareSigningKey(t, 0).PublicKey})
	require.ErrorIs(t, err, domain.ErrSignerUntrusted)

	// Изменённый байт данных — хеш блока не сходится.
	tampered := append([]byte(nil), img...)
	tampered[5000] ^= 0xFF
	_, err = domain.InspectImage(tampered, []*rsa.PublicKey{pub})
	require.ErrorIs(t, err, domain.ErrSignatureInvalid)

	// Изменённая подпись — RSA-PSS не сходится.
	badSig := append([]byte(nil), img...)
	sigAt := len(img) - 4096 + 4 + 32 + 384 + 4 + 384 + 4
	badSig[sigAt] ^= 0x01
	// CRC блока пересчитывается вместе с подписью у злоумышленника, у нас —
	// нет: такой блок espsecure считает пустым, и образ — неподписанным.
	_, err = domain.InspectImage(badSig, []*rsa.PublicKey{pub})
	require.ErrorIs(t, err, domain.ErrImageUnsigned)
}

// Независимая реализация формата (testkit.SignFirmware) и разбор модуля
// сходятся; из нескольких блоков достаточно одного доверенного.
func TestInspectImage_TestkitSigned(t *testing.T) {
	t.Parallel()
	k0, k1 := testkit.FirmwareSigningKey(t, 0), testkit.FirmwareSigningKey(t, 1)
	img := testkit.SignFirmware(t, testkit.FirmwareImage{Version: "1.4.2", SecureVersion: 2}.Build(), k1, k0)

	info, err := domain.InspectImage(img, []*rsa.PublicKey{&k0.PublicKey})
	require.NoError(t, err)
	assert.Equal(t, "1.4.2", info.Version.String())
	assert.Equal(t, 2, info.SecureVersion)

	_, err = domain.InspectImage(testkit.FirmwareImage{Version: "1.4.2"}.Build(), []*rsa.PublicKey{&k0.PublicKey})
	require.ErrorIs(t, err, domain.ErrImageUnsigned, "образ без сектора подписи")
}

func TestInspectImage_Format(t *testing.T) {
	t.Parallel()
	k := testkit.FirmwareSigningKey(t, 0)
	trusted := []*rsa.PublicKey{&k.PublicKey}
	for _, tc := range []struct {
		name string
		img  testkit.FirmwareImage
		want error
	}{
		{"другой чип", testkit.FirmwareImage{Version: "0.3.0", Chip: 5}, domain.ErrImageFormat},
		{"другой проект", testkit.FirmwareImage{Version: "0.3.0", Project: "hello-world"}, domain.ErrImageFormat},
		{"secure_version больше 16", testkit.FirmwareImage{Version: "0.3.0", SecureVersion: 17}, domain.ErrImageFormat},
		{"версия не MAJOR.MINOR.PATCH", testkit.FirmwareImage{Version: "0.3"}, domain.ErrVersionFormat},
		{"больше партиции", testkit.FirmwareImage{Version: "0.3.0", Size: domain.MaxImageSize}, domain.ErrImageFormat},
	} {
		_, err := domain.InspectImage(testkit.SignFirmware(t, tc.img.Build(), k), trusted)
		require.ErrorIs(t, err, tc.want, tc.name)
	}
	_, err := domain.InspectImage([]byte("not an image"), trusted)
	require.ErrorIs(t, err, domain.ErrImageFormat)
}

func release(t *testing.T, v string, sv int) domain.Release {
	t.Helper()
	x, err := domain.ParseVersion(v)
	require.NoError(t, err)
	return domain.Release{ID: uuid.New(), Version: x, SecureVersion: sv}
}

// TC-FR19b-02 (сторона сервера): более ранняя или та же версия и
// понижение secure_version не публикуются.
func TestCheckDowngrade(t *testing.T) {
	t.Parallel()
	published := []domain.Release{release(t, "0.2.0", 1), release(t, "0.3.0", 2)}
	info := func(v string, sv int) domain.ImageInfo {
		return domain.ImageInfo{Version: release(t, v, sv).Version, SecureVersion: sv}
	}
	require.NoError(t, domain.CheckDowngrade(info("0.3.1", 2), published))
	require.NoError(t, domain.CheckDowngrade(info("0.4.0", 3), published))
	require.ErrorIs(t, domain.CheckDowngrade(info("0.3.0", 2), published), domain.ErrDowngrade, "та же версия")
	require.ErrorIs(t, domain.CheckDowngrade(info("0.2.5", 2), published), domain.ErrDowngrade, "более ранняя")
	require.ErrorIs(t, domain.CheckDowngrade(info("0.4.0", 1), published), domain.ErrDowngrade, "secure_version ниже")
	require.NoError(t, domain.CheckDowngrade(info("0.1.0", 0), nil), "первый выпуск")
}

func TestDecideOffer(t *testing.T) {
	t.Parallel()
	r := release(t, "0.3.0", 1)
	rollout := uuid.New()
	v := func(s string) domain.Version { return release(t, s, 0).Version }
	none := domain.DeviceUpdate{}
	at := func(s domain.UpdateState, attempts int) domain.DeviceUpdate {
		return domain.DeviceUpdate{RolloutID: rollout, State: s, Attempts: attempts}
	}
	cases := []struct {
		name    string
		current domain.Version
		prev    domain.DeviceUpdate
		want    domain.OfferDecision
	}{
		{"старая версия — предложение", v("0.2.0"), none, domain.OfferNew},
		{"участвовал в прошлом выкате — новая попытка", v("0.2.0"), domain.DeviceUpdate{RolloutID: uuid.New(), State: domain.UpdateRolledBack}, domain.OfferNew},
		{"новее выпуска — никогда не понижать", v("0.4.0"), none, domain.OfferNone},
		{"уже на версии — успех без отчёта", v("0.3.0"), at(domain.UpdateOffered, 1), domain.OfferDone},
		{"уже отмечен успех", v("0.3.0"), at(domain.UpdateSucceeded, 1), domain.OfferNone},
		{"перезагрузка до загрузки — повтор без попытки", v("0.2.0"), at(domain.UpdateOffered, 1), domain.OfferRepeat},
		{"неудачная загрузка — новая попытка", v("0.2.0"), at(domain.UpdateFailed, 2), domain.OfferNew},
		{"попытки исчерпаны", v("0.2.0"), at(domain.UpdateFailed, 3), domain.OfferNone},
		{"откат образа — не повторять", v("0.2.0"), at(domain.UpdateRolledBack, 1), domain.OfferNone},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, domain.DecideOffer(r, tc.current, tc.prev, rollout, 3), tc.name)
	}
}

func TestFinalFailure(t *testing.T) {
	t.Parallel()
	assert.True(t, domain.FinalFailure(domain.DeviceUpdate{State: domain.UpdateRolledBack, Attempts: 1}, 3))
	assert.False(t, domain.FinalFailure(domain.DeviceUpdate{State: domain.UpdateFailed, Attempts: 2}, 3))
	assert.True(t, domain.FinalFailure(domain.DeviceUpdate{State: domain.UpdateFailed, Attempts: 3}, 3))
	assert.False(t, domain.FinalFailure(domain.DeviceUpdate{State: domain.UpdateSucceeded}, 3))
}

// Корзина устойчива (повышение доли только добавляет устройства) и
// распределена равномерно.
func TestBucket(t *testing.T) {
	t.Parallel()
	rollout := uuid.New()
	r10 := domain.Rollout{ID: rollout, Percent: 10}
	r25 := domain.Rollout{ID: rollout, Percent: 25}
	in10, in25 := 0, 0
	const n = 20000
	for range n {
		d := uuid.New()
		b := domain.Bucket(rollout, d)
		require.Equal(t, b, domain.Bucket(rollout, d))
		if r10.Eligible(d, false) {
			in10++
			require.True(t, r25.Eligible(d, false), "повышение доли сохраняет состав")
		}
		if r25.Eligible(d, false) {
			in25++
		}
	}
	assert.InDelta(t, 0.10, float64(in10)/n, 0.015)
	assert.InDelta(t, 0.25, float64(in25)/n, 0.015)
	assert.True(t, domain.Rollout{ID: rollout}.Eligible(uuid.New(), true), "явная группа — при доле 0")
	assert.False(t, domain.Rollout{ID: rollout}.Eligible(uuid.New(), false))
}
