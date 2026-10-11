package httpin_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pires/go-proxyproto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/adapter/httpin"
	"alveola/internal/device/provisioning/domain"
	"alveola/internal/device/provisioning/port"
	"alveola/internal/device/provisioning/port/mocks"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/ratelimit"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// problems — ответ об ошибке по виду apperr (problem.Mapper Gateway
// модулю недоступен по правилам depguard).
var problems = httpx.ProblemWriterFunc(func(w http.ResponseWriter, _ *http.Request, err error) {
	if rl, ok := apperr.RateLimitOf(err); ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(rl.RetryAfter.Seconds())))
	}
	w.WriteHeader(apperr.KindOf(err).HTTPStatus())
})

// limiter — ограничитель теста: запоминает ключи, отвечает deny.
type limiter struct {
	mu   sync.Mutex
	keys []string
	deny bool
}

func (l *limiter) Take(_ context.Context, keys ...ratelimit.Key) (ratelimit.Decision, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range keys {
		l.keys = append(l.keys, k.Name)
	}
	if l.deny {
		return ratelimit.Decision{Allowed: false, Limit: 5, RetryAfter: 30 * time.Minute, Exceeded: keys[0].Name}, nil
	}
	return ratelimit.Decision{Allowed: true, Limit: 5, Remaining: 4}, nil
}

func (l *limiter) taken() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.keys...)
}

type endpoint struct {
	addr    string
	limiter *limiter
	pki     *testkit.TestPKI
	// port — порт выпуска; по умолчанию отвечает успехом на любой запрос
	// (Maybe): тесты точки входа проверяют её, а не выпуск.
	port *mocks.DeviceProvisioning
	// firmware — сервер OTA теста (R1.2.1).
	firmware *fakeFirmware
}

// start поднимает точку входа на 127.0.0.1:0 тем же путём, что serve:
// httpx.Server с WithTLS (и WithListener, если wrap задан).
func start(t *testing.T, certFile, keyFile string, wrap func(net.Listener) net.Listener) *endpoint {
	t.Helper()
	p := testkit.PKI(t)
	factory, err := os.ReadFile(p.File(testkit.PKIFileFactoryCA))
	require.NoError(t, err)
	device, err := os.ReadFile(p.File(testkit.PKIFileDeviceCA))
	require.NoError(t, err)
	trust, err := httpin.NewTrust(factory, device)
	require.NoError(t, err)
	if certFile == "" {
		certFile, keyFile = p.File(testkit.PKIFileServerCert), p.File(testkit.PKIFileServerKey)
	}
	cfg, err := httpin.ServerTLS(certFile, keyFile, trust)
	require.NoError(t, err)
	l := &limiter{}
	prov := mocks.NewDeviceProvisioning(t)
	fw := &fakeFirmware{}
	mux := http.NewServeMux()
	mux.Handle(httpin.BaseURL+"/", httpin.Handler(httpin.Options{Provisioning: prov, Trust: trust, Limiter: l,
		Firmware: fw, Problems: problems, Logger: slog.New(slog.DiscardHandler)}))
	opts := []httpx.ServerOption{httpx.WithTLS(cfg)}
	if wrap != nil {
		opts = append(opts, httpx.WithListener(wrap))
	}
	srv := httpx.NewServer("device", "127.0.0.1:0", httpx.Chain(mux, httpx.ClientIP(nil)),
		config.HTTP{ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, ShutdownTimeout: 5 * time.Second},
		slog.New(slog.DiscardHandler), opts...)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-srv.Listening():
	case err := <-done:
		t.Fatalf("точка входа: %v", err)
	}
	return &endpoint{addr: srv.Addr(), limiter: l, pki: p, port: prov, firmware: fw}
}

