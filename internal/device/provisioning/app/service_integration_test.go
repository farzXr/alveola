//go:build integration

package app_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/adapter/crl"
	provisioningrepo "alveola/internal/device/provisioning/adapter/repo"
	"alveola/internal/device/provisioning/adapter/stepca"
	"alveola/internal/device/provisioning/app"
	"alveola/internal/device/provisioning/app/pki"
	"alveola/internal/device/provisioning/domain"
	"alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

type env struct {
	svc   *app.Service
	admin *pgx.Conn
	ca    testkit.StepCAServer
	// Отзыв (R1.1.5): точка публикации списка — настоящая (step-ca
	// теста), брокер — запись вызовов (fakeBroker).
	crl     *crl.Publisher
	broker  *fakeBroker
	revoker *pki.Revoker
	rotator *pki.Rotator
	clock   *testClock
}

func newEnv(t *testing.T) *env {
	t.Helper()
	return newEnvWithCA(t, "")
}

// newEnvWithCA — выпуск с настоящим step-ca теста; caURL — другой адрес
// центра (недоступный центр).
func newEnvWithCA(t *testing.T, caURL string) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close(context.Background()) }) //nolint:errcheck // тест
	ca := testkit.StepCA(t)
	root, err := os.ReadFile(ca.RootFile)
	require.NoError(t, err)
	url := ca.URL
	if caURL != "" {
		url = caURL
	}
	client, err := stepca.New(stepca.Config{URL: url, RootPEM: root, Provisioner: ca.Provisioner, Key: ca.ProvisionerKey,
		Timeout: 3 * time.Second})
	require.NoError(t, err)
	// Срок первичного выпуска — 10 суток: сертификат сразу в окне ротации
	// (R1.1.6), и часы центра и приложения совпадают.
	issuer := pki.NewIssuer(pool, provisioningrepo.Certificates{}, stepca.NewAuthority(client), 240*time.Hour, clock.System{}, nil)
	publisher, err := crl.NewPublisher(pool, client, provisioningrepo.CRLs{}, clock.System{}, 0, nil, nil)
	require.NoError(t, err)
	broker := &fakeBroker{}
	revoker := pki.NewRevoker(pool, provisioningrepo.Certificates{}, stepca.NewAuthority(client), publisher, broker,
		pki.MinBanTTL, clock.System{}, nil)
	// Ротация (R1.1.6): часы теста — чтобы двигать время к окну ротации и
	// концу окна перекрытия.
	clk := &testClock{now: time.Now()}
	rotator := pki.NewRotator(pool, provisioningrepo.Certificates{}, stepca.NewAuthority(client), publisher, revoker,
		24*time.Hour, 0, clk, nil)
	return &env{svc: app.New(issuer, revoker, rotator, "mqtts://mqtt.example:8883", clk), admin: admin, ca: ca,
		crl: publisher, broker: broker, revoker: revoker, rotator: rotator, clock: clk}
}

// device заносит устройство в реестр в обход модуля: непривязанное
// (PROVISIONED), привязанное к новой организации (BOUND) или
// заблокированное (BLOCKED).
func (e *env) device(t *testing.T, status string) (uuid.UUID, string) {
	t.Helper()
	id := uuid.New()
	serial := "ALV-T-" + id.String()[:13]
	switch status {
	case "BOUND":
		_, err := e.admin.Exec(t.Context(), `
			INSERT INTO devices.devices (device_id, tenant_id, serial_number, status, tenant_status, retention_days, bound_at)
			VALUES ($1, $2, $3, 'BOUND', 'TRIAL', 30, now())`, id, uuid.New(), serial)
		require.NoError(t, err)
	default:
		_, err := e.admin.Exec(t.Context(), `
			INSERT INTO devices.devices (device_id, serial_number, status) VALUES ($1, $2, $3)`, id, serial, status)
		require.NoError(t, err)
	}
	return id, serial
}

func csrFor(t *testing.T, key crypto.Signer, cn string) []byte {
	t.Helper()
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: cn}}, key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

func ecKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	return k
}

func factoryFP() [32]byte {
	var fp [32]byte
	_, _ = rand.Read(fp[:]) //nolint:errcheck // источник случайности ОС
	return fp
}

