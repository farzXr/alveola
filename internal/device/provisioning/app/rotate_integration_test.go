//go:build integration

package app_test

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/app/pki"
	"alveola/internal/device/provisioning/domain"
	"alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
)

// testClock — часы ротации: тест сдвигает их назад (сертификат «ещё не в
// окне») и вперёд (конец окна перекрытия); центр выпускает сертификаты по
// настоящему времени.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now.UTC()
}

func (c *testClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// bootstrapped — устройство с сертификатом первичного выпуска (10 суток —
// в окне ротации, newEnvWithCA).
func bootstrapped(t *testing.T, e *env) (uuid.UUID, port.IssueCertificateResponse, crypto.Signer) {
	t.Helper()
	id, serial := e.device(t, "BOUND")
	key := ecKey(t)
	res, err := e.issue(t, id, serial, csrFor(t, key, id.String()), factoryFP())
	require.NoError(t, err)
	return id, res, key
}

func (e *env) rotate(t *testing.T, id uuid.UUID, currentSerial string, key crypto.Signer) (port.RotateCertificateResponse, error) {
	t.Helper()
	return e.svc.RotateCertificate(t.Context(), port.RotateCertificateRequest{
		CSR: csrFor(t, key, id.String()), CurrentCertificateSerialHex: currentSerial, DeviceID: id})
}

func (e *env) md5Of(t *testing.T, serial string) string {
	t.Helper()
	var sum string
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT coalesce(certificate_md5, '') FROM devices.device_certificates WHERE serial_hex = $1`, serial).Scan(&sum))
	require.NotEmpty(t, sum, "MD5 записан при выпуске (R1.1.6)")
	return sum
}

// US-304, TC-FR17c-01, TC-FR17c-02: в окне 14 суток ротация выпускает
// сертификат на новый ключ (RSA-3072, как прошивка); прежний —
// PENDING_SUPERSEDE с концом окна перекрытия и продолжает действовать
// (ни запрета, ни разрыва сессии, ни события смены привязки); повтор тем
// же ключом — тот же сертификат.
func TestRotate_US304_InWindow(t *testing.T) {
	e := newEnv(t)
	id, first, _ := bootstrapped(t, e)
	start := time.Now()
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	require.NoError(t, err)

	res, err := e.rotate(t, id, first.CertificateSerialHex, key)
	require.NoError(t, err)
	assert.NotEqual(t, first.CertificateSerialHex, res.Certificate.CertificateSerialHex)
	assert.Equal(t, first.CertificateSerialHex, res.SupersededCertificateSerialHex)
	assert.Equal(t, "PENDING_SUPERSEDE", res.SupersededState)
	assert.WithinDuration(t, start.Add(72*time.Hour), res.SupersedeDeadline, time.Minute, "окно перекрытия — 72 ч")
	cert := parseChain(t, res.Certificate.OperationalCertificatePEM)[0]
	assert.True(t, key.PublicKey.Equal(cert.PublicKey), "выпущен на новый ключ устройства")
	assert.Equal(t, id.String(), cert.Subject.CommonName)

	rows := e.rows(t, id)
	assert.Equal(t, "PENDING_SUPERSEDE", rows[first.CertificateSerialHex].status, "прежний действует до подтверждения")
	assert.Equal(t, "ISSUED", rows[res.Certificate.CertificateSerialHex].status)

	again, err := e.rotate(t, id, first.CertificateSerialHex, key)
	require.NoError(t, err, "TC-FR17c-01: повтор после потери ответа — не отказ")
	assert.Equal(t, res.Certificate.CertificateSerialHex, again.Certificate.CertificateSerialHex)
	assert.Equal(t, res.Certificate.OperationalCertificatePEM, again.Certificate.OperationalCertificatePEM)
	assert.Len(t, e.rows(t, id), 2)

	bans, kicks := e.broker.state()
	assert.Empty(t, bans, "TC-FR17c-02: без запрета")
	assert.Empty(t, kicks, "TC-FR17c-02: без разрыва сессии")
	var events int
	require.NoError(t, e.admin.QueryRow(t.Context(), `SELECT count(*) FROM devices.outbox WHERE payload->>'device_id' = $1`, id.String()).Scan(&events))
	assert.Zero(t, events, "TC-FR17c-02: ротация не публикует смену привязки")
}

// Раньше окна — 409; на тот же ключ — 422 key-reused; по отозванному
// сертификату — 401 (FR-17b: точка входа проверяет статус отзыва).
func TestRotate_Rejections(t *testing.T) {
	e := newEnv(t)
	id, first, firstKey := bootstrapped(t, e)

	// За 80 суток до «сейчас» сертификату на 10 суток оставалось 90.
	e.clock.set(time.Now().Add(-80 * 24 * time.Hour))
	_, err := e.rotate(t, id, first.CertificateSerialHex, ecKey(t))
	assert.True(t, apperr.Is(err, apperr.Conflict), "раньше окна: %v", err)
	assert.NotEmpty(t, apperr.DetailOf(err))

	e.clock.set(time.Now())
	_, err = e.rotate(t, id, first.CertificateSerialHex, firstKey)
	require.True(t, apperr.Is(err, apperr.Invalid), "тот же ключ: %v", err)
	assert.Equal(t, domain.CSRKeyReused, apperr.ViolationsOf(err)[0].Code)
	assert.Equal(t, "/csr", apperr.ViolationsOf(err)[0].Pointer)

	_, err = e.rotate(t, id, "abcdef", ecKey(t))
	assert.True(t, apperr.Is(err, apperr.Unauthenticated), "чужой серийный номер: %v", err)

	_, err = e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{DeviceID: id, Reason: "UNBOUND"})
	require.NoError(t, err)
	_, err = e.rotate(t, id, first.CertificateSerialHex, ecKey(t))
	assert.True(t, apperr.Is(err, apperr.Unauthenticated), "отозванный: %v", err)
	assert.Len(t, e.rows(t, id), 1)
}

// Повторная ротация с ДРУГИМ ключом (10f/03, idempotencyRule, оговорка):
// прежняя замена отзывается сразу (SUPERSEDED, в списке отзыва), прежний
// сертификат ожидает новой замены.
func TestRotate_OtherKeyRevokesPreviousReplacement(t *testing.T) {
	e := newEnv(t)
	id, first, _ := bootstrapped(t, e)
	b, err := e.rotate(t, id, first.CertificateSerialHex, ecKey(t))
	require.NoError(t, err)
	c, err := e.rotate(t, id, first.CertificateSerialHex, ecKey(t))
	require.NoError(t, err)
	require.NotEqual(t, b.Certificate.CertificateSerialHex, c.Certificate.CertificateSerialHex)

	rows := e.rows(t, id)
	assert.Equal(t, "REVOKED", rows[b.Certificate.CertificateSerialHex].status)
	assert.Equal(t, "SUPERSEDED", rows[b.Certificate.CertificateSerialHex].reason)
	assert.Equal(t, "PENDING_SUPERSEDE", rows[first.CertificateSerialHex].status)
	assert.Equal(t, "ISSUED", rows[c.Certificate.CertificateSerialHex].status)
	require.NotNil(t, e.crl.Current())
	assert.True(t, e.crl.Current().Contains(serialOf(t, b.Certificate.CertificateSerialHex)))
}

// 10f/00: Issued → Active по первой публикации через брокер (hook); то же
// подтверждение завершает окно перекрытия прежнего, и задание (шаг 5)
// отзывает его с причиной SUPERSEDED — без запрета и разрыва; hook затем
// отклоняет прежний сертификат.
func TestRotate_ConfirmThenSupersede(t *testing.T) {
	e := newEnv(t)
	id, first, _ := bootstrapped(t, e)
	oldMD5 := e.md5Of(t, first.CertificateSerialHex)

	in, err := e.svc.CertificateInUse(t.Context(), port.CertificateInUseRequest{DeviceID: id, CertificateMD5: oldMD5})
	require.NoError(t, err)
	assert.Equal(t, port.CertificateInUseResponse{Known: true, Allowed: true, State: "ACTIVE"}, in, "первая публикация — ACTIVE")

	res, err := e.rotate(t, id, first.CertificateSerialHex, ecKey(t))
	require.NoError(t, err)
	revoked, _, err := e.rotator.SupersedeDue(t.Context())
	require.NoError(t, err)
	assert.Zero(t, revoked, "до подтверждения и до конца окна прежний не отзывается")

	newMD5 := e.md5Of(t, res.Certificate.CertificateSerialHex)
	in, err = e.svc.CertificateInUse(t.Context(), port.CertificateInUseRequest{DeviceID: id, CertificateMD5: newMD5})
	require.NoError(t, err)
	assert.Equal(t, "ACTIVE", in.State)
	assert.True(t, in.Allowed)

	revoked, _, err = e.rotator.SupersedeDue(t.Context())
	require.NoError(t, err)
	assert.GreaterOrEqual(t, revoked, 1)
	rows := e.rows(t, id)
	assert.Equal(t, "REVOKED", rows[first.CertificateSerialHex].status)
	assert.Equal(t, "SUPERSEDED", rows[first.CertificateSerialHex].reason)
	assert.Equal(t, "ACTIVE", rows[res.Certificate.CertificateSerialHex].status)
	assert.True(t, e.crl.Current().Contains(serialOf(t, first.CertificateSerialHex)), "прежний — в списке отзыва")
	bans, kicks := e.broker.state()
	assert.Empty(t, bans)
	assert.Empty(t, kicks)

	e.clock.set(time.Now().Add(pki.MinBanTTL)) // кэш решения по прежнему MD5 истёк
	in, err = e.svc.CertificateInUse(t.Context(), port.CertificateInUseRequest{DeviceID: id, CertificateMD5: oldMD5})
	require.NoError(t, err)
	assert.Equal(t, port.CertificateInUseResponse{Known: true, Allowed: false, State: "REVOKED"}, in)

	in, err = e.svc.CertificateInUse(t.Context(), port.CertificateInUseRequest{DeviceID: uuid.New(), CertificateMD5: newMD5})
	require.NoError(t, err)
	assert.False(t, in.Allowed, "сертификат другого устройства")
	in, err = e.svc.CertificateInUse(t.Context(), port.CertificateInUseRequest{DeviceID: id, CertificateMD5: "00000000000000000000000000000000"})
	require.NoError(t, err)
	assert.False(t, in.Known, "неизвестный реестру — решают остальные проверки")
}

// Конец окна перекрытия без подтверждения: задание отзывает прежний;
// истёкшие отмечаются EXPIRED.
func TestRotate_OverlapEndsWithoutConfirmation(t *testing.T) {
	e := newEnv(t)
	id, first, _ := bootstrapped(t, e)
	res, err := e.rotate(t, id, first.CertificateSerialHex, ecKey(t))
	require.NoError(t, err)

	e.clock.set(time.Now().Add(72*time.Hour + time.Minute))
	revoked, expired, err := e.rotator.SupersedeDue(t.Context())
	require.NoError(t, err)
	assert.GreaterOrEqual(t, revoked, 1)
	rows := e.rows(t, id)
	assert.Equal(t, "REVOKED", rows[first.CertificateSerialHex].status)
	assert.Equal(t, "SUPERSEDED", rows[first.CertificateSerialHex].reason)
	assert.GreaterOrEqual(t, expired, int64(1), "новый сертификат (24 ч) к этому моменту истёк")
	assert.Equal(t, "EXPIRED", rows[res.Certificate.CertificateSerialHex].status)
}