// issued — успешный ответ порта выпуска.
func issued(req port.IssueCertificateRequest) port.IssueCertificateResponse {
	id := req.DeviceID.String()
	return port.IssueCertificateResponse{DeviceID: req.DeviceID, OperationalCertificatePEM: "PEM",
		MQTTEndpoint: "mqtts://mqtt.example:8883", ExpiresAt: time.Now().Add(time.Hour),
		TelemetryTopic: "devices/" + id + "/telemetry", HeartbeatTopic: "devices/" + id + "/heartbeat",
		CommandTopic: "devices/" + id + "/commands", CommandAckTopic: "devices/" + id + "/commands/ack",
		HeartbeatIntervalSec: 30, CertificateSerialHex: "ab"}
}

// issueAny — порт отвечает успехом на любой запрос выпуска и ротации.
func (e *endpoint) issueAny() {
	e.port.EXPECT().IssueCertificate(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req port.IssueCertificateRequest) (port.IssueCertificateResponse, error) {
			return issued(req), nil
		}).Maybe()
	e.port.EXPECT().RotateCertificate(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req port.RotateCertificateRequest) (port.RotateCertificateResponse, error) {
			return rotated(req), nil
		}).Maybe()
}

// factoryCert — заводской сертификат устройства с цепочкой заводского
// промежуточного центра, как его прошивает станция производства.
func factoryCert(t *testing.T, p *testkit.TestPKI, id uuid.UUID) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: id.String()}}, key)
	require.NoError(t, err)
	csr := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
	cert, err := domain.SignFactoryCertificate(p.FactoryIssuing.Cert, p.FactoryIssuing.Key, csr, id, "ALV-"+id.String()[:8],
		time.Now(), domain.FactoryCertLifetime)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{cert.Raw, p.FactoryIssuing.Cert.Raw}, PrivateKey: key, Leaf: cert}
}

func (e *endpoint) clientTLS(certs ...tls.Certificate) *tls.Config {
	return &tls.Config{RootCAs: e.pki.ServerPool(), ServerName: "localhost", Certificates: certs, MinVersion: tls.VersionTLS12}
}

// reply — код и заголовки ответа (тело читается и закрывается в post).
type reply struct {
	StatusCode int
	Header     http.Header
}

// post — запрос операции с телом bootstrapBody и ключом идемпотентности;
// dial — своё установление соединения (PROXY).
func (e *endpoint) post(t *testing.T, cfg *tls.Config, path string, dial func(ctx context.Context) (net.Conn, error)) (reply, error) {
	t.Helper()
	return e.do(t, cfg, path, bootstrapBody, uuid.NewString(), dial)
}

// bootstrapBody — тело с непустым запросом на сертификат (содержимое
// проверяет порт выпуска, здесь он подменён).
var bootstrapBody = `{"csr":"` + base64.StdEncoding.EncodeToString([]byte("-----BEGIN CERTIFICATE REQUEST-----")) + `"}`

func (e *endpoint) do(t *testing.T, cfg *tls.Config, path, body, key string, dial func(ctx context.Context) (net.Conn, error)) (reply, error) {
	t.Helper()
	tr := &http.Transport{TLSClientConfig: cfg}
	if dial != nil {
		tr.DialTLSContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			raw, err := dial(ctx)
			if err != nil {
				return nil, err
			}
			c := tls.Client(raw, cfg)
			if err := c.HandshakeContext(ctx); err != nil {
				_ = raw.Close() //nolint:errcheck // соединение не установлено
				return nil, err
			}
			return c, nil
		}
	}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://"+e.addr+path, strings.NewReader(body))
	require.NoError(t, err)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := (&http.Client{Transport: tr, Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return reply{}, err
	}
	defer resp.Body.Close()               //nolint:errcheck // тело прочитано
	_, _ = io.Copy(io.Discard, resp.Body) //nolint:errcheck // тело не нужно
	return reply{StatusCode: resp.StatusCode, Header: resp.Header}, nil
}

const (
	bootstrap = httpin.BaseURL + "/devices/bootstrap"
	rotate    = httpin.BaseURL + "/devices/certificate/rotate"
)