func (e *env) issue(t *testing.T, id uuid.UUID, serial string, csr []byte, fp [32]byte) (port.IssueCertificateResponse, error) {
	t.Helper()
	return e.svc.IssueCertificate(t.Context(), port.IssueCertificateRequest{
		CSR: csr, DeviceID: id, SerialNumber: serial, FactoryCertFingerprintSHA256: fp,
	})
}

func parseChain(t *testing.T, pemChain string) []*x509.Certificate {
	t.Helper()
	raw := []byte(pemChain)
	var out []*x509.Certificate
	for {
		var b *pem.Block
		b, raw = pem.Decode(raw)
		if b == nil {
			break
		}
		c, err := x509.ParseCertificate(b.Bytes)
		require.NoError(t, err)
		out = append(out, c)
	}
	require.NotEmpty(t, out)
	return out
}

type row struct {
	status, reason, fingerprint, keyHash string
}

func (e *env) rows(t *testing.T, id uuid.UUID) map[string]row {
	t.Helper()
	rs, err := e.admin.Query(t.Context(), `
		SELECT serial_hex, status, coalesce(revocation_reason, ''), fingerprint_sha256, public_key_sha256
		FROM devices.device_certificates WHERE device_id = $1`, id)
	require.NoError(t, err)
	defer rs.Close()
	out := map[string]row{}
	for rs.Next() {
		var serial string
		var r row
		require.NoError(t, rs.Scan(&serial, &r.status, &r.reason, &r.fingerprint, &r.keyHash))
		out[serial] = r
	}
	require.NoError(t, rs.Err())
	return out
}

// US-301 (первая часть), FR-13: устройство при первом включении получает
// операционный сертификат на свой ключ (RSA-3072, порождённый на
// устройстве для этого выпуска — R1.0.3): CN —
// device_id, назначение clientAuth, срок ≤ 90 суток, цепочка до корня
// устройств; сертификат записан в реестр с отпечатком заводского
// сертификата и хешем ключа.
func TestIssue_US301_FirstBootstrap(t *testing.T) {
	e := newEnv(t)
	id, serial := e.device(t, "PROVISIONED")
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	require.NoError(t, err)
	fp := factoryFP()

	res, err := e.issue(t, id, serial, csrFor(t, key, id.String()), fp)
	require.NoError(t, err)
	chain := parseChain(t, res.OperationalCertificatePEM)
	require.Len(t, chain, 2, "сертификат и промежуточный центр")
	cert := chain[0]
	assert.Equal(t, id.String(), cert.Subject.CommonName)
	assert.Equal(t, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, cert.ExtKeyUsage)
	assert.True(t, key.PublicKey.Equal(cert.PublicKey), "сертификат выпущен на ключ устройства")
	assert.LessOrEqual(t, time.Until(cert.NotAfter), domain.MaxCertificateTTL)
	assert.WithinDuration(t, cert.NotAfter, res.ExpiresAt, time.Second)
	roots := x509.NewCertPool()
	roots.AddCert(e.ca.PKI.DeviceRoot.Cert)
	inter := x509.NewCertPool()
	inter.AddCert(chain[1])
	_, err = cert.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	require.NoError(t, err)

	assert.Equal(t, id, res.DeviceID)
	assert.Equal(t, "devices/"+id.String()+"/telemetry", res.TelemetryTopic)
	assert.Equal(t, "devices/"+id.String()+"/heartbeat", res.HeartbeatTopic)
	assert.Equal(t, "devices/"+id.String()+"/commands", res.CommandTopic)
	assert.Equal(t, "devices/"+id.String()+"/commands/ack", res.CommandAckTopic)
	assert.Equal(t, int32(30), res.HeartbeatIntervalSec)
	assert.Equal(t, "mqtts://mqtt.example:8883", res.MQTTEndpoint)
	assert.Equal(t, pki.SerialHex(cert.SerialNumber), res.CertificateSerialHex)

	keySum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	assert.Equal(t, map[string]row{res.CertificateSerialHex: {
		status: "ISSUED", fingerprint: hex.EncodeToString(fp[:]), keyHash: hex.EncodeToString(keySum[:]),
	}}, e.rows(t, id))
}

