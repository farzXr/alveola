//go:build integration

// Package emqx — проверка конфигурации брокера deploy/emqx (R0.3.3, R1.1.4)
// на настоящем EMQX 5.8.6 (testkit.EMQX): устройства — только по
// сертификату, только свои топики, ограничение частоты; сервисы — своим
// слушателем.
package emqx

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
	"alveola/test/devicesim/sim"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// Коды причин MQTT 5 (OASIS MQTT 5.0, раздел 2.4).
const (
	rcSuccess        = 0x00
	rcNoSubscribers  = 0x10 // PUBACK: подписчиков нет — публикация принята
	rcGrantedQoS1    = 0x01
	rcBadCredentials = 0x86 // CONNACK: неверное имя пользователя или пароль
	rcNotAuthorized  = 0x87
)

// messagePeriod — интервал между сообщениями устройства при
// messages_rate = "1/s" слушателя устройств (deploy/emqx/emqx.conf).
const messagePeriod = time.Second

// connect выполняет CONNECT поверх conn и возвращает клиент и код
// CONNACK; ошибка соединения (TLS) — ошибка вызова, а не теста.
func connect(t *testing.T, conn net.Conn, clientID, username string, password []byte,
	onPublish func(paho.PublishReceived) (bool, error)) (*paho.Client, byte, error) {
	t.Helper()
	cfg := paho.ClientConfig{Conn: conn}
	if onPublish != nil {
		cfg.OnPublishReceived = []func(paho.PublishReceived) (bool, error){onPublish}
	}
	c := paho.NewClient(cfg)
	cp := &paho.Connect{ClientID: clientID, CleanStart: true, KeepAlive: 30}
	if username != "" {
		cp.UsernameFlag, cp.Username = true, username
	}
	if password != nil {
		cp.PasswordFlag, cp.Password = true, password
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ack, err := c.Connect(ctx, cp)
	if ack == nil {
		return nil, 0, err
	}
	if ack.ReasonCode == rcSuccess {
		t.Cleanup(func() { assert.NoError(t, c.Disconnect(&paho.Disconnect{ReasonCode: 0})) })
	}
	return c, ack.ReasonCode, nil
}

// dialTLS — соединение TLS со слушателем устройств с конфигурацией cfg.
func dialTLS(t *testing.T, b testkit.EMQXBroker, cfg *tls.Config) (net.Conn, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	return (&tls.Dialer{Config: cfg}).DialContext(ctx, "tcp", b.Addr)
}

// device подключает устройство id с операционным сертификатом PKI теста.
func device(t *testing.T, b testkit.EMQXBroker, id uuid.UUID) *paho.Client {
	t.Helper()
	c, rc, err := connect(t, b.DialDevice(t, id.String()), id.String(), "", nil, nil)
	require.NoError(t, err)
	require.Equal(t, byte(rcSuccess), rc, "устройство с операционным сертификатом подключается")
	return c
}

func publishRC(t *testing.T, c *paho.Client, topic string) byte {
	t.Helper()
	resp, err := c.Publish(t.Context(), &paho.Publish{Topic: topic, QoS: 1, Payload: []byte(`{}`)})
	if resp == nil {
		require.NoError(t, err, "PUBACK не получен")
	}
	return resp.ReasonCode
}

func subscribeRC(t *testing.T, c *paho.Client, filter string) byte {
	t.Helper()
	ack, err := c.Subscribe(t.Context(), &paho.Subscribe{Subscriptions: []paho.SubscribeOptions{{Topic: filter, QoS: 1}}})
	if ack == nil {
		require.NoError(t, err, "SUBACK не получен")
	}
	require.Len(t, ack.Reasons, 1)
	return ack.Reasons[0]
}

// selfSigned — сертификат клиента с CN = id, выпущенный самому себе.
func selfSigned(t *testing.T, id string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: id},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// US-301 (вторая часть), TC-NFR-SEC1-01, NFR-SEC-1: слушатель устройств
// принимает только операционный сертификат под корнем устройств. Без TLS,
// без сертификата клиента, с самоподписанным, с заводским (отдельная
// иерархия, R1.1.1) и с паролем вместо сертификата подключение
// отклоняется; слушателя без TLS (1883) нет.
func TestBroker_US301_CertificateOnly(t *testing.T) {
	t.Parallel()
	b := testkit.EMQX(t)
	p := testkit.PKI(t)
	id := uuid.New()

	// MQTT открытым текстом на порт TLS: брокер ждёт рукопожатия TLS.
	plain, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", b.Addr)
	require.NoError(t, err)
	_, rc, err := connect(t, plain, id.String(), id.String(), []byte("токен"), nil)
	assert.True(t, err != nil || rc != rcSuccess, "MQTT без TLS: rc=%#x err=%v", rc, err)

	for name, cfg := range map[string]*tls.Config{
		"без сертификата": b.ClientTLS(),
		"самоподписанный": b.ClientTLS(selfSigned(t, id.String())),
		"заводской":       b.ClientTLS(factory(t, p, id)),
		"серверный":       b.ClientTLS(serverAsClient(t, p, id)),
	} {
		t.Run(name, func(t *testing.T) {
			conn, err := dialTLS(t, b, cfg)
			if err == nil {
				// TLS 1.3: отказ в сертификате клиента приходит после
				// рукопожатия — первым чтением.
				_, rc, err := connect(t, conn, id.String(), "", nil, nil)
				assert.True(t, err != nil || rc != rcSuccess, "%s: подключение принято (rc=%#x)", name, rc)
			}
		})
	}

	// Операционный сертификат — подключение принято.
	device(t, b, id)

	// Слушателя устройств без TLS нет: API брокера перечисляет tcp:default
	// выключенным (порт 1883 контейнер теста и не публикует), как и
	// слушатели WebSocket — без сертификата клиента они принимали бы
	// анонимные подключения.
	listeners := brokerListeners(t, b)
	assert.False(t, listeners["tcp:default"], "слушатель 1883 включён")
	assert.False(t, listeners["ws:default"], "слушатель WebSocket включён")
	assert.False(t, listeners["wss:default"], "слушатель WebSocket TLS включён")
	assert.True(t, listeners["ssl:default"], "слушатель 8883 выключен")
	assert.True(t, listeners["tcp:internal"], "слушатель сервисов выключен")
}

// factory — заводской сертификат устройства: брокер его не принимает
// (отдельный заводской корень, R1.1.1).
func factory(t *testing.T, p *testkit.TestPKI, id uuid.UUID) tls.Certificate {
	t.Helper()
	c, err := sim.NewFactoryIdentity(p.FactoryIssuing.Cert, p.FactoryIssuing.Key, id, "ALV-"+id.String()[:8])
	require.NoError(t, err)
	return c
}

// serverAsClient — сертификат центра серверов (назначение serverAuth) с CN
// устройства: под корнем устройств, но клиентом не годится — OTP
// проверяет назначение ключа клиента.
func serverAsClient(t *testing.T, p *testkit.TestPKI, id uuid.UUID) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	cert, err := p.ServerCA.Issue(&x509.Certificate{Subject: pkix.Name{CommonName: id.String()},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}, key.Public())
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{cert.Raw, p.ServerCA.Cert.Raw}, PrivateKey: key}
}

