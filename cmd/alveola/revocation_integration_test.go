//go:build integration

package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/adapter/crl"
	"alveola/internal/platform/testkit"
)

// operationalTLS — операционный сертификат устройства из ответа bootstrap
// с ключом key.
func operationalTLS(t *testing.T, chainPEM string, key any) tls.Certificate {
	t.Helper()
	var cert tls.Certificate
	raw := []byte(chainPEM)
	for {
		var b *pem.Block
		b, raw = pem.Decode(raw)
		if b == nil {
			break
		}
		cert.Certificate = append(cert.Certificate, b.Bytes)
	}
	require.NotEmpty(t, cert.Certificate)
	cert.PrivateKey = key
	return cert
}

// mqttConnect подключает устройство с сертификатом cert к слушателю
// устройств брокера; lost закрывается при разрыве сессии брокером. Код —
// CONNACK (0 — принято); отказ на уровне TLS — ошибка.
func mqttConnect(t *testing.T, b testkit.EMQXBroker, cert tls.Certificate, lost chan struct{}) (*paho.Client, byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, err := (&tls.Dialer{Config: b.ClientTLS(cert)}).DialContext(ctx, "tcp", b.Addr)
	if err != nil {
		return nil, 0, err
	}
	cfg := paho.ClientConfig{Conn: conn}
	if lost != nil {
		// paho вызывает обработчики из разных горутин: закрытие под sync.Once.
		var once sync.Once
		cfg.OnServerDisconnect = func(*paho.Disconnect) { once.Do(func() { close(lost) }) }
		cfg.OnClientError = func(error) { once.Do(func() { close(lost) }) }
	}
	c := paho.NewClient(cfg)
	ack, err := c.Connect(ctx, &paho.Connect{CleanStart: true, KeepAlive: 30})
	if ack == nil {
		_ = conn.Close() //nolint:errcheck // отказ брокера
		return nil, 0, fmt.Errorf("CONNACK не получен: %w", err)
	}
	if ack.ReasonCode != 0 {
		_ = conn.Close() //nolint:errcheck // отказ брокера
		return nil, ack.ReasonCode, nil
	}
	return c, 0, nil
}

// refused — подключение сертификатом cert отклоняется (CONNACK не 0 либо
// отказ TLS); принятое закрывается.
func refused(t *testing.T, b testkit.EMQXBroker, cert tls.Certificate) (bool, string) {
	t.Helper()
	c, rc, err := mqttConnect(t, b, cert, nil)
	switch {
	case err != nil:
		return true, "TLS: " + err.Error()
	case rc != 0:
		return true, fmt.Sprintf("CONNACK 0x%02X", rc)
	default:
		_ = c.Disconnect(&paho.Disconnect{}) //nolint:errcheck // проверочное подключение
		return false, ""
	}
}

