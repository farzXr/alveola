//go:build integration

// Package pki — проверка процедуры deploy/pki/pki.sh (R1.1.1): сроки и
// ограничения центров, раздельность иерархий, профиль заводского
// сертификата (тот же, что domain.FactoryTemplate) и отказы шаблона. Нужен
// step CLI либо Docker (образ smallstep/step-cli).
package pki

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/domain"
)

// run выполняет pki.sh с аргументами; ошибка — ненулевой код выхода.
func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	// #nosec G204 -- аргументы задаёт тест
	cmd := exec.CommandContext(t.Context(), "bash", append([]string{"pki.sh"}, args...)...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// devDir — каталог с результатом pki.sh dev, один на тесты пакета.
var (
	devOnce sync.Once
	devPath string
	devErr  error
	devOut  string
)

func devPKI(t *testing.T) string {
	t.Helper()
	devOnce.Do(func() {
		dir, err := os.MkdirTemp("", "alveola-pki-script-")
		if err != nil {
			devErr = err
			return
		}
		devPath = filepath.Join(dir, "pki")
		devOut, devErr = run(t, "dev", devPath)
	})
	require.NoError(t, devErr, devOut)
	return devPath
}

func readCerts(t *testing.T, path string) []*x509.Certificate {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path))
	require.NoError(t, err)
	var certs []*x509.Certificate
	for {
		var block *pem.Block
		block, raw = pem.Decode(raw)
		if block == nil {
			break
		}
		c, err := x509.ParseCertificate(block.Bytes)
		require.NoError(t, err)
		certs = append(certs, c)
	}
	require.NotEmpty(t, certs, path)
	return certs
}

func cert(t *testing.T, dir, name string) *x509.Certificate {
	t.Helper()
	return readCerts(t, filepath.Join(dir, name))[0]
}

func lifetime(c *x509.Certificate) time.Duration { return c.NotAfter.Sub(c.NotBefore) }

// Центры: корень устройств — 10 лет, длина пути 1; промежуточный центр
// устройств и центр серверов — 1 год (R-15), длина пути 0; корни серверов
// и заводской — 20 лет, заводской промежуточный — 11 лет (дольше
// заводских сертификатов). Под корнем устройств — только центр step-ca.
func TestDev_CAs(t *testing.T) {
	dir := devPKI(t)
	root := cert(t, dir, "device-root.crt")
	require.NoError(t, root.CheckSignatureFrom(root), "корень самоподписан")
	assert.True(t, root.IsCA)
	assert.Equal(t, 1, root.MaxPathLen)
	rootKey, ok := root.PublicKey.(*ecdsa.PublicKey)
	require.True(t, ok, "ключ корня — ECDSA")
	assert.Equal(t, "P-384", rootKey.Curve.Params().Name)
	assert.InDelta(t, (87600 * time.Hour).Hours(), lifetime(root).Hours(), 1)

	sroot := cert(t, dir, "server-root.crt")
	require.NoError(t, sroot.CheckSignatureFrom(sroot), "корень серверов самоподписан")
	assert.InDelta(t, (175200 * time.Hour).Hours(), lifetime(sroot).Hours(), 1)
	assert.Error(t, cert(t, dir, "server-ca.crt").CheckSignatureFrom(root), "серверная иерархия — не под корнем устройств")
	for name, issuer := range map[string]*x509.Certificate{"device-issuing.crt": root, "server-ca.crt": sroot} {
		c := cert(t, dir, name)
		require.NoError(t, c.CheckSignatureFrom(issuer), name)
		assert.True(t, c.MaxPathLenZero && c.MaxPathLen == 0, name)
		assert.InDelta(t, (8760 * time.Hour).Hours(), lifetime(c).Hours(), 1, name)
	}

	froot := cert(t, dir, "factory-root.crt")
	require.NoError(t, froot.CheckSignatureFrom(froot))
	assert.InDelta(t, (175200 * time.Hour).Hours(), lifetime(froot).Hours(), 1)
	fiss := cert(t, dir, "factory-issuing.crt")
	require.NoError(t, fiss.CheckSignatureFrom(froot))
	assert.InDelta(t, (96360 * time.Hour).Hours(), lifetime(fiss).Hours(), 1)
	assert.Error(t, fiss.CheckSignatureFrom(root), "заводская иерархия — отдельный корень")

	devCA := readCerts(t, filepath.Join(dir, "device-ca.pem"))
	require.Len(t, devCA, 2)
	assert.True(t, devCA[0].Equal(cert(t, dir, "device-issuing.crt")))
	assert.True(t, devCA[1].Equal(root))
	require.Len(t, readCerts(t, filepath.Join(dir, "factory-ca.pem")), 2)
}

