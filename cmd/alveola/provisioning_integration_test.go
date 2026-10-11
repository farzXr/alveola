//go:build integration

package main

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/testkit"
)

// setDeviceEnv включает точку входа устройств (R1.1.2) с PKI теста и
// возвращает её адрес.
func setDeviceEnv(t *testing.T) string {
	t.Helper()
	p := testkit.PKI(t)
	addr := freeAddr(t)
	t.Setenv("ALVEOLA_PROVISIONING__ADDR", addr)
	t.Setenv("ALVEOLA_PROVISIONING__CERT_FILE", p.File(testkit.PKIFileServerCert))
	t.Setenv("ALVEOLA_PROVISIONING__KEY_FILE", p.File(testkit.PKIFileServerKey))
	t.Setenv("ALVEOLA_PROVISIONING__FACTORY_CA_FILE", p.File(testkit.PKIFileFactoryCA))
	t.Setenv("ALVEOLA_PROVISIONING__DEVICE_CA_FILE", p.File(testkit.PKIFileDeviceCA))
	return addr
}

// deviceKey — ключ устройства и запрос на сертификат с CN = device_id. В
// прошивке заводской ключ — в периферии DS, операционный порождается
// заново при каждом выпуске (R1.0.3); здесь оба — ECDSA P-256.
func deviceKey(t *testing.T, id uuid.UUID) (crypto.Signer, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: id.String()}}, key)
	require.NoError(t, err)
	return key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

// factoryTLS — заводской сертификат устройства id с серийным номером
// serial, выпущенный заводским центром PKI теста (как станцией
// производства), с цепочкой.
func factoryTLS(t *testing.T, id uuid.UUID, serial string) tls.Certificate {
	t.Helper()
	p := testkit.PKI(t)
	key, csr := deviceKey(t, id)
	cert, err := domain.SignFactoryCertificate(p.FactoryIssuing.Cert, p.FactoryIssuing.Key, csr, id, serial, time.Now(),
		domain.FactoryCertLifetime)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{cert.Raw, p.FactoryIssuing.Cert.Raw}, PrivateKey: key, Leaf: cert}
}

// startAppWithDevices — приложение с точкой входа устройств: как
// startApp, но с provisioning.* до запуска. Возвращает адреса и адрес
// точки входа.
func startAppWithDevices(t *testing.T) (addrs, string) {
	t.Helper()
	a := setEnv(t)
	device := setDeviceEnv(t)
	done := startRun(t, a)
	t.Cleanup(func() {
		require.NoError(t, syscall.Kill(syscall.Getpid(), syscall.SIGTERM))
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(20 * time.Second):
			t.Error("приложение не остановилось")
		}
	})
	return a, device
}

// devicePost — запрос устройства к точке входа: сертификат клиента cert,
// сервер проверяется корнем серверов по имени localhost.
func devicePost(t *testing.T, addr, path string, cert *tls.Certificate, body string) (int, string, error) {
	t.Helper()
	cfg := &tls.Config{RootCAs: testkit.PKI(t).ServerPool(), ServerName: "localhost", MinVersion: tls.VersionTLS12}
	if cert != nil {
		cfg.Certificates = []tls.Certificate{*cert}
	}
	tr := &http.Transport{TLSClientConfig: cfg}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://"+addr+"/api/v1"+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", uuid.NewString())
	resp, err := (&http.Client{Transport: tr, Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close() //nolint:errcheck // тест
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

// Точка входа устройств (R1.1.2) — отдельный слушатель serve: без
// сертификата клиента соединение не устанавливается, токен не нужен и не
// проверяется; первичный выпуск — только по заводскому сертификату
// (операционный — 401); сама операция до R1.1.3 отвечает 404.
func TestServe_DeviceEndpoint(t *testing.T) {
	a, device := startAppWithDevices(t)

	_, _, err := devicePost(t, device, "/devices/bootstrap", nil, `{}`)
	require.Error(t, err, "без сертификата клиента")

	id := uuid.New()
	factory := factoryTLS(t, id, "ALV-E-"+id.String()[:8])
	status, body, err := devicePost(t, device, "/devices/bootstrap", &factory, `{}`)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, status, body)
	assert.Contains(t, body, "not-found")

	operational := testkit.PKI(t).DeviceCert(t, id.String())
	status, body, err = devicePost(t, device, "/devices/bootstrap", &operational, `{}`)
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnauthorized, status, body)

	// Клиентский слушатель операций сервера device не обслуживает
	// сертификатом: на нём bootstrap — нереализованная операция Gateway.
	code, err := get(t.Context(), "http://"+a.public+"/api/v1/devices/bootstrap")
	require.NoError(t, err)
	assert.NotEqual(t, http.StatusOK, code)
}
