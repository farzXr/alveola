//go:build integration

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/adapter/crl"
	"alveola/internal/platform/testkit"
	"alveola/test/devicesim/sim"
)

// certState — состояние сертификата в реестре по серийному номеру.
func certState(t *testing.T, conn *pgx.Conn, serial string) (status string, deadline *time.Time) {
	t.Helper()
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT status, supersede_deadline FROM devices.device_certificates WHERE serial_hex = $1`, serial).
		Scan(&status, &deadline))
	return status, deadline
}

func heartbeat(t *testing.T, c *paho.Client, id uuid.UUID) {
	t.Helper()
	resp, err := c.Publish(t.Context(), &paho.Publish{Topic: "devices/" + id.String() + "/heartbeat", QoS: 1, Payload: []byte(`{}`)})
	require.NoError(t, err)
	require.Contains(t, []byte{0x00, 0x10}, resp.ReasonCode, "публикация принята")
}

// US-304, TC-FR17c-01, TC-FR17c-02 сквозь serve, step-ca и EMQX, тем же
// клиентом, что симулятор (sim.Bootstrap, sim.Rotate): устройство с
// сертификатом в окне 14 суток ротирует его на новый ключ; сессия по
// прежнему сертификату не рвётся и событие смены привязки не
// публикуется; повтор с тем же ключом возвращает тот же сертификат;
// первая публикация с новым сертификатом через hook брокера переводит его
// в ACTIVE и завершает окно перекрытия прежнего.
func TestServe_US304_Rotation(t *testing.T) {
	// Срок первичного выпуска — 10 суток: сертификат сразу в окне ротации.
	t.Setenv("ALVEOLA_PROVISIONING__CERTIFICATE_TTL", "240h")
	a, deviceAddr := startAppWithDevices(t)
	broker := testkit.EMQX(t)
	p := testkit.PKI(t)
	ops, err := url.Parse("http://" + a.ops)
	require.NoError(t, err)
	crlURL := *ops
	crlURL.Path = crl.Path
	p.ServeCRL(t, &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.Out.URL, r.Out.Host = &crlURL, crlURL.Host }})
	// Авторизационный hook брокера — служебный слушатель приложения:
	// подтверждение сертификата сессии (R1.1.6).
	broker.Authorize(t, httputil.NewSingleHostReverseProxy(ops))

	codes := importBatch(t, "R116-"+uuid.NewString()[:8])
	serial, deviceID := codes[0][0], uuid.MustParse(codes[0][1])
	endpoint := "https://" + deviceAddr
	op, err := sim.Bootstrap(t.Context(), sim.BootstrapConfig{URL: endpoint, ServerName: "localhost", Roots: p.ServerPool(),
		Factory: factoryTLS(t, deviceID, serial), BrokerServerName: "localhost"})
	require.NoError(t, err)
	require.True(t, sim.RotationDue(op.ExpiresAt, time.Now()), "сертификат на 10 суток — в окне ротации")

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	oldSerial := strings.ToLower(op.Certificate.Leaf.SerialNumber.Text(16))

	lost := make(chan struct{})
	var c *paho.Client
	require.Eventually(t, func() bool {
		var rc byte
		c, rc, err = mqttConnect(t, broker, op.Certificate, lost)
		return err == nil && rc == 0
	}, 30*time.Second, time.Second)
	heartbeat(t, c, deviceID)
	status, _ := certState(t, conn, oldSerial)
	assert.Equal(t, "ACTIVE", status, "10f/00: Issued → Active по первой публикации")
	var eventsBefore int
	require.NoError(t, conn.QueryRow(t.Context(), `SELECT count(*) FROM devices.outbox WHERE payload->>'device_id' = $1`,
		deviceID.String()).Scan(&eventsBefore))

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	rcfg := sim.RotateConfig{URL: endpoint, ServerName: "localhost", Roots: p.ServerPool(), Current: op.Certificate, Key: key,
		BrokerServerName: "localhost"}
	rotated, err := sim.Rotate(t.Context(), rcfg)
	require.NoError(t, err)
	newSerial := strings.ToLower(rotated.Certificate.Leaf.SerialNumber.Text(16))
	require.NotEqual(t, oldSerial, newSerial)
	again, err := sim.Rotate(t.Context(), rcfg)
	require.NoError(t, err, "TC-FR17c-01: повтор после потери ответа")
	assert.Equal(t, newSerial, strings.ToLower(again.Certificate.Leaf.SerialNumber.Text(16)), "тот же сертификат")

	// TC-FR17c-02: сессия по прежнему сертификату жива, событий нет.
	heartbeat(t, c, deviceID)
	select {
	case <-lost:
		t.Fatal("ротация разорвала сессию")
	case <-time.After(2 * time.Second):
	}
	var eventsAfter int
	require.NoError(t, conn.QueryRow(t.Context(), `SELECT count(*) FROM devices.outbox WHERE payload->>'device_id' = $1`,
		deviceID.String()).Scan(&eventsAfter))
	assert.Equal(t, eventsBefore, eventsAfter, "ротация не публикует смену привязки")
	status, deadline := certState(t, conn, oldSerial)
	assert.Equal(t, "PENDING_SUPERSEDE", status)
	require.NotNil(t, deadline)
	assert.WithinDuration(t, time.Now().Add(72*time.Hour), *deadline, time.Minute)

	// Устройство переключается на новый сертификат; первая публикация —
	// подтверждение: новый ACTIVE, окно прежнего закончено.
	nc, rc, err := mqttConnect(t, broker, rotated.Certificate, nil)
	require.NoError(t, err)
	require.Zero(t, rc)
	defer func() { _ = nc.Disconnect(&paho.Disconnect{}) }() //nolint:errcheck // тест
	heartbeat(t, nc, deviceID)
	status, _ = certState(t, conn, newSerial)
	assert.Equal(t, "ACTIVE", status)
	status, deadline = certState(t, conn, oldSerial)
	assert.Equal(t, "PENDING_SUPERSEDE", status, "отзыв прежнего — заданием (раз в час)")
	require.NotNil(t, deadline)
	assert.False(t, deadline.After(time.Now()), "окно перекрытия закончено подтверждением")
}
