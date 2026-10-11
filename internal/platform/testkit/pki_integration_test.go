//go:build integration

package testkit_test

import (
	"crypto/x509"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// PKI теста повторяет структуру процедуры deploy/pki/pki.sh: операционный
// сертификат проверяется корнем устройств с назначением clientAuth,
// сертификат сервера — корнем серверов с serverAuth, заводская и серверная
// иерархии от корня устройств отделены.
func TestPKI_Chains(t *testing.T) {
	p := testkit.PKI(t)
	id := uuid.NewString()
	dev := p.DeviceCert(t, id)
	assert.Equal(t, id, dev.Leaf.Subject.CommonName)
	inter := x509.NewCertPool()
	inter.AddCert(p.DeviceIssuing.Cert)
	_, err := dev.Leaf.Verify(x509.VerifyOptions{Roots: p.DevicePool(), Intermediates: inter,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	require.NoError(t, err)

	srv := p.ServerTLS(t)
	leaf, err := x509.ParseCertificate(srv.Certificate[0])
	require.NoError(t, err)
	inter = x509.NewCertPool()
	inter.AddCert(p.ServerCA.Cert)
	_, err = leaf.Verify(x509.VerifyOptions{DNSName: "localhost", Roots: p.ServerPool(), Intermediates: inter})
	require.NoError(t, err)

	assert.Error(t, p.FactoryIssuing.Cert.CheckSignatureFrom(p.DeviceRoot.Cert), "заводская иерархия — отдельный корень")
	assert.Error(t, p.ServerCA.Cert.CheckSignatureFrom(p.DeviceRoot.Cert), "серверная иерархия — отдельный корень")
	for _, f := range []string{testkit.PKIFileDeviceCA, testkit.PKIFileFactoryCA, testkit.PKIFileServerRoot, testkit.PKIFileProvisionerKey} {
		_, err := os.Stat(p.File(f))
		assert.NoError(t, err, f)
	}
}