// brokerListeners — включённость слушателей брокера по API
// (/api/v5/listeners; вход — администратор панели по умолчанию теста).
func brokerListeners(t *testing.T, b testkit.EMQXBroker) map[string]bool {
	t.Helper()
	ctx := t.Context()
	login, err := http.NewRequestWithContext(ctx, http.MethodPost, b.DashboardURL+"/api/v5/login",
		strings.NewReader(`{"username":"admin","password":"public"}`))
	require.NoError(t, err)
	login.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(login)
	require.NoError(t, err)
	var tok struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&tok))
	require.NoError(t, resp.Body.Close())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.DashboardURL+"/api/v5/listeners", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+tok.Token)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck // тело прочитано
	var list []struct {
		ID     string `json:"id"`
		Enable bool   `json:"enable"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&list))
	out := map[string]bool{}
	for _, l := range list {
		out[l.ID] = l.Enable
	}
	return out
}

// Идентичность — CN сертификата: идентификатор клиента из CONNECT брокер
// заменяет им (peer_cert_as_clientid), и устройство не публикует от имени
// чужого device_id, даже назвавшись им.
func TestBroker_ClientIDFromCertificate(t *testing.T) {
	t.Parallel()
	b := testkit.EMQX(t)
	own, foreign := uuid.New(), uuid.New()
	c, rc, err := connect(t, b.DialDevice(t, own.String()), foreign.String(), foreign.String(), nil, nil)
	require.NoError(t, err)
	require.Equal(t, byte(rcSuccess), rc)
	assert.Equal(t, byte(rcNotAuthorized), publishRC(t, c, "devices/"+foreign.String()+"/telemetry"),
		"публикация от имени device_id из CONNECT")
	assert.Contains(t, []byte{rcSuccess, rcNoSubscribers}, publishRC(t, c, "devices/"+own.String()+"/telemetry"),
		"публикация от имени CN сертификата")
}

// Результат задачи R0.3.3: чужой топик отклоняется брокером. Устройство
// публикует только в свои топики и подписывается только на свои команды
// (NFR-SEC-6, deploy/emqx/acl.conf).
func TestBroker_DeviceTopicsOnly(t *testing.T) {
	t.Parallel()
	b := testkit.EMQX(t)
	own, foreign := uuid.New(), uuid.New()
	c := device(t, b, own)

	for _, topic := range []string{"telemetry", "heartbeat", "commands/ack"} {
		rc := publishRC(t, c, "devices/"+own.String()+"/"+topic)
		assert.Contains(t, []byte{rcSuccess, rcNoSubscribers}, rc, "своя публикация %s принята", topic)
	}
	assert.Equal(t, byte(rcNotAuthorized), publishRC(t, c, "devices/"+foreign.String()+"/telemetry"),
		"публикация в чужой топик отклонена")
	assert.Equal(t, byte(rcNotAuthorized), publishRC(t, c, "devices/"+own.String()+"/commands"),
		"публикация команд себе отклонена: команды публикует платформа")
	assert.Equal(t, byte(rcGrantedQoS1), subscribeRC(t, c, "devices/"+own.String()+"/commands"))
	for _, filter := range []string{"devices/" + foreign.String() + "/commands", "devices/+/telemetry", "#"} {
		assert.Equal(t, byte(rcNotAuthorized), subscribeRC(t, c, filter), "подписка %s отклонена", filter)
	}
}

// Учётная запись сервиса на слушателе устройств не принимается (там нужен
// сертификат), на слушателе сервисов — принимается только с верным
// паролем.
func TestBroker_ServiceAccount(t *testing.T) {
	t.Parallel()
	b := testkit.EMQX(t)
	conn, err := dialTLS(t, b, b.ClientTLS())
	if err == nil {
		_, rc, err := connect(t, conn, "alveola-ingestion-x", b.ServiceUsername, []byte(b.ServicePassword), nil)
		assert.True(t, err != nil || rc != rcSuccess, "учётная запись сервиса на слушателе устройств")
	}
	plain := func() net.Conn {
		c, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", b.InternalAddr)
		require.NoError(t, err)
		return c
	}
	_, rc, err := connect(t, plain(), "alveola-ingestion-y", b.ServiceUsername, []byte("wrong"), nil)
	require.NoError(t, err)
	assert.Equal(t, byte(rcBadCredentials), rc, "неверный пароль сервиса")
	_, rc, err = connect(t, plain(), "alveola-ingestion-"+uuid.NewString()[:8], b.ServiceUsername, []byte(b.ServicePassword), nil)
	require.NoError(t, err)
	assert.Equal(t, byte(rcSuccess), rc)
}

// Подписчик конвейера приёма подписывается на телеметрию всех устройств
// только общей подпиской на слушателе сервисов и получает публикацию
// устройства; более широкий фильтр ему не разрешён. С R0.5.5 та же
// учётная запись подписывается и на признаки живости (Device Runtime).
func TestBroker_ServiceSharedSubscription(t *testing.T) {
	t.Parallel()
	b := testkit.EMQX(t)
	id := uuid.New()
	topic := "devices/" + id.String() + "/telemetry"
	received := make(chan *paho.Publish, 1)
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", b.InternalAddr)
	require.NoError(t, err)
	svc, rc, err := connect(t, conn, "alveola-ingestion-"+uuid.NewString()[:8], b.ServiceUsername,
		[]byte(b.ServicePassword), func(pr paho.PublishReceived) (bool, error) {
			if pr.Packet.Topic == topic {
				select {
				case received <- pr.Packet:
				default:
				}
			}
			return true, nil
		})
	require.NoError(t, err)
	require.Equal(t, byte(rcSuccess), rc)

	// Группа общей подписки уникальна для теста: в общей группе сообщение
	// получает один из её участников.
	group := "test-" + uuid.NewString()[:8]
	assert.Equal(t, byte(rcGrantedQoS1), subscribeRC(t, svc, "$share/"+group+"/devices/+/telemetry"))
	assert.Equal(t, byte(rcNotAuthorized), subscribeRC(t, svc, "devices/#"))
	assert.Equal(t, byte(rcGrantedQoS1), subscribeRC(t, svc, "$share/"+group+"/devices/+/heartbeat"))
	assert.Equal(t, byte(rcNotAuthorized), subscribeRC(t, svc, "$share/"+group+"/devices/+/commands"))

	assert.Equal(t, byte(rcSuccess), publishRC(t, device(t, b, id), topic))
	select {
	case msg := <-received:
		assert.Equal(t, topic, msg.Topic)
	case <-time.After(10 * time.Second):
		t.Fatal("подписчик не получил публикацию устройства")
	}
}

// Превышение частоты — ограничение (NFR-SEC-6; 06-data-contracts.md,
// раздел 2.3): брокер принимает от устройства не больше одного сообщения
// в секунду — следующие ждут, пока не восполнится ведро лимитера, а не
// теряются.
func TestBroker_DeviceRateLimited(t *testing.T) {
	t.Parallel()
	b := testkit.EMQX(t)
	id := uuid.New()
	c := device(t, b, id)
	topic := "devices/" + id.String() + "/telemetry"

	const n = 5
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	start := time.Now()
	for i := range n {
		resp, err := c.Publish(ctx, &paho.Publish{Topic: topic, QoS: 1, Payload: []byte(`{}`)})
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("публикация %d не подтверждена за 30 с: лимит остановил приём совсем", i)
		}
		require.NotNil(t, resp, "PUBACK %d: %v", i, err)
		assert.Contains(t, []byte{rcSuccess, rcNoSubscribers}, resp.ReasonCode)
	}
	elapsed := time.Since(start)
	assert.GreaterOrEqual(t, elapsed, time.Duration(n-2)*messagePeriod,
		"%d публикаций приняты за %v: ограничение частоты не действует", n, elapsed)
}
