package testkit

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
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// TestPKI — PKI устройств для тестов (R1.1.1): та же структура, что
// выпускает процедура deploy/pki/pki.sh, но порождённая в процессе теста,
// без step CLI и без офлайн-хранения.
//
//	Корень устройств ── промежуточный центр устройств (step-ca) ── операционные сертификаты
//	Корень серверов  ── центр серверов ── сертификаты точки входа и брокера
//	Заводской корень ── заводской промежуточный центр ── заводские сертификаты
//
// Три корня: брокер принимает любой сертификат с цепочкой до корня
// устройств — EMQX 5.8 не умеет ни частичной цепочки, ни проверки
// назначения ключа клиента (проверено, R1.1.4), — поэтому под корнем
// устройств только центр step-ca.
type TestPKI struct {
	// DeviceRoot — корень устройств: якорь доверия брокера (вместе с
	// DeviceIssuing) к операционным сертификатам.
	DeviceRoot *TestCA
	// DeviceIssuing — промежуточный центр устройств, ключ которого держит
	// step-ca (testkit.StepCA).
	DeviceIssuing *TestCA
	// ServerRoot — корень серверов: якорь доверия устройства (прошивки) к
	// точке входа и брокеру.
	ServerRoot *TestCA
	// ServerCA — центр сертификатов серверов: точки входа устройств и
	// брокера (в кластере — Issuer cert-manager).
	ServerCA *TestCA
	// FactoryRoot, FactoryIssuing — заводская иерархия: заводской
	// сертификат подписывает FactoryIssuing.
	FactoryRoot    *TestCA
	FactoryIssuing *TestCA
	// Dir — каталог с файлами в форматах процедуры pki.sh (PKIFile*):
	// контейнеры (step-ca, EMQX) монтируют их, приложение читает по путям
	// конфигурации.
	Dir string
	// ProvisionerKey — закрытый ключ JWK провизионера step-ca (JSON),
	// ProvisionerPub — его открытая часть (в ca.json).
	ProvisionerKey string
	ProvisionerPub string
	// CRLURL — точка распределения списка отзыва в сертификатах устройств
	// теста (crlDistributionPoints: TestPKI.DeviceCert и шаблон step-ca
	// теста): сервер на машине теста, которого брокер в контейнере
	// достигает по host.docker.internal (R1.1.5). По умолчанию он отдаёт
	// пустой список, подписанный промежуточным центром устройств; тест
	// подменяет обработчик (ServeCRL).
	CRLURL string

	crl *crlServer
}

// TestCA — удостоверяющий центр теста: сертификат и закрытый ключ.
type TestCA struct {
	Cert *x509.Certificate
	Key  crypto.Signer
}

// PEM — сертификат центра в PEM.
func (c *TestCA) PEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Cert.Raw})
}

// Имена файлов PKI теста — те же, что у deploy/pki/pki.sh.
const (
	PKIFileDeviceRoot        = "device-root.crt"
	PKIFileServerRoot        = "server-root.crt" // доверие устройства к серверам
	PKIFileDeviceIssuing     = "device-issuing.crt"
	PKIFileDeviceIssuingKey  = "device-issuing.key"
	PKIFileDeviceCA          = "device-ca.pem" // корень и промежуточный центр устройств: доверие брокера
	PKIFileFactoryCA         = "factory-ca.pem"
	PKIFileServerCert        = "server.crt" // сертификат localhost с цепочкой до центра серверов
	PKIFileServerKey         = "server.key"
	PKIFileProvisionerPublic = "provisioner.pub.json"
	PKIFileProvisionerKey    = "provisioner.key.json"
)

// ServerNames — имена в сертификате сервера теста: брокер и точка входа
// слушают на машине теста либо в контейнере с проброшенным портом.
var ServerNames = []string{"localhost", "host.docker.internal"}

var pkiOnce = sync.OnceValues(newTestPKI)

// PKI возвращает PKI теста, порождая её при первом обращении (одна на
// процесс: её же монтируют общие контейнеры пакета).
func PKI(t testing.TB) *TestPKI {
	t.Helper()
	p, err := pkiOnce()
	if err != nil {
		t.Fatalf("testkit: PKI: %v", err)
	}
	return p
}

func newTestPKI() (*TestPKI, error) {
	now := time.Now().Add(-time.Hour)
	p := &TestPKI{}
	var err error
	if p.DeviceRoot, err = newCA("Alveola Test Device Root CA", nil, elliptic.P384(), now, 10*365*24*time.Hour, 1); err != nil {
		return nil, err
	}
	if p.DeviceIssuing, err = newCA("Alveola Test Device Issuing CA", p.DeviceRoot, elliptic.P256(), now, 365*24*time.Hour, 0); err != nil {
		return nil, err
	}
	if p.ServerRoot, err = newCA("Alveola Test Server Root CA", nil, elliptic.P384(), now, 20*365*24*time.Hour, 1); err != nil {
		return nil, err
	}
	if p.ServerCA, err = newCA("Alveola Test Server CA", p.ServerRoot, elliptic.P256(), now, 365*24*time.Hour, 0); err != nil {
		return nil, err
	}
	if p.FactoryRoot, err = newCA("Alveola Test Factory Root CA", nil, elliptic.P384(), now, 20*365*24*time.Hour, 1); err != nil {
		return nil, err
	}
	if p.FactoryIssuing, err = newCA("Alveola Test Factory Issuing CA", p.FactoryRoot, elliptic.P256(), now, 11*365*24*time.Hour, 0); err != nil {
		return nil, err
	}
	if err := p.provisioner(); err != nil {
		return nil, err
	}
	if err := p.startCRL(); err != nil {
		return nil, err
	}
	if err := p.writeFiles(); err != nil {
		return nil, err
	}
	return p, nil
}

