package domain_test

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/domain"
)

func factoryCA(t *testing.T, ttl time.Duration) (*x509.Certificate, crypto.Signer) {
	t.Helper()
	key := ecKey(t, elliptic.P256())
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Factory CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(ttl),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	require.NoError(t, err)
	ca, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return ca, key
}

// Профиль заводского сертификата — как у deploy/pki/factory.tpl: CN —
// device_id, serialNumber — серийный номер, назначение — clientAuth;
// идентичность извлекается из него без тела запроса.
func TestSignFactoryCertificate_ProfileAndIdentity(t *testing.T) {
	ca, caKey := factoryCA(t, 20*365*24*time.Hour)
	id := uuid.New()
	now := time.Now()
	cert, err := domain.SignFactoryCertificate(ca, caKey, csrPEM(t, rsa3072(), subject(id)), id, "ALV-0001", now,
		domain.FactoryCertLifetime)
	require.NoError(t, err)
	assert.Equal(t, id.String(), cert.Subject.CommonName)
	assert.Equal(t, "ALV-0001", cert.Subject.SerialNumber)
	assert.Equal(t, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, cert.ExtKeyUsage)
	assert.Equal(t, x509.KeyUsageDigitalSignature|x509.KeyUsageKeyEncipherment, cert.KeyUsage)
	assert.WithinDuration(t, now.Add(domain.FactoryCertLifetime), cert.NotAfter, time.Second)
	require.NoError(t, cert.CheckSignatureFrom(ca))

	ident, err := domain.IdentityFromFactory(cert)
	require.NoError(t, err)
	assert.Equal(t, domain.Identity{DeviceID: id, SerialNumber: "ALV-0001", FactoryFingerprint: sha256.Sum256(cert.Raw)}, ident)
}

// Срок не выходит за срок заводского центра.
func TestSignFactoryCertificate_ClampedToCA(t *testing.T) {
	ca, caKey := factoryCA(t, 24*time.Hour)
	id := uuid.New()
	cert, err := domain.SignFactoryCertificate(ca, caKey, csrPEM(t, ecKey(t, elliptic.P256()), subject(id)), id, "S", time.Now(),
		domain.FactoryCertLifetime)
	require.NoError(t, err)
	assert.Equal(t, ca.NotAfter, cert.NotAfter)
	assert.Equal(t, x509.KeyUsageDigitalSignature, cert.KeyUsage)
}

// Запрос проверяется так же, как при выпуске операционного: чужой CN и
// слабый ключ отвергаются; пустой серийный номер — тоже.
func TestSignFactoryCertificate_Rejects(t *testing.T) {
	ca, caKey := factoryCA(t, 24*time.Hour)
	id := uuid.New()
	_, err := domain.SignFactoryCertificate(ca, caKey, csrPEM(t, ecKey(t, elliptic.P256()), subject(uuid.New())), id, "S", time.Now(), time.Hour)
	e, ok := domain.IsCSRError(err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, domain.CSRWrongSubject, e.Code)
	_, err = domain.SignFactoryCertificate(ca, caKey, csrPEM(t, ecKey(t, elliptic.P256()), subject(id)), id, " ", time.Now(), time.Hour)
	assert.Error(t, err)
}

func TestIdentityFromFactory_Profile(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	for name, subj := range map[string]pkix.Name{
		"CN не UUID":           {CommonName: "ALV-0001", SerialNumber: "ALV-0001"},
		"UUID не в каноне":     {CommonName: "{" + uuid.NewString() + "}", SerialNumber: "S"},
		"нет серийного номера": {CommonName: uuid.NewString()},
	} {
		t.Run(name, func(t *testing.T) {
			tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: subj, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour)}
			der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
			require.NoError(t, err)
			cert, err := x509.ParseCertificate(der)
			require.NoError(t, err)
			_, err = domain.IdentityFromFactory(cert)
			assert.ErrorIs(t, err, domain.ErrFactoryProfile)
		})
	}
}
