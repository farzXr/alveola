package sim

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"alveola/internal/device/provisioning/domain"
)

// FactoryIdentity — заводской сертификат устройства (с цепочкой) и его
// ключ. На производстве их записывает станция (deploy/pki/pki.sh
// factory-cert, ключ — в периферии DS); на стендах и в тестах —
// NewFactoryIdentity заводским центром стенда.
type FactoryIdentity = tls.Certificate

// NewFactoryIdentity выпускает заводской сертификат устройства deviceID с
// серийным номером serial заводским промежуточным центром ca (ключ caKey)
// на новый ключ ECDSA P-256 — тем же профилем, что станция производства
// (domain.SignFactoryCertificate).
func NewFactoryIdentity(ca *x509.Certificate, caKey crypto.Signer, deviceID uuid.UUID, serial string) (FactoryIdentity, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	csr, err := CSR(key, deviceID)
	if err != nil {
		return tls.Certificate{}, err
	}
	cert, err := domain.SignFactoryCertificate(ca, caKey, csr, deviceID, serial, time.Now(), domain.FactoryCertLifetime)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{cert.Raw, ca.Raw}, PrivateKey: key, Leaf: cert}, nil
}

// CSR — запрос на сертификат устройства deviceID (PKCS#10, PEM): CN —
// идентификатор устройства, расширений нет (domain.ParseCSR).
func CSR(key crypto.Signer, deviceID uuid.UUID) ([]byte, error) {
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: deviceID.String()},
	}, key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), nil
}

// BootstrapConfig — первичный выпуск операционного сертификата (R1.1.3)
// так, как его выполняет прошивка.
type BootstrapConfig struct {
	// URL — точка входа устройств: https://device.alveola.ru (без /api/v1).
	URL string
	// ServerName — имя в сертификате точки входа; пусто — хост из URL
	// (задаётся, когда точка входа доступна через kubectl port-forward).
	ServerName string
	// Roots — доверие к сертификатам точки входа и брокера: корень
	// серверов.
	Roots *x509.CertPool
	// Factory — заводской сертификат с ключом: идентичность устройства.
	Factory FactoryIdentity
	// Key — ключ операционного сертификата; nil — новый ECDSA P-256.
	// Прошивка порождает операционный ключ RSA-3072 заново при каждом
	// выпуске (R1.0.3); симулятору быстрее P-256, точка входа принимает оба.
	Key crypto.Signer
	// BrokerServerName — имя в сертификате брокера; пусто — хост из
	// адреса брокера, полученного в ответе.
	BrokerServerName string
}

// Operational — результат первичного выпуска: устройство, адрес брокера,
// срок и готовая конфигурация TLS для Config.TLS.
type Operational struct {
	DeviceID  uuid.UUID
	MQTTURL   string
	ExpiresAt time.Time
	TLS       *tls.Config
	// Certificate — операционный сертификат с цепочкой и ключом.
	Certificate tls.Certificate
}

// ErrBootstrap — точка входа отказала (ответ не 200); в тексте — код и
// тело ответа RFC 9457.
var ErrBootstrap = errors.New("sim: первичный выпуск отклонён")

// Bootstrap предъявляет заводской сертификат точке входа устройств,
// отправляет запрос на сертификат на ключ устройства и возвращает
// операционный сертификат (POST /api/v1/devices/bootstrap).
func Bootstrap(ctx context.Context, cfg BootstrapConfig) (Operational, error) {
	if cfg.Factory.Leaf == nil {
		leaf, err := x509.ParseCertificate(cfg.Factory.Certificate[0])
		if err != nil {
			return Operational{}, fmt.Errorf("sim: заводской сертификат: %w", err)
		}
		cfg.Factory.Leaf = leaf
	}
	id, err := uuid.Parse(cfg.Factory.Leaf.Subject.CommonName)
	if err != nil {
		return Operational{}, fmt.Errorf("sim: CN заводского сертификата — не device_id: %w", err)
	}
	key := cfg.Key
	if key == nil {
		if key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			return Operational{}, err
		}
	}
	csr, err := CSR(key, id)
	if err != nil {
		return Operational{}, err
	}
	body, err := json.Marshal(map[string][]byte{"csr": csr})
	if err != nil {
		return Operational{}, err
	}
	endpoint, err := url.Parse(strings.TrimSuffix(cfg.URL, "/") + "/api/v1/devices/bootstrap")
	if err != nil {
		return Operational{}, fmt.Errorf("sim: адрес точки входа: %w", err)
	}
	serverName := cfg.ServerName
	if serverName == "" {
		serverName = endpoint.Hostname()
	}
	// Как прошивка: TLS 1.2 — заводской ключ в периферии DS подписывает
	// только PKCS#1 v1.5 (R1.0.3), и точка входа обязана принять такое
	// рукопожатие.
	tr := &http.Transport{TLSClientConfig: &tls.Config{ // #nosec G402 -- TLS 1.2 прошивки, см. выше
		RootCAs: cfg.Roots, ServerName: serverName, Certificates: []tls.Certificate{cfg.Factory},
		MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12,
	}}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return Operational{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", uuid.NewString())
	resp, err := (&http.Client{Transport: tr, Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return Operational{}, fmt.Errorf("sim: точка входа устройств: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // тело прочитано
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Operational{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return Operational{}, fmt.Errorf("%w: %d %s", ErrBootstrap, resp.StatusCode, raw)
	}
	var out struct {
		DeviceID               string    `json:"deviceId"`
		OperationalCertificate string    `json:"operationalCertificate"`
		ExpiresAt              time.Time `json:"expiresAt"`
		MQTTEndpoint           string    `json:"mqttEndpoint"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Operational{}, fmt.Errorf("sim: ответ точки входа: %w", err)
	}
	cert, err := Certificate([]byte(out.OperationalCertificate), key)
	if err != nil {
		return Operational{}, err
	}
	return Operational{
		DeviceID:    id,
		MQTTURL:     out.MQTTEndpoint,
		ExpiresAt:   out.ExpiresAt,
		Certificate: cert,
		TLS:         ClientTLS(cert, cfg.Roots, cfg.BrokerServerName),
	}, nil
}

// Certificate — сертификат с цепочкой (PEM) и его ключ для tls.Config.
func Certificate(chainPEM []byte, key crypto.Signer) (tls.Certificate, error) {
	var c tls.Certificate
	for rest := chainPEM; ; {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type == "CERTIFICATE" {
			c.Certificate = append(c.Certificate, b.Bytes)
		}
	}
	if len(c.Certificate) == 0 {
		return tls.Certificate{}, errors.New("sim: в ответе нет сертификата")
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("sim: операционный сертификат: %w", err)
	}
	c.Leaf, c.PrivateKey = leaf, key
	return c, nil
}

// ClientTLS — конфигурация TLS устройства для слушателя брокера:
// операционный сертификат и доверие к сертификату брокера (корень
// серверов); serverName — имя сертификата брокера (пусто — хост адреса).
func ClientTLS(cert tls.Certificate, roots *x509.CertPool, serverName string) *tls.Config {
	return &tls.Config{RootCAs: roots, ServerName: serverName, Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
}
