//go:build integration

package main

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/testkit"
)

// setDeviceEnv включает точку входа устройств (R1.1.2) с PKI теста,
// выпуск сертификатов step-ca теста (R1.1.3) и отзыв через HTTP API
// брокера теста (R1.1.5) и возвращает адрес точки входа.
func setDeviceEnv(t *testing.T) string {
	t.Helper()
	p := testkit.PKI(t)
	ca := testkit.StepCA(t)
	addr := freeAddr(t)
	t.Setenv("ALVEOLA_PROVISIONING__ADDR", addr)
	t.Setenv("ALVEOLA_PROVISIONING__CERT_FILE", p.File(testkit.PKIFileServerCert))
	t.Setenv("ALVEOLA_PROVISIONING__KEY_FILE", p.File(testkit.PKIFileServerKey))
	t.Setenv("ALVEOLA_PROVISIONING__FACTORY_CA_FILE", p.File(testkit.PKIFileFactoryCA))
	t.Setenv("ALVEOLA_PROVISIONING__DEVICE_CA_FILE", p.File(testkit.PKIFileDeviceCA))
	t.Setenv("ALVEOLA_PROVISIONING__CA_URL", ca.URL)
	t.Setenv("ALVEOLA_PROVISIONING__CA_ROOT_FILE", ca.RootFile)
	t.Setenv("ALVEOLA_PROVISIONING__CA_PROVISIONER_KEY_FILE", p.File(testkit.PKIFileProvisionerKey))
	t.Setenv("ALVEOLA_PROVISIONING__MQTT_URL", "mqtts://localhost:8883")
	// Отзыв (R1.1.5): HTTP API брокера теста.
	broker := testkit.EMQX(t)
	t.Setenv("ALVEOLA_PROVISIONING__BROKER_API_URL", broker.DashboardURL)
	t.Setenv("ALVEOLA_PROVISIONING__BROKER_API_KEY", broker.APIKey)
	t.Setenv("ALVEOLA_PROVISIONING__BROKER_API_SECRET", broker.APISecret)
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

// provisionDevice заносит непривязанное устройство в реестр (как загрузка
// партии) и возвращает идентификатор и серийный номер.
func provisionDevice(t *testing.T, a addrs) (uuid.UUID, string) {
	t.Helper()
	id := uuid.New()
	serial := "ALV-S-" + id.String()[:13]
	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	_, err = conn.Exec(t.Context(), `INSERT INTO devices.devices (device_id, serial_number, status) VALUES ($1, $2, 'PROVISIONED')`,
		id, serial)
	require.NoError(t, err)
	return id, serial
}

// bootstrapBody — тело bootstrapDevice: запрос на сертификат (PEM) в
// base64 (format: byte контракта).
func bootstrapBody(csr []byte) string {
	return `{"csr":"` + base64.StdEncoding.EncodeToString(csr) + `"}`
}

// Точка входа устройств (R1.1.2) — отдельный слушатель serve: без
// сертификата клиента соединение не устанавливается, токен не нужен и не
// проверяется; первичный выпуск — только по заводскому сертификату
// (операционный — 401).
func TestServe_DeviceEndpoint(t *testing.T) {
	a, device := startAppWithDevices(t)

	_, _, err := devicePost(t, device, "/devices/bootstrap", nil, `{}`)
	require.Error(t, err, "без сертификата клиента")

	id := uuid.New()
	operational := testkit.PKI(t).DeviceCert(t, id.String())
	status, body, err := devicePost(t, device, "/devices/bootstrap", &operational, `{}`)
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnauthorized, status, body)

	// Клиентский слушатель операций сервера device не обслуживает.
	code, err := get(t.Context(), "http://"+a.public+"/api/v1/devices/bootstrap")
	require.NoError(t, err)
	assert.NotEqual(t, http.StatusOK, code)
}

// US-301 (первая часть), FR-13, через serve: устройство при первом
// включении предъявляет заводской сертификат и запрос на сертификат на
// свой ключ и получает операционный сертификат с CN = device_id, срок ≤ 90
// суток, цепочкой до корня устройств, топиками и адресом брокера; повтор
// с тем же ключом — тот же сертификат.
func TestServe_US301_Bootstrap(t *testing.T) {
	a, device := startAppWithDevices(t)
	id, serial := provisionDevice(t, a)
	factory := factoryTLS(t, id, serial)
	key, csr := deviceKey(t, id)

	status, body, err := devicePost(t, device, "/devices/bootstrap", &factory, bootstrapBody(csr))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, body)
	var res struct {
		DeviceID               string    `json:"deviceId"`
		OperationalCertificate string    `json:"operationalCertificate"`
		ExpiresAt              time.Time `json:"expiresAt"`
		MQTTEndpoint           string    `json:"mqttEndpoint"`
		TelemetryTopic         string    `json:"telemetryTopic"`
		CommandTopic           string    `json:"commandTopic"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &res))
	assert.Equal(t, id.String(), res.DeviceID)
	assert.Equal(t, "devices/"+id.String()+"/telemetry", res.TelemetryTopic)
	assert.Equal(t, "devices/"+id.String()+"/commands", res.CommandTopic)
	assert.Equal(t, "mqtts://localhost:8883", res.MQTTEndpoint)

	block, rest := pem.Decode([]byte(res.OperationalCertificate))
	require.NotNil(t, block)
	cert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	inter, _ := pem.Decode(rest)
	require.NotNil(t, inter, "промежуточный центр в цепочке")
	issuing, err := x509.ParseCertificate(inter.Bytes)
	require.NoError(t, err)
	assert.Equal(t, id.String(), cert.Subject.CommonName)
	pub, ok := key.Public().(interface{ Equal(crypto.PublicKey) bool })
	require.True(t, ok)
	assert.True(t, pub.Equal(cert.PublicKey), "сертификат выпущен на ключ устройства")
	assert.LessOrEqual(t, time.Until(cert.NotAfter), 90*24*time.Hour)
	pool := x509.NewCertPool()
	pool.AddCert(issuing)
	_, err = cert.Verify(x509.VerifyOptions{Roots: testkit.PKI(t).DevicePool(), Intermediates: pool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	require.NoError(t, err)

	status, body, err = devicePost(t, device, "/devices/bootstrap", &factory, bootstrapBody(csr))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, body)
	var again struct {
		OperationalCertificate string `json:"operationalCertificate"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &again))
	assert.Equal(t, res.OperationalCertificate, again.OperationalCertificate, "повтор с тем же ключом — тот же сертификат")
}
