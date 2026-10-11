//go:build integration

package stepca_test

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/adapter/stepca"
	"alveola/internal/platform/testkit"
)

func newClient(t *testing.T, s testkit.StepCAServer) *stepca.Client {
	t.Helper()
	root, err := os.ReadFile(s.RootFile)
	require.NoError(t, err)
	c, err := stepca.New(stepca.Config{URL: s.URL, RootPEM: root, Provisioner: s.Provisioner, Key: s.ProvisionerKey})
	require.NoError(t, err)
	return c
}

func csr(t *testing.T, key crypto.Signer, cn string) *x509.CertificateRequest {
	t.Helper()
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: cn}}, key)
	require.NoError(t, err)
	r, err := x509.ParseCertificateRequest(der)
	require.NoError(t, err)
	return r
}

// verifyClient проверяет цепочку так, как её проверит брокер: до корня
// устройств, с назначением clientAuth.
func verifyClient(t *testing.T, s testkit.StepCAServer, iss stepca.Issued) {
	t.Helper()
	inter := x509.NewCertPool()
	for _, c := range iss.Chain {
		inter.AddCert(c)
	}
	roots := x509.NewCertPool()
	roots.AddCert(s.PKI.DeviceRoot.Cert)
	_, err := iss.Certificate.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	require.NoError(t, err)
}

// Шаблон устройства (deploy/step-ca/device.tpl): операционный ключ
// устройства RSA-3072 (R1.0.3: порождается на устройстве при каждом
// выпуске) принимается; CN = device_id,
// альтернативных имён нет, назначение — только clientAuth, срок — 90 суток
// (FR-17c).
func TestSign_RSA3072DeviceProfile(t *testing.T) {
	s := testkit.StepCA(t)
	c := newClient(t, s)
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	require.NoError(t, err)
	device := uuid.NewString()

	iss, err := c.Sign(t.Context(), csr(t, key, device), device, 2160*time.Hour)
	require.NoError(t, err)
	cert := iss.Certificate
	assert.Equal(t, device, cert.Subject.CommonName)
	assert.Empty(t, cert.DNSNames, "альтернативных имён нет: брокер берёт идентичность из CN")
	assert.Empty(t, cert.URIs)
	assert.Equal(t, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, cert.ExtKeyUsage)
	assert.Equal(t, x509.KeyUsageDigitalSignature|x509.KeyUsageKeyEncipherment, cert.KeyUsage)
	assert.Equal(t, s.PKI.DeviceIssuing.Cert.Subject.String(), cert.Issuer.String())
	assert.InDelta(t, (2160 * time.Hour).Seconds(), cert.NotAfter.Sub(cert.NotBefore).Seconds(), 120)
	// Точка распределения списка отзыва (R1.1.5): без неё брокер с
	// enable_crl_check сертификат отклоняет.
	assert.Equal(t, []string{s.PKI.CRLURL}, cert.CRLDistributionPoints)
	require.Len(t, iss.Chain, 1, "промежуточный центр в цепочке")
	verifyClient(t, s, iss)
}