// Идемпотентность: повтор с тем же ключом (ответ потерян) возвращает тот
// же сертификат, а не выпускает второй — и для привязанного устройства.
func TestIssue_RepeatWithSameKeyReturnsSameCertificate(t *testing.T) {
	e := newEnv(t)
	for _, status := range []string{"PROVISIONED", "BOUND"} {
		t.Run(status, func(t *testing.T) {
			id, serial := e.device(t, status)
			csr := csrFor(t, ecKey(t), id.String())
			fp := factoryFP()
			first, err := e.issue(t, id, serial, csr, fp)
			require.NoError(t, err)
			again, err := e.issue(t, id, serial, csr, fp)
			require.NoError(t, err)
			assert.Equal(t, first.CertificateSerialHex, again.CertificateSerialHex)
			assert.Equal(t, first.OperationalCertificatePEM, again.OperationalCertificatePEM)
			assert.Len(t, e.rows(t, id), 1)
		})
	}
}

// Повторный выпуск непривязанного устройства на новый ключ: новый
// сертификат, прежний отозван с причиной SUPERSEDED — в реестре и в
// списке отзыва центра (10f/01: успешный bootstrap отзывает все прежние).
func TestIssue_RebootstrapUnboundSupersedesPrevious(t *testing.T) {
	e := newEnv(t)
	id, serial := e.device(t, "PROVISIONED")
	fp := factoryFP()
	first, err := e.issue(t, id, serial, csrFor(t, ecKey(t), id.String()), fp)
	require.NoError(t, err)
	second, err := e.issue(t, id, serial, csrFor(t, ecKey(t), id.String()), fp)
	require.NoError(t, err)
	require.NotEqual(t, first.CertificateSerialHex, second.CertificateSerialHex)

	rows := e.rows(t, id)
	assert.Equal(t, "REVOKED", rows[first.CertificateSerialHex].status)
	assert.Equal(t, "SUPERSEDED", rows[first.CertificateSerialHex].reason)
	assert.Equal(t, "ISSUED", rows[second.CertificateSerialHex].status)

	serialNum, ok := new(big.Int).SetString(first.CertificateSerialHex, 16)
	require.True(t, ok)
	assert.True(t, inCRL(t, e.ca, serialNum), "прежний — в списке отзыва центра")
}

// TC-FR13-03: повторный выпуск для привязанного устройства на новый ключ —
// отказ 409 (сброс через поддержку); первый выпуск привязанного (привязан
// по коду до первого включения) — разрешён.
func TestIssue_TC_FR13_03_RebootstrapBoundRejected(t *testing.T) {
	e := newEnv(t)
	id, serial := e.device(t, "BOUND")
	_, err := e.issue(t, id, serial, csrFor(t, ecKey(t), id.String()), factoryFP())
	require.NoError(t, err, "первый выпуск привязанного устройства")
	_, err = e.issue(t, id, serial, csrFor(t, ecKey(t), id.String()), factoryFP())
	assert.True(t, apperr.Is(err, apperr.Conflict), "%v", err)
	assert.NotEmpty(t, apperr.DetailOf(err))
	assert.Len(t, e.rows(t, id), 1)
}

// TC-FR13-03: заводской сертификат, по которому выпущен сертификат,
// отозванный как COMPROMISED, в перечне запрещённых — отказ 403 (T-18c);
// заблокированное устройство — тоже 403.
func TestIssue_TC_FR13_03_DeniedAndBlocked(t *testing.T) {
	e := newEnv(t)
	victim, vSerial := e.device(t, "PROVISIONED")
	fp := factoryFP()
	res, err := e.issue(t, victim, vSerial, csrFor(t, ecKey(t), victim.String()), fp)
	require.NoError(t, err)
	_, err = e.admin.Exec(t.Context(), `
		UPDATE devices.device_certificates SET status = 'REVOKED', revocation_reason = 'COMPROMISED', revoked_at = now()
		WHERE serial_hex = $1`, res.CertificateSerialHex)
	require.NoError(t, err)
	_, err = e.issue(t, victim, vSerial, csrFor(t, ecKey(t), victim.String()), fp)
	assert.True(t, apperr.Is(err, apperr.Forbidden), "запрещённый заводской: %v", err)

	blocked, bSerial := e.device(t, "BLOCKED")
	_, err = e.issue(t, blocked, bSerial, csrFor(t, ecKey(t), blocked.String()), factoryFP())
	assert.True(t, apperr.Is(err, apperr.Forbidden), "заблокированное: %v", err)
}

