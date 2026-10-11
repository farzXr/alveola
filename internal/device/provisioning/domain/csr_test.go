package domain_test

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/domain"
)

// rsa3072 — один ключ RSA-3072 на тесты пакета: порождение занимает
// сотни миллисекунд.
var rsa3072 = sync.OnceValue(func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		panic(err)
	}
	return k
})

func ecKey(t *testing.T, c elliptic.Curve) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(c, rand.Reader)
	require.NoError(t, err)
	return k
}

func csrPEM(t *testing.T, key crypto.Signer, tmpl *x509.CertificateRequest) []byte {
	t.Helper()
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

func subject(id uuid.UUID) *x509.CertificateRequest {
	return &x509.CertificateRequest{Subject: pkix.Name{CommonName: id.String()}}
}

func TestParseCSR_Accepts(t *testing.T) {
	id := uuid.New()
	for name, key := range map[string]crypto.Signer{
		"RSA-3072 (ключ устройства, R1.0.3)": rsa3072(),
		"ECDSA P-256": ecKey(t, elliptic.P256()),
		"ECDSA P-384": ecKey(t, elliptic.P384()),
	} {
		t.Run(name, func(t *testing.T) {
			csr, err := domain.ParseCSR(csrPEM(t, key, subject(id)), id)
			require.NoError(t, err)
			assert.Equal(t, id.String(), csr.Subject.CommonName)
		})
	}
}

// TC-FR13-01: запрос с неверной подписью отклоняется — подпись не
// проверяется его же ключом (запрос с чужим открытым ключом).
func TestParseCSR_TC_FR13_01_BadSignature(t *testing.T) {
	id := uuid.New()
	raw := csrPEM(t, ecKey(t, elliptic.P256()), subject(id))
	block, _ := pem.Decode(raw)
	block.Bytes[len(block.Bytes)-3] ^= 0xFF // последний байт подписи
	_, err := domain.ParseCSR(pem.EncodeToMemory(block), id)
	e, ok := domain.IsCSRError(err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, domain.CSRBadSignature, e.Code)
}

func TestParseCSR_Rejects(t *testing.T) {
	id := uuid.New()
	rsa2048, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	p256 := ecKey(t, elliptic.P256())
	cases := map[string]struct {
		raw  []byte
		code string
	}{
		"не PEM":           {[]byte("csr"), domain.CSRInvalidFormat},
		"другой блок PEM":  {pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1}}), domain.CSRInvalidFormat},
		"неразборчивый":    {pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: []byte{1, 2}}), domain.CSRInvalidFormat},
		"RSA-2048":         {csrPEM(t, rsa2048, subject(id)), domain.CSRWeakKey},
		"ECDSA P-224":      {csrPEM(t, ecKey(t, elliptic.P224()), subject(id)), domain.CSRWeakKey},
		"чужой device_id":  {csrPEM(t, p256, subject(uuid.New())), domain.CSRWrongSubject},
		"лишний атрибут":   {csrPEM(t, p256, &x509.CertificateRequest{Subject: pkix.Name{CommonName: id.String(), Organization: []string{"x"}}}), domain.CSRWrongSubject},
		"расширение (SAN)": {csrPEM(t, p256, &x509.CertificateRequest{Subject: pkix.Name{CommonName: id.String()}, DNSNames: []string{"x.example"}}), domain.CSRExtensions},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := domain.ParseCSR(c.raw, id)
			e, ok := domain.IsCSRError(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, c.code, e.Code)
		})
	}
}
