//go:build e2e

package e2e

import (
	"context"
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"alveola/test/devicesim/sim"
)

// pkiFile — файл материала стенда из E2E_PKI_DIR: корень серверов и
// заводской промежуточный центр стенда (R1.1.1).
func (c config) pkiFile(name string) string { return filepath.Join(c.PKIDir, name) }

// serverRoots — доверие устройства к точке входа и брокеру стенда.
func (c config) serverRoots(t *testing.T) *x509.CertPool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(c.pkiFile("server-root.crt")))
	require.NoError(t, err, "E2E_PKI_DIR: корень серверов стенда")
	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM(raw), "server-root.crt")
	return pool
}

// bootstrap — US-301 на стенде: заводской сертификат устройства выпускает
// заводской центр стенда (как станция производства), операционный
// устройство получает первичным выпуском на точке входа устройств.
func (c config) bootstrap(t *testing.T, deviceID, serial string) sim.Operational {
	t.Helper()
	ca, err := tls.LoadX509KeyPair(c.pkiFile("factory-issuing.crt"), c.pkiFile("factory-issuing.key"))
	require.NoError(t, err, "E2E_PKI_DIR: заводской центр стенда")
	caCert, err := x509.ParseCertificate(ca.Certificate[0])
	require.NoError(t, err)
	signer, ok := ca.PrivateKey.(crypto.Signer)
	require.True(t, ok)
	factory, err := sim.NewFactoryIdentity(caCert, signer, uuid.MustParse(deviceID), serial)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	op, err := sim.Bootstrap(ctx, sim.BootstrapConfig{URL: c.DeviceURL, ServerName: c.DeviceServerName,
		Roots: c.serverRoots(t), Factory: factory, BrokerServerName: c.MQTTServerName})
	require.NoError(t, err, "первичный выпуск сертификата устройства")
	require.Equal(t, deviceID, op.DeviceID.String())
	return op
}

// operational — устройство с уже выпущенным сертификатом (PEM сертификата
// и ключа — из состояния учебного восстановления).
func (c config) operational(t *testing.T, certPEM, keyPEM string) sim.Operational {
	t.Helper()
	block, _ := pem.Decode([]byte(keyPEM))
	require.NotNil(t, block, "ключ устройства")
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	require.NoError(t, err)
	signer, ok := key.(crypto.Signer)
	require.True(t, ok)
	cert, err := sim.Certificate([]byte(certPEM), signer)
	require.NoError(t, err)
	return sim.Operational{DeviceID: uuid.MustParse(cert.Leaf.Subject.CommonName), Certificate: cert,
		TLS: sim.ClientTLS(cert, c.serverRoots(t), c.MQTTServerName)}
}

// keyPEM — ключ операционного сертификата в PKCS#8 PEM.
func keyPEM(t *testing.T, op sim.Operational) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(op.Certificate.PrivateKey)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// certPEM — операционный сертификат с цепочкой в PEM.
func certPEM(op sim.Operational) string {
	var out []byte
	for _, der := range op.Certificate.Certificate {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	return string(out)
}

// publishAs — count показаний устройства op по mTLS (R1.1.4) в слушатель
// устройств стенда (E2E_MQTT_URL).
func (c config) publishAs(t *testing.T, op sim.Operational, scenario sim.Scenario, count int) sim.Stats {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), c.Wait)
	defer cancel()
	stats, err := sim.Run(ctx, sim.Config{
		BrokerURL: c.MQTTURL, DeviceID: op.DeviceID, TLS: op.TLS,
		Interval: 2 * time.Second, HeartbeatInterval: 5 * time.Second, Scenario: scenario, Count: count,
		Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	require.Equal(t, count, stats.Telemetry)
	return stats
}