// newCA выпускает центр: самоподписанный (parent == nil) либо
// промежуточный с ограничением длины пути maxPath.
func newCA(cn string, parent *TestCA, curve elliptic.Curve, from time.Time, ttl time.Duration, maxPath int) (*TestCA, error) {
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: cn, Organization: []string{"Alveola"}},
		NotBefore:             from,
		NotAfter:              from.Add(ttl),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            maxPath,
		MaxPathLenZero:        maxPath == 0,
	}
	issuer, signer := tmpl, crypto.Signer(key)
	if parent != nil {
		issuer, signer = parent.Cert, parent.Key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, issuer, key.Public(), signer)
	if err != nil {
		return nil, fmt.Errorf("центр %q: %w", cn, err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &TestCA{Cert: cert, Key: key}, nil
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(err) // источник случайности ОС недоступен — дальше тестировать нечем
	}
	return n
}

// Issue выпускает сертификат конечного субъекта центром c: шаблон
// задаёт вызывающий (имя, назначение, срок), серийный номер и издателя —
// Issue.
func (c *TestCA) Issue(tmpl *x509.Certificate, pub crypto.PublicKey) (*x509.Certificate, error) {
	tmpl.SerialNumber = serial()
	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.Cert, pub, c.Key)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

// DeviceCert — операционный сертификат устройства deviceID, выпущенный
// напрямую промежуточным центром устройств по профилю шаблона step-ca
// (deploy/step-ca/device.tpl: CN = device_id, назначение clientAuth, точка
// распределения списка отзыва CRLURL), с ключом ECDSA P-256. Для тестов брокера, которым выпуск через step-ca
// не нужен.
func (p *TestPKI) DeviceCert(t testing.TB, deviceID string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("testkit: ключ устройства: %v", err)
	}
	now := time.Now().Add(-time.Minute)
	cert, err := p.DeviceIssuing.Issue(&x509.Certificate{
		Subject:     pkix.Name{CommonName: deviceID},
		NotBefore:   now,
		NotAfter:    now.Add(24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		// Брокер проверяет сертификат по списку отзыва (R1.1.5) и без
		// точки распределения отклоняет его.
		CRLDistributionPoints: []string{p.CRLURL},
	}, key.Public())
	if err != nil {
		t.Fatalf("testkit: сертификат устройства: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{cert.Raw, p.DeviceIssuing.Cert.Raw}, PrivateKey: key, Leaf: cert}
}

// ServerPool — доверие устройства к серверам платформы: корень серверов
// (сертификаты точки входа и брокера выпускает центр серверов под ним).
func (p *TestPKI) ServerPool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(p.ServerRoot.Cert)
	return pool
}

// DevicePool — доверие к операционным сертификатам: корень устройств.
func (p *TestPKI) DevicePool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(p.DeviceRoot.Cert)
	return pool
}

// File — путь к файлу PKI теста name (PKIFile*).
func (p *TestPKI) File(name string) string { return filepath.Join(p.Dir, name) }

// provisioner порождает ключ JWK провизионера step-ca (ECDSA P-256, ES256):
// закрытую часть получает приложение, открытую — ca.json.
func (p *TestPKI) provisioner() error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	jwk := jose.JSONWebKey{Key: key, Algorithm: string(jose.ES256), Use: "sig"}
	thumb, err := jwk.Thumbprint(crypto.SHA256)
	if err != nil {
		return err
	}
	jwk.KeyID = base64.RawURLEncoding.EncodeToString(thumb)
	priv, err := json.Marshal(jwk)
	if err != nil {
		return err
	}
	pub, err := json.Marshal(jwk.Public())
	if err != nil {
		return err
	}
	p.ProvisionerKey, p.ProvisionerPub = string(priv), string(pub)
	return nil
}

