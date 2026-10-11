// Package stepca — клиент удостоверяющего центра устройств step-ca
// (13a-technology-stack.md, раздел 11.1; R1.1.1): выпуск операционного
// сертификата по запросу на сертификат и отзыв по серийному номеру через
// API центра от имени провизионера JWK.
//
// Почему провизионер JWK, а не X5C. Оба аутентифицируют приложение перед
// центром одноразовым токеном, подписанным его ключом; отличие — в
// происхождении ключа. Ключ X5C — это сертификат, выпущенный корнем,
// которому доверяет провизионер: у него свой срок, и его продление —
// ещё один жизненный цикл сертификата со своими отказами (истёк — выпуск
// сертификатов устройств остановился). Ключ JWK срока не имеет, хранится
// в Secret приложения (на R2 — OpenBao) и меняется вместе с ca.json одной
// процедурой (13-runbook.md, плейбук 4.43). ACME для устройств
// неприменим: устройство не может пройти проверку владения именем.
package stepca

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"alveola/internal/platform/clock"
)

// Config — параметры клиента.
type Config struct {
	// URL — адрес API центра (https://step-ca:9000). Его имя обязано
	// входить в dnsNames центра: по нему центр проверяет аудиторию токена.
	URL string
	// RootPEM — корень устройств: им проверяется сертификат TLS центра.
	RootPEM []byte
	// Provisioner — имя провизионера JWK (deploy/step-ca/ca.json).
	Provisioner string
	// Key — закрытый ключ провизионера, JWK в JSON.
	Key string
	// Clock — время токенов; nil — clock.System.
	Clock clock.Clock
	// Timeout — предел одного запроса к центру; 0 — 10 с.
	Timeout time.Duration
}

// Client — клиент step-ca.
type Client struct {
	url         string
	provisioner string
	signer      jose.Signer
	http        *http.Client
	clock       clock.Clock
}

// ErrRejected — центр отказал в выпуске или отзыве (4xx): запрос не
// соответствует шаблону или ограничениям провизионера. Повтор того же
// запроса не поможет.
var ErrRejected = errors.New("stepca: центр отказал")

// tokenTTL — срок одноразового токена: только на время одного запроса.
const tokenTTL = 5 * time.Minute

// New возвращает клиент. Ключ провизионера разбирается здесь: ошибка
// ключа — отказ запуска, а не отказ первого выпуска.
func New(cfg Config) (*Client, error) {
	var key jose.JSONWebKey
	if err := key.UnmarshalJSON([]byte(cfg.Key)); err != nil {
		return nil, fmt.Errorf("stepca: ключ провизионера: %w", err)
	}
	if key.IsPublic() {
		return nil, errors.New("stepca: ключ провизионера — открытый: нужен закрытый JWK")
	}
	alg := jose.SignatureAlgorithm(key.Algorithm)
	if alg == "" {
		alg = jose.ES256
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", key.KeyID))
	if err != nil {
		return nil, fmt.Errorf("stepca: ключ провизионера: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(cfg.RootPEM) {
		return nil, errors.New("stepca: в корне устройств нет сертификата")
	}
	if cfg.Provisioner == "" || cfg.URL == "" {
		return nil, errors.New("stepca: нужны адрес центра и имя провизионера")
	}
	clk := cfg.Clock
	if clk == nil {
		clk = clock.System{}
	}
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	return &Client{
		url:         strings.TrimSuffix(cfg.URL, "/"),
		provisioner: cfg.Provisioner,
		signer:      signer,
		clock:       clk,
		http: &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				TLSClientConfig:   &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
				ForceAttemptHTTP2: true,
			},
		},
	}, nil
}

// Issued — выпущенный сертификат.
type Issued struct {
	// Certificate — сертификат устройства.
	Certificate *x509.Certificate
	// Chain — промежуточные центры от издателя к корню (без корня).
	Chain []*x509.Certificate
}

// PEM — сертификат с цепочкой в PEM: в таком виде его получает
// устройство и предъявляет брокеру.
func (i Issued) PEM() []byte {
	var b bytes.Buffer
	for _, c := range append([]*x509.Certificate{i.Certificate}, i.Chain...) {
		_ = pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}) //nolint:errcheck // запись в буфер не отказывает
	}
	return b.Bytes()
}

