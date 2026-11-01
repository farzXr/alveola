//go:build integration

package emqx

import (
	"context"
	"crypto/tls"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	brokerapi "alveola/internal/device/provisioning/adapter/emqx"
	"alveola/internal/platform/testkit"
)

// Код CONNACK MQTT 5 «запрещён» (OASIS MQTT 5.0, раздел 3.2.2.2).
const rcBanned = 0x8A

// accepted — устройство с сертификатом cert подключается (рукопожатие TLS
// и CONNACK 0x00); принятое подключение сразу закрывается. Код — CONNACK
// отказа (0 — отказ на уровне TLS).
func accepted(t *testing.T, b testkit.EMQXBroker, cert tls.Certificate) (bool, byte) {
	t.Helper()
	conn, err := dialTLS(t, b, b.ClientTLS(cert))
	if err != nil {
		return false, 0
	}
	defer conn.Close() //nolint:errcheck // проверочное подключение
	c := paho.NewClient(paho.ClientConfig{Conn: conn})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ack, err := c.Connect(ctx, &paho.Connect{CleanStart: true, KeepAlive: 30})
	if ack == nil || err != nil && ack.ReasonCode == rcSuccess {
		return false, 0
	}
	if ack.ReasonCode != rcSuccess {
		return false, ack.ReasonCode
	}
	_ = c.Disconnect(&paho.Disconnect{ReasonCode: 0}) //nolint:errcheck // проверочное подключение
	return true, rcSuccess
}

// FR-17b, NFR-SEC-5 (слой списка отзыва): сертификат, внесённый в список
// отзыва, брокер перестаёт принимать после обновления своего кэша — без
// участия приложения. Измеряется поведение: время от публикации списка с
// отзывом до первого отказа в подключении. EMQX 5.8.9 обновляет кэш не
// чаще раза в минуту, поэтому этот слой сам по себе даёт до ~60 с;
// мгновенный отказ даёт запрет идентификатора клиента (следующий тест),
// который приложение ставит одновременно с отзывом (pki.Revoker).
func TestBroker_RevokedCertificateRefusedByCRL(t *testing.T) {
	b := testkit.EMQX(t)
	p := testkit.PKI(t)
	id := uuid.NewString()
	cert := p.DeviceCert(t, id)
	ok, _ := accepted(t, b, cert)
	require.True(t, ok, "до отзыва сертификат принимается")

	p.ServeCRL(t, p.CRLHandler(cert.Leaf.SerialNumber))
	start := time.Now()
	var refusedAfter time.Duration
	require.Eventually(t, func() bool {
		ok, _ := accepted(t, b, cert)
		refusedAfter = time.Since(start)
		return !ok
	}, 90*time.Second, time.Second, "отозванный сертификат отклоняется после обновления кэша брокера")
	t.Logf("слой списка отзыва: отказ через %s после публикации списка", refusedAfter.Round(time.Second))
	assert.LessOrEqual(t, refusedAfter, 75*time.Second, "период обновления кэша (60 с) + запрос списка (5 с) + запас")

	other := p.DeviceCert(t, uuid.NewString())
	ok, _ = accepted(t, b, other)
	assert.True(t, ok, "неотозванный сертификат принимается по тому же списку")
}

// FR-17a, шаги 3 и 4, через HTTP API брокера (adapter/emqx — тот же
// клиент, что у приложения): активная сессия разорвана (EMQX 5.8.9 рвёт её
// уже при запрете), повторное подключение тем же (ещё не отозванным по
// списку) сертификатом отклонено сразу — CONNACK 0x8A; после истечения
// запрета — принято.
func TestBroker_BanAndKick(t *testing.T) {
	t.Parallel()
	b := testkit.EMQX(t)
	p := testkit.PKI(t)
	api, err := brokerapi.New(brokerapi.Config{URL: b.DashboardURL, Key: b.APIKey, Secret: b.APISecret})
	require.NoError(t, err)
	id := uuid.New()
	cert := p.DeviceCert(t, id.String())

	conn, err := dialTLS(t, b, b.ClientTLS(cert))
	require.NoError(t, err)
	lost := make(chan struct{})
	c := paho.NewClient(paho.ClientConfig{Conn: conn, OnServerDisconnect: func(*paho.Disconnect) { close(lost) }})
	ack, err := c.Connect(t.Context(), &paho.Connect{ClientID: id.String(), CleanStart: true, KeepAlive: 30})
	require.NoError(t, err)
	require.Equal(t, byte(rcSuccess), ack.ReasonCode)

	online, err := api.Online(t.Context(), id.String())
	require.NoError(t, err)
	assert.True(t, online)
	start := time.Now()
	require.NoError(t, api.Ban(t.Context(), id.String(), time.Now().Add(2*time.Minute), "test"))
	// EMQX 5.8.9 разрывает сессию запрещённого клиента сам; разрыв через
	// API (шаг 4) — для случая, когда запрет этого не сделал.
	_, err = api.Kick(t.Context(), id.String())
	require.NoError(t, err)
	select {
	case <-lost:
	case <-time.After(10 * time.Second):
		t.Fatal("сессия не разорвана")
	}
	ok, rc := accepted(t, b, cert)
	assert.False(t, ok)
	assert.Equal(t, byte(rcBanned), rc, "повторное подключение — «запрещён»")
	t.Logf("запрет идентификатора клиента: отказ через %s", time.Since(start).Round(time.Millisecond))
	assert.Less(t, time.Since(start), 10*time.Second)

	kicked, err := api.Kick(t.Context(), id.String())
	require.NoError(t, err)
	assert.False(t, kicked, "сессии нет — не ошибка")
	online, err = api.Online(t.Context(), id.String())
	require.NoError(t, err)
	assert.False(t, online)
	// Короткий запрет взамен длинного (повтор Ban заменяет прежний).
	require.NoError(t, api.Ban(t.Context(), id.String(), time.Now().Add(2*time.Second), "test"))
	require.Eventually(t, func() bool { ok, _ := accepted(t, b, cert); return ok }, 30*time.Second, time.Second,
		"после истечения запрета сертификат снова принимается")
}