// Сертификат сервера dev: localhost, цепочка до корня серверов, которому
// доверяет устройство.
func TestDev_ServerCert(t *testing.T) {
	dir := devPKI(t)
	chain := readCerts(t, filepath.Join(dir, "server.crt"))
	require.Len(t, chain, 2, "сертификат с цепочкой (--bundle)")
	roots := x509.NewCertPool()
	roots.AddCert(cert(t, dir, "server-root.crt"))
	inter := x509.NewCertPool()
	inter.AddCert(chain[1])
	_, err := chain[0].Verify(x509.VerifyOptions{DNSName: "localhost", Roots: roots, Intermediates: inter,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	require.NoError(t, err)
}

// Ключ провизионера — закрытый JWK ES256 с идентификатором ключа.
func TestDev_ProvisionerKey(t *testing.T) {
	dir := devPKI(t)
	raw, err := os.ReadFile(filepath.Clean(filepath.Join(dir, "provisioner.key.json")))
	require.NoError(t, err)
	var key jose.JSONWebKey
	require.NoError(t, key.UnmarshalJSON(raw))
	assert.False(t, key.IsPublic())
	assert.NotEmpty(t, key.KeyID)
	assert.Equal(t, "ES256", key.Algorithm)
}

// Материал не перезаписывается: повторный выпуск корня отвергается.
func TestDev_NoOverwrite(t *testing.T) {
	dir := devPKI(t)
	out, err := run(t, "device-root", dir)
	require.Error(t, err)
	assert.Contains(t, out, "не перезаписывается")
}

func writeCSR(t *testing.T, dir string, key crypto.Signer, cn string) string {
	t.Helper()
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: cn}}, key)
	require.NoError(t, err)
	path := filepath.Join(dir, uuid.NewString()+".csr")
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), 0o600))
	return path
}

// Заводской сертификат станции производства: профиль совпадает с
// domain.FactoryTemplate, идентичность извлекается, цепочка — до
// заводского корня и НЕ до корня устройств.
func TestFactoryCert_Profile(t *testing.T) {
	dir := devPKI(t)
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	require.NoError(t, err)
	id := uuid.New()
	out := filepath.Join(t.TempDir(), "factory.crt")
	log, err := run(t, "factory-cert", dir, writeCSR(t, t.TempDir(), key, id.String()), id.String(), "ALV-0001", out)
	require.NoError(t, err, log)

	chain := readCerts(t, out)
	require.Len(t, chain, 2, "сертификат с цепочкой заводского промежуточного центра")
	got := chain[0]
	want := domain.FactoryTemplate(id, "ALV-0001", key.Public(), got.NotBefore, got.NotAfter)
	assert.Equal(t, want.Subject.CommonName, got.Subject.CommonName)
	assert.Equal(t, want.Subject.SerialNumber, got.Subject.SerialNumber)
	assert.Equal(t, want.KeyUsage, got.KeyUsage)
	assert.Equal(t, want.ExtKeyUsage, got.ExtKeyUsage)
	assert.Empty(t, got.DNSNames)
	assert.InDelta(t, domain.FactoryCertLifetime.Hours(), lifetime(got).Hours(), 1)

	ident, err := domain.IdentityFromFactory(got)
	require.NoError(t, err)
	assert.Equal(t, id, ident.DeviceID)

	inter := x509.NewCertPool()
	inter.AddCert(chain[1])
	verify := func(rootFile string) error {
		roots := x509.NewCertPool()
		roots.AddCert(cert(t, dir, rootFile))
		_, err := got.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
		return err
	}
	require.NoError(t, verify("factory-root.crt"))
	require.Error(t, verify("device-root.crt"), "брокер, доверяющий корню устройств, заводской не примет")
}

// Шаблон станции отвергает слабый ключ и запрос на чужой device_id.
func TestFactoryCert_Rejects(t *testing.T) {
	dir := devPKI(t)
	id := uuid.New()
	weak, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	p256, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	for name, c := range map[string]struct {
		key  crypto.Signer
		cn   string
		want string
	}{
		"RSA-2048":        {weak, id.String(), "короче 3072"},
		"чужой device_id": {p256, uuid.NewString(), "не совпадает"},
	} {
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "factory.crt")
			log, err := run(t, "factory-cert", dir, writeCSR(t, t.TempDir(), c.key, c.cn), id.String(), "S-1", out)
			require.Error(t, err, log)
			assert.Contains(t, log, c.want)
			assert.NoFileExists(t, out)
		})
	}
}