// Sign выпускает сертификат по запросу csr с общим именем subject и
// сроком ttl. Профиль сертификата (назначение ключа, отсутствие
// альтернативных имён) задаёт шаблон провизионера (deploy/step-ca/
// device.tpl), верхнюю границу срока — его claims (2160 ч, FR-17c):
// запрос большего срока центр отвергает (ErrRejected). Общее имя запроса
// центр сверяет с subject токена.
func (c *Client) Sign(ctx context.Context, csr *x509.CertificateRequest, subject string, ttl time.Duration) (Issued, error) {
	ott, err := c.token(subject, "/1.0/sign", []string{subject})
	if err != nil {
		return Issued{}, err
	}
	body := map[string]string{
		"csr":      string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr.Raw})),
		"ott":      ott,
		"notAfter": ttl.String(),
	}
	var resp struct {
		CertChain []string `json:"certChain"`
	}
	if err := c.post(ctx, "/1.0/sign", body, &resp); err != nil {
		return Issued{}, err
	}
	var certs []*x509.Certificate
	for _, p := range resp.CertChain {
		block, _ := pem.Decode([]byte(p))
		if block == nil {
			return Issued{}, errors.New("stepca: в ответе центра не PEM")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return Issued{}, fmt.Errorf("stepca: сертификат в ответе: %w", err)
		}
		certs = append(certs, cert)
	}
	if len(certs) == 0 {
		return Issued{}, errors.New("stepca: в ответе центра нет сертификата")
	}
	return Issued{Certificate: certs[0], Chain: certs[1:]}, nil
}

// Revoke отзывает сертификат serial с причиной reasonCode (RFC 5280,
// раздел 5.3.1: 1 — компрометация ключа, 4 — замена, 5 — прекращение
// работы) и пояснением reason. Отзыв пассивный: центр вносит сертификат
// в свою базу и в список отзыва (crl.generateOnRevoke); доставку списка
// брокеру, бан идентификатора клиента и разрыв сессии выполняет
// приложение (R1.1.5). Повторный отзыв уже отозванного — ErrRejected.
func (c *Client) Revoke(ctx context.Context, serial *big.Int, reasonCode int, reason string) error {
	ott, err := c.token(serial.String(), "/1.0/revoke", nil)
	if err != nil {
		return err
	}
	body := map[string]any{
		"serial":     serial.String(),
		"ott":        ott,
		"passive":    true,
		"reasonCode": reasonCode,
		"reason":     reason,
	}
	return c.post(ctx, "/1.0/revoke", body, nil)
}

// CRL — текущий список отзыва центра в DER (GET /1.0/crl): центр
// перевыпускает его при каждом отзыве (crl.generateOnRevoke в ca.json) и
// по расписанию (renewPeriod). Токен не нужен: список — открытые данные.
// Брокер забирает список не у центра, а у приложения (адрес
// crlDistributionPoints в шаблоне device.tpl, R1.1.5): у центра одна
// реплика, а без списка брокер отказывает всем подключениям устройств.
func (c *Client) CRL(ctx context.Context) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url+"/1.0/crl", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("stepca: /1.0/crl: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // тело прочитано
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCRL+1))
	if err != nil {
		return nil, fmt.Errorf("stepca: /1.0/crl: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("stepca: /1.0/crl: %d", resp.StatusCode)
	}
	if len(raw) > maxCRL {
		return nil, fmt.Errorf("stepca: /1.0/crl: список больше %d байт", maxCRL)
	}
	return raw, nil
}

// maxCRL — предел размера списка отзыва: запись — около 40 байт, 8 МБ —
// сотни тысяч отозванных сертификатов.
const maxCRL = 8 << 20

// token — одноразовый токен провизионера: издатель — имя провизионера,
// аудитория — адрес операции, jti — случайный (центр отвергает
// повторное использование токена).
func (c *Client) token(subject, path string, sans []string) (string, error) {
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", err
	}
	now := c.clock.Now()
	claims := struct {
		jwt.Claims
		SANs []string `json:"sans,omitempty"`
	}{
		Claims: jwt.Claims{
			Issuer:    c.provisioner,
			Subject:   subject,
			Audience:  jwt.Audience{c.url + path},
			NotBefore: jwt.NewNumericDate(now.Add(-30 * time.Second)),
			IssuedAt:  jwt.NewNumericDate(now),
			Expiry:    jwt.NewNumericDate(now.Add(tokenTTL)),
			ID:        hex.EncodeToString(jti),
		},
		SANs: sans,
	}
	tok, err := jwt.Signed(c.signer).Claims(claims).Serialize()
	if err != nil {
		return "", fmt.Errorf("stepca: токен: %w", err)
	}
	return tok, nil
}

// post отправляет запрос API центра. Отказ 4xx — ErrRejected с
// сообщением центра; 5xx и сеть — прочие ошибки (повторяемые).
func (c *Client) post(ctx context.Context, path string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("stepca: %s: %w", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // тело прочитано
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("stepca: %s: %w", path, err)
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e) //nolint:errcheck // сообщение необязательно
		if resp.StatusCode < 500 {
			return fmt.Errorf("%w: %s: %d %s", ErrRejected, path, resp.StatusCode, e.Message)
		}
		return fmt.Errorf("stepca: %s: %d %s", path, resp.StatusCode, e.Message)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("stepca: %s: ответ: %w", path, err)
	}
	return nil
}