// TC-FR13-01 и TC-FR13-02: запрос с неверной подписью и запрос на чужой
// device_id — 422 по полю /csr; устройство, которого нет в реестре, и
// несовпадение серийного номера заводского сертификата с реестром — 401.
func TestIssue_TC_FR13_01_02_Rejections(t *testing.T) {
	e := newEnv(t)
	id, serial := e.device(t, "PROVISIONED")

	bad := csrFor(t, ecKey(t), id.String())
	block, _ := pem.Decode(bad)
	block.Bytes[len(block.Bytes)-3] ^= 0xFF
	_, err := e.issue(t, id, serial, pem.EncodeToMemory(block), factoryFP())
	require.True(t, apperr.Is(err, apperr.Invalid), "%v", err)
	assert.Equal(t, "/csr", apperr.ViolationsOf(err)[0].Pointer)
	assert.Equal(t, domain.CSRBadSignature, apperr.ViolationsOf(err)[0].Code)

	_, err = e.issue(t, id, serial, csrFor(t, ecKey(t), uuid.NewString()), factoryFP())
	require.True(t, apperr.Is(err, apperr.Invalid), "%v", err)
	assert.Equal(t, domain.CSRWrongSubject, apperr.ViolationsOf(err)[0].Code)

	unknown := uuid.New()
	_, err = e.issue(t, unknown, "ALV-NONE", csrFor(t, ecKey(t), unknown.String()), factoryFP())
	assert.True(t, apperr.Is(err, apperr.Unauthenticated), "%v", err)
	_, err = e.issue(t, id, "ALV-OTHER", csrFor(t, ecKey(t), id.String()), factoryFP())
	assert.True(t, apperr.Is(err, apperr.Unauthenticated), "%v", err)
	assert.Empty(t, e.rows(t, id))
}

// Одновременные запросы привязанного устройства на разные ключи: выпущен
// ровно один сертификат, второй запрос — 409 (блокировка выпуска).
func TestIssue_ConcurrentBootstrapIssuesOnce(t *testing.T) {
	e := newEnv(t)
	id, serial := e.device(t, "BOUND")
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		csr := csrFor(t, ecKey(t), id.String())
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = e.issue(t, id, serial, csr, factoryFP())
		}()
	}
	wg.Wait()
	var ok, conflict int
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case apperr.Is(err, apperr.Conflict):
			conflict++
		default:
			t.Errorf("неожиданный отказ: %v", err)
		}
	}
	assert.Equal(t, 1, ok)
	assert.Equal(t, 1, conflict)
	assert.Len(t, e.rows(t, id), 1)
}

// Недоступный удостоверяющий центр — 503 (повторяемо), реестр не меняется.
func TestIssue_CAUnavailable(t *testing.T) {
	e := newEnvWithCA(t, "https://localhost:1")
	id, serial := e.device(t, "PROVISIONED")
	_, err := e.issue(t, id, serial, csrFor(t, ecKey(t), id.String()), factoryFP())
	assert.True(t, apperr.Is(err, apperr.Unavailable), "%v", err)
	assert.Empty(t, e.rows(t, id))
}

func inCRL(t *testing.T, s testkit.StepCAServer, serial *big.Int) bool {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(s.PKI.DeviceRoot.Cert)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConfig(roots)}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.URL+"/1.0/crl", nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // тест
	der, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	crl, err := x509.ParseRevocationList(der)
	require.NoError(t, err)
	for _, e := range crl.RevokedCertificateEntries {
		if e.SerialNumber.Cmp(serial) == 0 {
			return e.ReasonCode == domain.ReasonSuperseded.CRLReasonCode()
		}
	}
	return false
}
