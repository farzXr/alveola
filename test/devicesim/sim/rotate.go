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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

// RotationWindow — за сколько до истечения устройство ротирует
// сертификат (FR-17c; 10f/03, thresholdRule) — как прошивка (R1.1.7).
const RotationWindow = 14 * 24 * time.Hour

// RotationDue — пора ротировать сертификат, истекающий в expiresAt.
func RotationDue(expiresAt, now time.Time) bool { return expiresAt.Sub(now) <= RotationWindow }

// RotateConfig — плановая ротация операционного сертификата (R1.1.6) так,
// как её выполняет прошивка: по действующему операционному сертификату,
// на новый ключ.
type RotateConfig struct {
	// URL, ServerName, Roots — как у BootstrapConfig.
	URL        string
	ServerName string
	Roots      *x509.CertPool
	// Current — действующий операционный сертификат с ключом.
	Current tls.Certificate
	// Key — новый ключ; nil — новый ECDSA P-256 (прошивка — RSA-3072).
	Key crypto.Signer
	// BrokerServerName — имя в сертификате брокера (как у BootstrapConfig).
	BrokerServerName string
	// IdempotencyKey — ключ повтора; пусто — новый UUID.
	IdempotencyKey string
}

// ErrRotate — точка входа отказала в ротации (ответ не 200); в тексте —
// код и тело ответа RFC 9457.
var ErrRotate = errors.New("sim: ротация отклонена")

// Rotate предъявляет действующий операционный сертификат точке входа
// устройств и получает новый на новый ключ (POST
// /api/v1/devices/certificate/rotate). Прежний сертификат продолжает
// действовать до подтверждения нового публикацией либо до конца окна
// перекрытия: устройство переподключается к брокеру с новым и после
// этого прежний не нужен.
func Rotate(ctx context.Context, cfg RotateConfig) (Operational, error) {
	current := cfg.Current
	if current.Leaf == nil {
		leaf, err := x509.ParseCertificate(current.Certificate[0])
		if err != nil {
			return Operational{}, fmt.Errorf("sim: операционный сертификат: %w", err)
		}
		current.Leaf = leaf
	}
	id, err := uuid.Parse(current.Leaf.Subject.CommonName)
	if err != nil {
		return Operational{}, fmt.Errorf("sim: CN операционного сертификата — не device_id: %w", err)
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
	endpoint, err := url.Parse(strings.TrimSuffix(cfg.URL, "/") + "/api/v1/devices/certificate/rotate")
	if err != nil {
		return Operational{}, fmt.Errorf("sim: адрес точки входа: %w", err)
	}
	serverName := cfg.ServerName
	if serverName == "" {
		serverName = endpoint.Hostname()
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: cfg.Roots, ServerName: serverName, Certificates: []tls.Certificate{current}, MinVersion: tls.VersionTLS12,
	}}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return Operational{}, err
	}
	idem := cfg.IdempotencyKey
	if idem == "" {
		idem = uuid.NewString()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idem)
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
		return Operational{}, fmt.Errorf("%w: %d %s", ErrRotate, resp.StatusCode, raw)
	}
	var out struct {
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
