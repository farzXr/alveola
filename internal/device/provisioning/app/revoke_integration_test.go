//go:build integration

package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/app/pki"
	"alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
)

// fakeBroker — брокер, записывающий запреты и разрывы сессий (настоящий
// EMQX — в deploy/emqx и cmd/alveola).
type fakeBroker struct {
	mu     sync.Mutex
	bans   map[string]time.Time
	kicks  []string
	banErr error
	online bool
}

func (b *fakeBroker) Ban(_ context.Context, clientID string, until time.Time, _ string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.banErr != nil {
		return b.banErr
	}
	if b.bans == nil {
		b.bans = map[string]time.Time{}
	}
	b.bans[clientID] = until
	return nil
}

func (b *fakeBroker) Kick(_ context.Context, clientID string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.kicks = append(b.kicks, clientID)
	return b.online, nil
}

func (b *fakeBroker) Online(context.Context, string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.online, nil
}

func (b *fakeBroker) state() (map[string]time.Time, []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	bans := map[string]time.Time{}
	for k, v := range b.bans {
		bans[k] = v
	}
	return bans, append([]string(nil), b.kicks...)
}

func serialOf(t *testing.T, hex string) *big.Int {
	t.Helper()
	n, ok := new(big.Int).SetString(hex, 16)
	require.True(t, ok)
	return n
}

// FR-17a, US-303: отзыв по отвязке — четыре действия. Сертификат в списке
// отзыва центра и в списке, который точка публикации отдаёт брокеру;
// в реестре — REVOKED/UNBOUND; идентификатор клиента (device_id) запрещён
// не меньше чем на 90 с; активная сессия разорвана.
func TestRevoke_US303_UnboundFourSteps(t *testing.T) {
	e := newEnv(t)
	e.broker.online = true
	id, serial := e.device(t, "PROVISIONED")
	issued, err := e.issue(t, id, serial, csrFor(t, ecKey(t), id.String()), factoryFP())
	require.NoError(t, err)

	before := time.Now()
	res, err := e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{DeviceID: id, Reason: "UNBOUND"})
	require.NoError(t, err)
	assert.Equal(t, []string{issued.CertificateSerialHex}, res.RevokedSerialsHex)
	assert.True(t, res.ClientIDBanned)
	assert.True(t, res.ActiveSessionTerminated)
	assert.False(t, res.FactoryCertDenylisted)
	assert.WithinDuration(t, time.Now(), res.EffectiveAt, 5*time.Second, "запрет действует сразу")

	assert.Equal(t, "REVOKED", e.rows(t, id)[issued.CertificateSerialHex].status)
	assert.Equal(t, "UNBOUND", e.rows(t, id)[issued.CertificateSerialHex].reason)
	n := serialOf(t, issued.CertificateSerialHex)
	require.NotNil(t, e.crl.Current())
	assert.True(t, e.crl.Current().Contains(n), "точка публикации отдаёт список с отзывом сразу")

	bans, kicks := e.broker.state()
	require.Contains(t, bans, id.String(), "запрет по идентификатору клиента = device_id")
	assert.GreaterOrEqual(t, bans[id.String()].Sub(before), pki.MinBanTTL)
	assert.Equal(t, []string{id.String()}, kicks)
}

// Повтор отзыва (событие доставлено повторно) — не ошибка: сертификатов
// не прибавляется, запрет и разрыв повторяются (идемпотентны).
func TestRevoke_RepeatIsIdempotent(t *testing.T) {
	e := newEnv(t)
	id, serial := e.device(t, "PROVISIONED")
	_, err := e.issue(t, id, serial, csrFor(t, ecKey(t), id.String()), factoryFP())
	require.NoError(t, err)
	_, err = e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{DeviceID: id, Reason: "UNBOUND"})
	require.NoError(t, err)
	again, err := e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{DeviceID: id, Reason: "UNBOUND"})
	require.NoError(t, err)
	assert.Empty(t, again.RevokedSerialsHex)
	assert.True(t, again.ClientIDBanned)
	_, kicks := e.broker.state()
	assert.Len(t, kicks, 2)
}

// Отказ брокера после отзыва в центре и реестре — ошибка Unavailable
// (шина повторит); повтор доводит запрет и разрыв, хотя отзывать в центре
// уже нечего.
func TestRevoke_BrokerFailureIsRetried(t *testing.T) {
	e := newEnv(t)
	id, serial := e.device(t, "PROVISIONED")
	issued, err := e.issue(t, id, serial, csrFor(t, ecKey(t), id.String()), factoryFP())
	require.NoError(t, err)
	e.broker.banErr = errors.New("брокер недоступен")
	_, err = e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{DeviceID: id, Reason: "UNBOUND"})
	require.True(t, apperr.Is(err, apperr.Unavailable), "%v", err)
	assert.Equal(t, "REVOKED", e.rows(t, id)[issued.CertificateSerialHex].status, "центр и реестр — до брокера")

	e.broker.banErr = nil
	res, err := e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{DeviceID: id, Reason: "UNBOUND"})
	require.NoError(t, err)
	assert.Empty(t, res.RevokedSerialsHex)
	bans, _ := e.broker.state()
	assert.Contains(t, bans, id.String())
}