// writeFiles кладёт материал во временный каталог процесса. Права на
// чтение всем: файлы монтируются в контейнеры, где процесс работает не от
// пользователя теста (step-ca — uid 1000, EMQX — uid 1000).
func (p *TestPKI) writeFiles() error {
	dir, err := os.MkdirTemp("", "alveola-pki-")
	if err != nil {
		return err
	}
	p.Dir = dir
	registerStop(func(context.Context) error { return os.RemoveAll(dir) })
	issuingKey, err := x509.MarshalPKCS8PrivateKey(p.DeviceIssuing.Key)
	if err != nil {
		return err
	}
	server, serverKey, err := p.serverCert()
	if err != nil {
		return err
	}
	files := map[string][]byte{
		PKIFileDeviceRoot:        p.DeviceRoot.PEM(),
		PKIFileServerRoot:        p.ServerRoot.PEM(),
		PKIFileDeviceIssuing:     p.DeviceIssuing.PEM(),
		PKIFileDeviceIssuingKey:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: issuingKey}),
		PKIFileDeviceCA:          append(p.DeviceIssuing.PEM(), p.DeviceRoot.PEM()...),
		PKIFileFactoryCA:         append(p.FactoryIssuing.PEM(), p.FactoryRoot.PEM()...),
		PKIFileServerCert:        server,
		PKIFileServerKey:         serverKey,
		PKIFileProvisionerPublic: []byte(p.ProvisionerPub),
		PKIFileProvisionerKey:    []byte(p.ProvisionerKey),
	}
	for name, b := range files {
		// #nosec G306 -- материал тестовой PKI: файлы монтируются в контейнеры с другим uid.
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil { //nolint:gosec // см. выше
			return err
		}
	}
	return nil
}

// serverCert — сертификат сервера localhost (точка входа устройств,
// брокер) с цепочкой до центра серверов и его ключ.
func (p *TestPKI) serverCert() (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().Add(-time.Hour)
	cert, err := p.ServerCA.Issue(&x509.Certificate{
		Subject:     pkix.Name{CommonName: ServerNames[0]},
		DNSNames:    ServerNames,
		NotBefore:   now,
		NotAfter:    now.Add(30 * 24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, key.Public())
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	chain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), p.ServerCA.PEM()...)
	return chain, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// ServerTLS — сертификат сервера localhost для tls.Config теста.
func (p *TestPKI) ServerTLS(t testing.TB) tls.Certificate {
	t.Helper()
	c, err := tls.LoadX509KeyPair(p.File(PKIFileServerCert), p.File(PKIFileServerKey))
	if err != nil {
		t.Fatalf("testkit: сертификат сервера: %v", err)
	}
	return c
}

// crlServer — HTTP-сервер списка отзыва на машине теста: один на процесс
// (его адрес записан в сертификаты), обработчик подменяется.
type crlServer struct {
	mu sync.Mutex
	h  http.Handler
}

func (c *crlServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	h := c.h
	c.mu.Unlock()
	h.ServeHTTP(w, r)
}

// startCRL поднимает сервер списка отзыва на всех интерфейсах: брокер
// приходит из сети Docker (через host-gateway), а не с петлевого адреса.
func (p *TestPKI) startCRL() error {
	p.crl = &crlServer{h: p.CRLHandler()}
	// #nosec G102 -- тестовый сервер: брокер в контейнере достигает машину теста через шлюз сети Docker.
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "0.0.0.0:0") //nolint:gosec // см. комментарий выше
	if err != nil {
		return fmt.Errorf("сервер списка отзыва: %w", err)
	}
	srv := &http.Server{Handler: p.crl, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Printf("testkit: сервер списка отзыва остановлен: %v\n", err) //nolint:forbidigo // журнал тестового процесса
		}
	}()
	registerStop(srv.Shutdown)
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		return errors.New("сервер списка отзыва: адрес слушателя не TCP")
	}
	p.CRLURL = "http://host.docker.internal:" + strconv.Itoa(addr.Port) + "/crl"
	return nil
}

// ServeCRL направляет запросы брокера за списком отзыва обработчику h до
// конца теста: например, обратному прокси на точку публикации приложения
// (/pki/device.crl, R1.1.5) либо CRLHandler с отозванными сертификатами.
// Сервер один на процесс, поэтому тесты, вызывающие ServeCRL, не должны
// выполняться параллельно с другими такими же.
func (p *TestPKI) ServeCRL(t testing.TB, h http.Handler) {
	t.Helper()
	p.crl.mu.Lock()
	prev := p.crl.h
	p.crl.h = h
	p.crl.mu.Unlock()
	t.Cleanup(func() {
		p.crl.mu.Lock()
		p.crl.h = prev
		p.crl.mu.Unlock()
	})
}

// CRLHandler — обработчик, отдающий список отзыва промежуточного центра
// устройств с отозванными серийными номерами revoked (пусто — пустой
// список). Список подписывается при каждом запросе с новым номером: так
// же step-ca перевыпускает список при отзыве.
func (p *TestPKI) CRLHandler(revoked ...*big.Int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		now := time.Now()
		entries := make([]x509.RevocationListEntry, 0, len(revoked))
		for _, s := range revoked {
			entries = append(entries, x509.RevocationListEntry{SerialNumber: s, RevocationTime: now.Add(-time.Minute)})
		}
		der, err := x509.CreateRevocationList(rand.Reader, &x509.RevocationList{
			Number:                    big.NewInt(now.UnixNano()),
			ThisUpdate:                now.Add(-time.Minute),
			NextUpdate:                now.Add(24 * time.Hour),
			RevokedCertificateEntries: entries,
		}, p.DeviceIssuing.Cert, p.DeviceIssuing.Key)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/pkix-crl")
		_, _ = w.Write(der) //nolint:errcheck // ответ брокеру
	})
}