// Ключ RSA короче 3072 бит центр отвергает шаблоном (вторая линия после
// проверки запроса приложением, domain.ParseCSR).
func TestSign_RSA2048Rejected(t *testing.T) {
	s := testkit.StepCA(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	device := uuid.NewString()
	_, err = newClient(t, s).Sign(t.Context(), csr(t, key, device), device, time.Hour)
	require.ErrorIs(t, err, stepca.ErrRejected)
}

// Ключ ECDSA P-256 тоже принимается; назначение ключа — только подпись.
func TestSign_ECDSA(t *testing.T) {
	s := testkit.StepCA(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	device := uuid.NewString()
	iss, err := newClient(t, s).Sign(t.Context(), csr(t, key, device), device, time.Hour)
	require.NoError(t, err)
	assert.Equal(t, x509.KeyUsageDigitalSignature, iss.Certificate.KeyUsage)
	verifyClient(t, s, iss)
}

// Верхняя граница срока — у провизионера (2160 ч): больший срок центр
// отвергает, а не урезает молча.
func TestSign_LifetimeAbove90DaysRejected(t *testing.T) {
	s := testkit.StepCA(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	device := uuid.NewString()
	_, err = newClient(t, s).Sign(t.Context(), csr(t, key, device), device, 2161*time.Hour)
	require.ErrorIs(t, err, stepca.ErrRejected)
}

// Центр сверяет общее имя запроса с subject токена: сертификат на чужой
// device_id по этому провизионеру не выпустить.
func TestSign_CommonNameMismatchRejected(t *testing.T) {
	s := testkit.StepCA(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	_, err = newClient(t, s).Sign(t.Context(), csr(t, key, uuid.NewString()), uuid.NewString(), time.Hour)
	require.ErrorIs(t, err, stepca.ErrRejected)
}

// Токен, подписанный не ключом провизионера, центр отвергает.
func TestSign_ForeignProvisionerKeyRejected(t *testing.T) {
	s := testkit.StepCA(t)
	root, err := os.ReadFile(s.RootFile)
	require.NoError(t, err)
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	jwk := foreignJWK(t, other)
	c, err := stepca.New(stepca.Config{URL: s.URL, RootPEM: root, Provisioner: s.Provisioner, Key: jwk})
	require.NoError(t, err)
	device := uuid.NewString()
	_, err = c.Sign(t.Context(), csr(t, other, device), device, time.Hour)
	require.ErrorIs(t, err, stepca.ErrRejected)
}

// Отзыв вносит сертификат в список отзыва центра; повторный отзыв —
// отказ.
func TestRevoke(t *testing.T) {
	s := testkit.StepCA(t)
	c := newClient(t, s)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	device := uuid.NewString()
	iss, err := c.Sign(t.Context(), csr(t, key, device), device, time.Hour)
	require.NoError(t, err)

	require.NoError(t, c.Revoke(t.Context(), iss.Certificate.SerialNumber, 4, "superseded"))
	require.ErrorIs(t, c.Revoke(t.Context(), iss.Certificate.SerialNumber, 4, "superseded"), stepca.ErrRejected)

	crl := fetchCRL(t, s)
	require.NoError(t, crl.CheckSignatureFrom(s.PKI.DeviceIssuing.Cert))
	var found bool
	for _, e := range crl.RevokedCertificateEntries {
		if e.SerialNumber.Cmp(iss.Certificate.SerialNumber) == 0 {
			found = true
			assert.Equal(t, 4, e.ReasonCode)
		}
	}
	assert.True(t, found, "отозванный сертификат в списке отзыва")
}

func fetchCRL(t *testing.T, s testkit.StepCAServer) *x509.RevocationList {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConfig(s)}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.URL+"/1.0/crl", nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // тест
	require.Equal(t, http.StatusOK, resp.StatusCode)
	der, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	crl, err := x509.ParseRevocationList(der)
	require.NoError(t, err)
	return crl
}

// Список отзыва через клиент (R1.1.5): DER центра с отозванным
// сертификатом; IssuingDistributionPoint (OID 2.5.29.28) указывает тот же
// адрес, что crlDistributionPoints сертификатов, — иначе OTP ssl брокера
// счёл бы список неприменимым к сертификату.
func TestCRL(t *testing.T) {
	s := testkit.StepCA(t)
	c := newClient(t, s)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	device := uuid.NewString()
	iss, err := c.Sign(t.Context(), csr(t, key, device), device, time.Hour)
	require.NoError(t, err)
	require.NoError(t, c.Revoke(t.Context(), iss.Certificate.SerialNumber, 3, "unbound"))

	der, err := c.CRL(t.Context())
	require.NoError(t, err)
	crl, err := x509.ParseRevocationList(der)
	require.NoError(t, err)
	require.NoError(t, crl.CheckSignatureFrom(s.PKI.DeviceIssuing.Cert))
	var found bool
	for _, e := range crl.RevokedCertificateEntries {
		found = found || e.SerialNumber.Cmp(iss.Certificate.SerialNumber) == 0
	}
	assert.True(t, found, "отзыв в списке сразу (generateOnRevoke)")
	var idp []byte
	for _, ext := range crl.Extensions {
		if ext.Id.String() == "2.5.29.28" {
			idp = ext.Value
		}
	}
	require.NotNil(t, idp, "IssuingDistributionPoint")
	assert.Contains(t, string(idp), s.PKI.CRLURL)
}
