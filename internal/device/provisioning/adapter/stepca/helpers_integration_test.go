//go:build integration

package stepca_test

import (
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"testing"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

func foreignJWK(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	b, err := json.Marshal(jose.JSONWebKey{Key: key, KeyID: "foreign", Algorithm: string(jose.ES256)})
	require.NoError(t, err)
	return string(b)
}

func tlsConfig(s testkit.StepCAServer) *tls.Config {
	roots := x509.NewCertPool()
	roots.AddCert(s.PKI.DeviceRoot.Cert)
	return &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
}