// SUPERSEDED (ротация, 10f/04 supersededException) — в список отзыва, но
// без запрета идентификатора и без разрыва сессии.
func TestRevoke_SupersededKeepsSession(t *testing.T) {
	e := newEnv(t)
	id, serial := e.device(t, "PROVISIONED")
	issued, err := e.issue(t, id, serial, csrFor(t, ecKey(t), id.String()), factoryFP())
	require.NoError(t, err)
	res, err := e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{
		DeviceID: id, CertificateSerialHex: issued.CertificateSerialHex, Reason: "SUPERSEDED"})
	require.NoError(t, err)
	assert.Equal(t, []string{issued.CertificateSerialHex}, res.RevokedSerialsHex)
	assert.False(t, res.ClientIDBanned)
	assert.False(t, res.ActiveSessionTerminated)
	assert.True(t, e.crl.Current().Contains(serialOf(t, issued.CertificateSerialHex)))
	bans, kicks := e.broker.state()
	assert.Empty(t, bans)
	assert.Empty(t, kicks)
}

// Неверный запрос: неизвестная причина и пустое устройство — Invalid;
// чужой серийный номер — NotFound.
func TestRevoke_Rejections(t *testing.T) {
	e := newEnv(t)
	id, _ := e.device(t, "PROVISIONED")
	_, err := e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{DeviceID: id, Reason: "STOLEN"})
	assert.True(t, apperr.Is(err, apperr.Invalid), "%v", err)
	_, err = e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{Reason: "UNBOUND"})
	assert.True(t, apperr.Is(err, apperr.Invalid), "%v", err)
	_, err = e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{DeviceID: id, CertificateSerialHex: "abc", Reason: "LOST"})
	assert.True(t, apperr.Is(err, apperr.NotFound), "%v", err)
}

// boundDevice — устройство с выпущенным сертификатом, привязанное к
// новой организации (привязку выполняет Device Identity — здесь она
// записывается напрямую). Возвращает устройство, организацию и серийный
// номер сертификата.
func (e *env) boundDevice(t *testing.T) (uuid.UUID, uuid.UUID, string) {
	t.Helper()
	id, serial := e.device(t, "PROVISIONED")
	issued, err := e.issue(t, id, serial, csrFor(t, ecKey(t), id.String()), factoryFP())
	require.NoError(t, err)
	tenant := uuid.New()
	_, err = e.admin.Exec(t.Context(), `
		UPDATE devices.devices SET tenant_id = $2, status = 'BOUND', tenant_status = 'TRIAL', retention_days = 30,
		       bound_at = now() WHERE device_id = $1`, id, tenant)
	require.NoError(t, err)
	return id, tenant, issued.CertificateSerialHex
}

// revokedEvents — события device.certificate.revoked устройства id в
// devices.outbox.
func (e *env) revokedEvents(t *testing.T, id uuid.UUID) []port.DeviceCertificateRevoked {
	t.Helper()
	rs, err := e.admin.Query(t.Context(), `
		SELECT payload FROM devices.outbox
		WHERE topic = 'device.certificate.revoked.v1' AND payload->>'device_id' = $1 ORDER BY seq`, id.String())
	require.NoError(t, err)
	defer rs.Close()
	var out []port.DeviceCertificateRevoked
	for rs.Next() {
		var raw []byte
		require.NoError(t, rs.Scan(&raw))
		var ev port.DeviceCertificateRevoked
		require.NoError(t, json.Unmarshal(raw, &ev))
		out = append(out, ev)
	}
	require.NoError(t, rs.Err())
	return out
}