// TC-NFR-SEC1-01 (точка входа): без сертификата клиента и с
// сертификатом чужого центра соединение не устанавливается — проверку
// выполняет TLS-стек, до прикладного кода запрос не доходит.
func TestEndpoint_TC_NFR_SEC1_01_CertificateRequired(t *testing.T) {
	e := start(t, "", "", nil)
	_, err := e.post(t, e.clientTLS(), bootstrap, nil)
	require.Error(t, err, "без сертификата клиента")

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{SerialNumber: big1(), Subject: pkix.Name{CommonName: uuid.NewString()},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	require.NoError(t, err)
	_, err = e.post(t, e.clientTLS(tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}), bootstrap, nil)
	require.Error(t, err, "самоподписанный сертификат")
	assert.Empty(t, e.limiter.taken(), "до прикладного кода запрос не дошёл")
}

// Первичный выпуск — только по заводскому сертификату, ротация — только
// по операционному; чужая иерархия — 401. Ротация до R1.1.6 отвечает 404
// (нереализованная операция).
func TestEndpoint_ChainPerOperation(t *testing.T) {
	e := start(t, "", "", nil)
	e.issueAny()
	id := uuid.New()
	factory := factoryCert(t, e.pki, id)
	operational := e.pki.DeviceCert(t, id.String())

	for _, c := range []struct {
		name string
		cert tls.Certificate
		path string
		want int
	}{
		{"bootstrap по заводскому", factory, bootstrap, http.StatusOK},
		{"bootstrap по операционному", operational, bootstrap, http.StatusUnauthorized},
		{"ротация по заводскому", factory, rotate, http.StatusUnauthorized},
		{"ротация по операционному", operational, rotate, http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			resp, err := e.post(t, e.clientTLS(c.cert), c.path, nil)
			require.NoError(t, err)
			assert.Equal(t, c.want, resp.StatusCode)
		})
	}
}