// TC-FR17a-01, TC-NFR-SEC5-01, US-303: «Given устройство привязано и
// активно, When Admin отвязывает его, Then сертификат отозван, активная
// MQTT-сессия разорвана, а попытка повторного подключения с тем же
// сертификатом отклоняется брокером не позднее чем через 60 секунд».
//
// Сквозь процесс serve, step-ca и EMQX теста: устройство из партии
// получает операционный сертификат первичным выпуском, подключается к
// брокеру (список отзыва брокер забирает с точки публикации приложения —
// служебный слушатель, /pki/device.crl), привязывается по коду и публикует;
// владелец отвязывает его. Измеряется поведение (NFR-SEC-5): от ответа на
// отвязку до разрыва сессии и до первого отказа в подключении тем же
// сертификатом; после истечения запрета идентификатора клиента (90 с)
// подключение по-прежнему отклоняется — теперь списком отзыва (отказ TLS,
// а не CONNACK «запрещён»).
func TestServe_TC_FR17a_01_UnbindRevokes(t *testing.T) {
	t.Setenv("ALVEOLA_PROVISIONING__REVOCATION_BAN_TTL", "90s")
	a, deviceAddr := startAppWithDevices(t)
	base := "http://" + a.public
	broker := testkit.EMQX(t)
	p := testkit.PKI(t)
	// Брокер теста забирает список по адресу TestPKI.CRLURL — обратный
	// прокси на точку публикации приложения (в кластере брокер обращается к
	// ней напрямую: http://alveola:9090/pki/device.crl).
	ops, err := url.Parse("http://" + a.ops + crl.Path)
	require.NoError(t, err)
	p.ServeCRL(t, &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.Out.URL = ops
		r.Out.Host = ops.Host
	}})

	codes := importBatch(t, "R115-"+uuid.NewString()[:8])
	serial, deviceID, code := codes[0][0], uuid.MustParse(codes[0][1]), codes[0][2]
	factory := factoryTLS(t, deviceID, serial)
	key, csr := deviceKey(t, deviceID)
	status, body, err := devicePost(t, deviceAddr, "/devices/bootstrap", &factory, bootstrapBody(csr))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status, body)
	var boot struct {
		OperationalCertificate string `json:"operationalCertificate"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &boot))
	cert := operationalTLS(t, boot.OperationalCertificate, key)

	orgID, token := createOrgWithToken(t, a, base, uuid.New())
	devices := base + "/api/v1/organizations/" + orgID + "/devices"
	status, body = bearer(t, http.MethodPost, devices, token, fmt.Sprintf(`{"serialNumber":%q,"claimCode":%q}`, serial, code))
	require.Equal(t, http.StatusCreated, status, body)

	lost := make(chan struct{})
	var c *paho.Client
	require.Eventually(t, func() bool {
		var rc byte
		c, rc, err = mqttConnect(t, broker, cert, lost)
		return err == nil && rc == 0
	}, 30*time.Second, time.Second, "привязанное устройство подключается операционным сертификатом")
	resp, err := c.Publish(t.Context(), &paho.Publish{Topic: "devices/" + deviceID.String() + "/heartbeat", QoS: 1, Payload: []byte(`{}`)})
	require.NoError(t, err)
	require.Contains(t, []byte{0x00, 0x10}, resp.ReasonCode, "устройство активно: публикация принята")

	status, body = bearer(t, http.MethodDelete, devices+"/"+deviceID.String(), token, "")
	require.Equal(t, http.StatusOK, status, body)
	unbound := time.Now()

	select {
	case <-lost:
		t.Logf("сессия разорвана через %s после отвязки", time.Since(unbound).Round(time.Millisecond))
	case <-time.After(60 * time.Second):
		t.Fatal("активная сессия не разорвана за 60 с")
	}
	var refusedAt time.Time
	var why string
	require.Eventually(t, func() bool {
		var ok bool
		ok, why = refused(t, broker, cert)
		refusedAt = time.Now()
		return ok
	}, 60*time.Second, 500*time.Millisecond, "повторное подключение отклонено не позднее 60 с (NFR-SEC-5)")
	delay := refusedAt.Sub(unbound)
	t.Logf("NFR-SEC-5: повторное подключение отклонено через %s после отвязки (%s)", delay.Round(time.Millisecond), why)
	assert.LessOrEqual(t, delay, 60*time.Second)
	for range 5 {
		ok, _ := refused(t, broker, cert)
		assert.True(t, ok, "отказ устойчив, а не случаен")
		time.Sleep(200 * time.Millisecond)
	}

	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	var certStatus, reason string
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT status, coalesce(revocation_reason, '') FROM devices.device_certificates WHERE device_id = $1`, deviceID).
		Scan(&certStatus, &reason))
	assert.Equal(t, "REVOKED", certStatus)
	assert.Equal(t, "UNBOUND", reason)

	// Запрет истёк (90 с от отзыва): отказывает уже список отзыва — на
	// уровне TLS, а не CONNACK «запрещён».
	time.Sleep(time.Until(unbound.Add(100 * time.Second)))
	ok, why := refused(t, broker, cert)
	require.True(t, ok, "после истечения запрета сертификат отклоняет список отзыва")
	assert.Contains(t, why, "TLS", "отказ — по списку отзыва: %s", why)
	t.Logf("после запрета: %s", why)
}