// R1.6.2 (FR-22e, US-507): отзыв по запросу организации с причиной LOST
// — четыре действия отзыва и событие device.certificate.revoked в
// devices.outbox той же транзакцией: организация, причина, отозванный
// серийный номер, запросивший пользователь; строка исходящей таблицы — с
// организацией (запись рабочей ролью с контекстом организации). Повтор —
// пустой перечень и без второго события. Устройство чужой организации —
// NotFound, сертификат не тронут.
func TestRevoke_ByOrganizationAnnounces(t *testing.T) {
	e := newEnv(t)
	events, err := inproc.OutboxPublisher(outbox.Table("devices"), clock.System{})
	require.NoError(t, err)
	e.revoker.SetEvents(events)
	id, tenant, serial := e.boundDevice(t)
	user := uuid.New()

	_, err = e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{DeviceID: id, Reason: "LOST",
		TenantID: uuid.New(), RequestedByUserID: user})
	require.True(t, apperr.Is(err, apperr.NotFound), "устройство другой организации: %v", err)
	assert.Equal(t, "ISSUED", e.rows(t, id)[serial].status, "сертификат не тронут")
	assert.Empty(t, e.revokedEvents(t, id))

	res, err := e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{DeviceID: id, Reason: "LOST",
		TenantID: tenant, RequestedByUserID: user})
	require.NoError(t, err)
	assert.Equal(t, []string{serial}, res.RevokedSerialsHex)
	assert.True(t, res.ClientIDBanned)
	assert.Equal(t, "LOST", e.rows(t, id)[serial].reason)
	evs := e.revokedEvents(t, id)
	require.Len(t, evs, 1)
	assert.Equal(t, tenant, evs[0].TenantID)
	assert.Equal(t, "LOST", evs[0].Reason)
	assert.Equal(t, []string{serial}, evs[0].RevokedSerials)
	require.NotNil(t, evs[0].RequestedByUserID)
	assert.Equal(t, user, *evs[0].RequestedByUserID)
	var rowTenant uuid.UUID
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT tenant_id FROM devices.outbox WHERE topic = 'device.certificate.revoked.v1' AND payload->>'device_id' = $1`,
		id.String()).Scan(&rowTenant))
	assert.Equal(t, tenant, rowTenant)

	again, err := e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{DeviceID: id, Reason: "LOST",
		TenantID: tenant, RequestedByUserID: user})
	require.NoError(t, err)
	assert.Empty(t, again.RevokedSerialsHex, "отзывать уже нечего")
	assert.Len(t, e.revokedEvents(t, id), 1, "второго события нет")
}

// TC-FR17c-02 и отзыв по смене привязки: причины, о которых не
// объявляется, события не порождают — плановая ротация (SUPERSEDED, даже
// с организацией) и отзыв по отвязке (UNBOUND, без организации: его
// объявила сама смена привязки). Без подключённого публикатора отзыв с
// объявляемой причиной отказывает, не отзывая.
func TestRevoke_TC_FR17c_02_NotAnnouncedReasons(t *testing.T) {
	e := newEnv(t)
	id, tenant, serial := e.boundDevice(t)
	_, err := e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{DeviceID: id, Reason: "DECOMMISSIONED",
		TenantID: tenant})
	require.Error(t, err, "публикатор события не подключён")
	assert.Equal(t, "ISSUED", e.rows(t, id)[serial].status, "не отозван")

	events, err := inproc.OutboxPublisher(outbox.Table("devices"), clock.System{})
	require.NoError(t, err)
	e.revoker.SetEvents(events)
	_, err = e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{DeviceID: id,
		CertificateSerialHex: serial, Reason: "SUPERSEDED", TenantID: tenant})
	require.NoError(t, err)
	other, _, _ := e.boundDevice(t)
	_, err = e.svc.RevokeCertificate(t.Context(), port.RevokeCertificateRequest{DeviceID: other, Reason: "UNBOUND"})
	require.NoError(t, err)
	assert.Empty(t, e.revokedEvents(t, id), "ротация — без события")
	assert.Empty(t, e.revokedEvents(t, other), "отзыв по отвязке — без события")
}

// Плейбук 4.43, шаг 2: центр восстановлен из копии и не знает отзыва,
// сделанного после неё (реестр — знает). Replay повторяет отзыв в центре и
// публикует список; сертификаты, отозванные до since, не трогаются.
func TestRevoke_ReplayAfterCARestore(t *testing.T) {
	e := newEnv(t)
	id, serial := e.device(t, "PROVISIONED")
	issued, err := e.issue(t, id, serial, csrFor(t, ecKey(t), id.String()), factoryFP())
	require.NoError(t, err)
	backupAt := time.Now().Add(-time.Minute)
	// Отзыв «после копии»: в реестре есть, в центре (восстановленном) — нет.
	_, err = e.admin.Exec(t.Context(), `
		UPDATE devices.device_certificates SET status = 'REVOKED', revocation_reason = 'LOST', revoked_at = now()
		WHERE serial_hex = $1`, issued.CertificateSerialHex)
	require.NoError(t, err)
	require.NoError(t, e.crl.Refresh(t.Context()))
	n := serialOf(t, issued.CertificateSerialHex)
	require.False(t, e.crl.Current().Contains(n), "центр не знает отзыва")

	count, err := e.revoker.Replay(t.Context(), backupAt)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, count, 1)
	assert.True(t, e.crl.Current().Contains(n), "после повтора — в списке")

	again, err := e.revoker.Replay(t.Context(), backupAt)
	require.NoError(t, err, "повтор повтора: центр отвечает «уже отозван», это не ошибка")
	assert.Equal(t, count, again)
	_, err = e.revoker.Replay(t.Context(), time.Now().Add(time.Hour))
	require.NoError(t, err)
}