// Пределы первичного выпуска — по отпечатку заводского сертификата (его
// идентичность извлечена из проверенного сертификата) и по подсети
// адреса соединения; отказ — 429 с Retry-After.
func TestEndpoint_BootstrapRateLimit(t *testing.T) {
	e := start(t, "", "", nil)
	e.issueAny()
	factory := factoryCert(t, e.pki, uuid.New())
	_, err := e.post(t, e.clientTLS(factory), bootstrap, nil)
	require.NoError(t, err)
	sum := sha256.Sum256(factory.Leaf.Raw)
	assert.Equal(t, []string{"bootstrap:fingerprint:" + hex.EncodeToString(sum[:]), "bootstrap:network:127.0.0.0/24"},
		e.limiter.taken())

	e.limiter.deny = true
	resp, err := e.post(t, e.clientTLS(factory), bootstrap, nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
	assert.Equal(t, "1800", resp.Header.Get("Retry-After"))
}

// Заводской сертификат, не соответствующий профилю (CN — не device_id),
// не даёт идентичности — 401.
func TestEndpoint_FactoryProfileRequired(t *testing.T) {
	e := start(t, "", "", nil)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	cert, err := e.pki.FactoryIssuing.Issue(&x509.Certificate{Subject: pkix.Name{CommonName: "ALV-0001"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, key.Public())
	require.NoError(t, err)
	resp, err := e.post(t, e.clientTLS(tls.Certificate{Certificate: [][]byte{cert.Raw, e.pki.FactoryIssuing.Cert.Raw},
		PrivateKey: key}), bootstrap, nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

// proxyDial — соединение с заголовком PROXY v2 от имени источника src.
func proxyDial(addr string, src string) func(ctx context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		if err != nil {
			return nil, err
		}
		if src != "" {
			h := proxyproto.HeaderProxyFromAddrs(2, &net.TCPAddr{IP: net.ParseIP(src), Port: 40000}, c.RemoteAddr())
			if _, err := h.WriteTo(c); err != nil {
				_ = c.Close() //nolint:errcheck // соединение не используется
				return nil, err
			}
		}
		return c, nil
	}
}

// Протокол PROXY: от доверенной сети заголовок обязателен и задаёт адрес
// клиента (предел по подсети — по нему); от недоверенной заголовок
// запрещён, адрес — адрес соединения.
func TestEndpoint_ProxyProtocol(t *testing.T) {
	trusted, err := httpin.ProxyListener([]netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	require.NoError(t, err)
	e := start(t, "", "", trusted)
	e.issueAny()
	factory := factoryCert(t, e.pki, uuid.New())

	resp, err := e.post(t, e.clientTLS(factory), bootstrap, proxyDial(e.addr, "203.0.113.7"))
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, e.limiter.taken(), "bootstrap:network:203.0.113.0/24")

	_, err = e.post(t, e.clientTLS(factory), bootstrap, proxyDial(e.addr, ""))
	require.Error(t, err, "от доверенной сети без заголовка соединение отвергается")

	untrusted, err := httpin.ProxyListener([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})
	require.NoError(t, err)
	u := start(t, "", "", untrusted)
	u.issueAny()
	_, err = u.post(t, u.clientTLS(factory), bootstrap, proxyDial(u.addr, "203.0.113.7"))
	require.Error(t, err, "заголовок от недоверенной сети — отказ")
	resp, err = u.post(t, u.clientTLS(factory), bootstrap, proxyDial(u.addr, ""))
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, u.limiter.taken(), "bootstrap:network:127.0.0.0/24")

	_, err = httpin.ProxyListener(nil)
	require.ErrorIs(t, err, httpin.ErrNoTrustedProxies)
}

// Сертификат сервера перечитывается при изменении файлов: продление
// cert-manager без перезапуска процесса.
func TestEndpoint_ServerCertificateReload(t *testing.T) {
	p := testkit.PKI(t)
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	writeServerCert := func(cn string) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		cert, err := p.ServerCA.Issue(&x509.Certificate{Subject: pkix.Name{CommonName: cn}, DNSNames: []string{"localhost"},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}, key.Public())
		require.NoError(t, err)
		der, err := x509.MarshalPKCS8PrivateKey(key)
		require.NoError(t, err)
		chain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), p.ServerCA.PEM()...)
		require.NoError(t, os.WriteFile(certFile, chain, 0o600))
		require.NoError(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600))
	}
	writeServerCert("first")
	e := start(t, certFile, keyFile, nil)
	e.issueAny()
	serverCN := func() string {
		c, err := (&tls.Dialer{Config: e.clientTLS(factoryCert(t, p, uuid.New()))}).DialContext(t.Context(), "tcp", e.addr)
		require.NoError(t, err)
		defer c.Close() //nolint:errcheck // проверка
		tc, ok := c.(*tls.Conn)
		require.True(t, ok)
		return tc.ConnectionState().PeerCertificates[0].Subject.CommonName
	}
	assert.Equal(t, "first", serverCN())
	time.Sleep(10 * time.Millisecond) // время изменения файла — другое
	writeServerCert("renewed")
	assert.Equal(t, "renewed", serverCN())
}

func big1() *big.Int { return big.NewInt(1) }

// TC-FR13-02 (точка входа): идентичность устройства для выпуска — из
// заводского сертификата соединения (device_id, серийный номер,
// отпечаток), а не из тела; ответ — DeviceBootstrapResponse контракта.
func TestBootstrap_TC_FR13_02_IdentityFromCertificate(t *testing.T) {
	e := start(t, "", "", nil)
	id := uuid.New()
	factory := factoryCert(t, e.pki, id)
	e.port.EXPECT().IssueCertificate(mock.Anything, mock.MatchedBy(func(req port.IssueCertificateRequest) bool {
		return req.DeviceID == id && req.SerialNumber == factory.Leaf.Subject.SerialNumber &&
			req.FactoryCertFingerprintSHA256 == sha256.Sum256(factory.Leaf.Raw) &&
			string(req.CSR) == "-----BEGIN CERTIFICATE REQUEST-----"
	})).RunAndReturn(func(_ context.Context, req port.IssueCertificateRequest) (port.IssueCertificateResponse, error) {
		return issued(req), nil
	}).Once()

	body, status := e.json(t, factory, bootstrapBody, uuid.NewString())
	require.Equal(t, http.StatusOK, status, body)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &out))
	assert.Equal(t, id.String(), out["deviceId"])
	assert.Equal(t, "PEM", out["operationalCertificate"])
	assert.Equal(t, "devices/"+id.String()+"/telemetry", out["telemetryTopic"])
	assert.Equal(t, "devices/"+id.String()+"/commands/ack", out["commandAckTopic"])
	assert.InDelta(t, 30, out["heartbeatIntervalSec"], 0)
	assert.Equal(t, "mqtts://mqtt.example:8883", out["mqttEndpoint"])
}

// Разбор запроса: без Idempotency-Key и с неразбираемым телом — 400, без
// запроса на сертификат — 422; порт не вызывается.
func TestBootstrap_RequestValidation(t *testing.T) {
	e := start(t, "", "", nil)
	factory := factoryCert(t, e.pki, uuid.New())
	for name, c := range map[string]struct {
		body, key string
		want      int
	}{
		"без Idempotency-Key":       {bootstrapBody, "", http.StatusBadRequest},
		"Idempotency-Key не UUID":   {bootstrapBody, "key-1", http.StatusBadRequest},
		"тело не JSON":              {"csr", uuid.NewString(), http.StatusBadRequest},
		"csr не base64":             {`{"csr":"не base64"}`, uuid.NewString(), http.StatusBadRequest},
		"без запроса на сертификат": {`{}`, uuid.NewString(), http.StatusUnprocessableEntity},
	} {
		t.Run(name, func(t *testing.T) {
			_, status := e.json(t, factory, c.body, c.key)
			assert.Equal(t, c.want, status)
		})
	}
}

// Отказы порта выпуска передаются клиенту по виду apperr: 401, 403, 409,
// 422, 503 (ответы bootstrapDevice контракта).
func TestBootstrap_PortErrors(t *testing.T) {
	e := start(t, "", "", nil)
	factory := factoryCert(t, e.pki, uuid.New())
	for _, kind := range []apperr.Kind{apperr.Unauthenticated, apperr.Forbidden, apperr.Conflict, apperr.Invalid,
		apperr.Unavailable} {
		t.Run(kind.String(), func(t *testing.T) {
			e.port.EXPECT().IssueCertificate(mock.Anything, mock.Anything).
				Return(port.IssueCertificateResponse{}, apperr.New(kind, "отказ")).Once()
			_, status := e.json(t, factory, bootstrapBody, uuid.NewString())
			assert.Equal(t, kind.HTTPStatus(), status)
		})
	}
}

// json — запрос bootstrap с телом body и ключом key; тело и код ответа.
func (e *endpoint) json(t *testing.T, cert tls.Certificate, body, key string) (string, int) {
	t.Helper()
	return e.jsonAt(t, cert, bootstrap, body, key)
}

// jsonAt — запрос операции path с телом body и ключом key.
func (e *endpoint) jsonAt(t *testing.T, cert tls.Certificate, path, body, key string) (string, int) {
	t.Helper()
	cfg := e.clientTLS(cert)
	tr := &http.Transport{TLSClientConfig: cfg}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://"+e.addr+path, strings.NewReader(body))
	require.NoError(t, err)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := (&http.Client{Transport: tr, Timeout: 10 * time.Second}).Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // тело прочитано
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return string(b), resp.StatusCode
}
