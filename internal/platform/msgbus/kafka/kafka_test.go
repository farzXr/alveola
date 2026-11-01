package kafka

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/avro"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/schemareg"
)

func mustRecord(t *testing.T, s *sink, m outbox.Message) *kgo.Record {
	t.Helper()
	rec, err := s.record(t.Context(), m)
	require.NoError(t, err)
	return rec
}

// Заголовок tenant_id отсутствует у события без организации
// (06-data-contracts.md, раздел 3.0), traceparent — у события без трассы;
// остальные заголовки конверта есть всегда.
func TestSinkRecord_OptionalHeaders(t *testing.T) {
	t.Parallel()
	s := &sink{bus: &Bus{opts: Options{Producer: "alveola/1.0"}}}
	rec := mustRecord(t, s, outbox.Message{
		ID: uuid.Must(uuid.NewV7()), Key: "device-1", Kind: outbox.KindDomainEvent,
		Topic: "device.binding.changed.v1", EventType: "alveola.device.v1.DeviceBindingChanged",
		Payload: json.RawMessage(`{}`), CreatedAt: time.Now(),
	})
	keys := map[string]bool{}
	for _, h := range rec.Headers {
		keys[h.Key] = true
	}
	assert.Equal(t, map[string]bool{"event_id": true, "event_type": true, "producer": true}, keys)
}

// Запись адаптера разбирается обратно в то же событие.
func TestEventOf_RoundTrip(t *testing.T) {
	t.Parallel()
	s := &sink{bus: &Bus{opts: Options{Producer: "alveola"}}}
	m := outbox.Message{
		ID: uuid.Must(uuid.NewV7()), TenantID: uuid.New(), Key: "k", Kind: outbox.KindDomainEvent,
		Topic: "alerts.events.v1", EventType: "alveola.alert.v1.AlertTriggered",
		Payload:     json.RawMessage(`{"a":1}`),
		Traceparent: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		CreatedAt:   time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC),
	}
	ev, err := eventOf(mustRecord(t, s, m))
	require.NoError(t, err)
	assert.Equal(t, msgbus.Event{
		ID: m.ID, Topic: m.Topic, Type: m.EventType, TenantID: m.TenantID, Key: m.Key,
		Payload: m.Payload, OccurredAt: m.CreatedAt, Traceparent: m.Traceparent,
	}, ev)
}

// Нарушенный конверт — дефект SCHEMA_INVALID с идентификатором,
// выведенным из координат записи: один и тот же для повторного чтения.
func TestEventOf_BrokenEnvelope(t *testing.T) {
	t.Parallel()
	for name, headers := range map[string][]kgo.RecordHeader{
		"no event_id":       nil,
		"bad event_id":      {{Key: "event_id", Value: []byte("x")}},
		"bad tenant_id":     {{Key: "event_id", Value: []byte(uuid.NewString())}, {Key: "tenant_id", Value: []byte("y")}},
		"nil uuid event_id": {{Key: "event_id", Value: []byte(uuid.Nil.String())}},
	} {
		t.Run(name, func(t *testing.T) {
			rec := &kgo.Record{Topic: "t", Partition: 3, Offset: 42, Headers: headers}
			ev, err := eventOf(rec)
			require.Error(t, err)
			cls := msgbus.Classify(err)
			assert.True(t, cls.Defect)
			assert.Equal(t, msgbus.FailureSchemaInvalid, cls.Class)
			again, againErr := eventOf(rec)
			require.Error(t, againErr)
			assert.Equal(t, ev.ID, again.ID)
			assert.NotEqual(t, uuid.Nil, ev.ID)
		})
	}
}

// Отсрочка удваивается от MinBackoff и ограничена MaxBackoff.
func TestBackoff(t *testing.T) {
	t.Parallel()
	b := &Bus{opts: Options{}.withDefaults()}
	assert.Equal(t, time.Second, b.backoff(1))
	assert.Equal(t, 2*time.Second, b.backoff(2))
	assert.Equal(t, 16*time.Second, b.backoff(5))
	assert.Equal(t, 256*time.Second, b.backoff(9))
	assert.Equal(t, 5*time.Minute, b.backoff(10))
	assert.Equal(t, 5*time.Minute, b.backoff(25))
}

// Пароль принципала читается из его файла при каждом вызове; выйти за
// пределы каталога нельзя.
func TestFileCredentials(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notifications"), []byte("first\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(dir), "outside"), []byte("secret"), 0o600))
	creds := FileCredentials(dir)

	p, err := creds(t.Context(), "notifications")
	require.NoError(t, err)
	assert.Equal(t, "first", p)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notifications"), []byte("second"), 0o600))
	p, err = creds(t.Context(), "notifications")
	require.NoError(t, err)
	assert.Equal(t, "second", p, "новый пароль действует без перезапуска")

	_, err = creds(t.Context(), "gateway")
	require.Error(t, err)
	_, err = creds(t.Context(), "../outside")
	require.Error(t, err, "выход из каталога паролей")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "empty"), []byte(" \n"), 0o600))
	_, err = creds(t.Context(), "empty")
	require.Error(t, err)
}

// TLSConfig проверяет цепочку и имя брокера по CA из файла и перечитывает
// файл при его изменении: сертификат брокера, выпущенный новым CA,
// принимается после замены файла без пересоздания конфигурации.
func TestTLSConfig_VerifiesAndReloads(t *testing.T) {
	t.Parallel()
	oldCA, newCA := newCA(t, "old"), newCA(t, "new")
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	require.NoError(t, os.WriteFile(caFile, oldCA.pem, 0o600))
	cfg, err := TLSConfig(caFile)
	require.NoError(t, err)

	handshake := func(ca *testCA, dnsName, serverName string) error {
		t.Helper()
		return tlsHandshake(t, ca.issue(t, dnsName), cfg, serverName)
	}
	require.NoError(t, handshake(oldCA, "alveola-kafka-bootstrap.telemetry.svc", "alveola-kafka-bootstrap.telemetry.svc"))
	require.Error(t, handshake(oldCA, "other.svc", "alveola-kafka-bootstrap.telemetry.svc"), "чужое имя брокера")
	require.Error(t, handshake(newCA, "alveola-kafka-bootstrap.telemetry.svc", "alveola-kafka-bootstrap.telemetry.svc"),
		"сертификат неизвестного CA")
	// Адрес брокера — IP: SNI не передаётся, имя сверить не с чем.
	require.Error(t, handshake(oldCA, "alveola-kafka-bootstrap.telemetry.svc", "127.0.0.1"), "подключение по IP")

	// Обновление CA: файл содержит старый и новый сертификаты.
	bundle := append(append([]byte{}, oldCA.pem...), newCA.pem...)
	require.NoError(t, os.WriteFile(caFile, bundle, 0o600))
	future := time.Now().Add(time.Minute)
	require.NoError(t, os.Chtimes(caFile, future, future))
	require.NoError(t, handshake(newCA, "alveola-kafka-bootstrap.telemetry.svc", "alveola-kafka-bootstrap.telemetry.svc"))
	require.NoError(t, handshake(oldCA, "alveola-kafka-bootstrap.telemetry.svc", "alveola-kafka-bootstrap.telemetry.svc"))

	_, err = TLSConfig(filepath.Join(t.TempDir(), "missing.crt"))
	require.Error(t, err)
}

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newCA(t *testing.T, name string) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "cluster-ca-" + name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return &testCA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func (ca *testCA) issue(t *testing.T, dnsName string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: dnsName},
		DNSNames: []string{dnsName}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca.cert, &key.PublicKey, ca.key)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// tlsHandshake выполняет рукопожатие клиента с конфигурацией cfg и
// серверным именем serverName с сервером, предъявляющим cert.
func tlsHandshake(t *testing.T, cert tls.Certificate, cfg *tls.Config, serverName string) error {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ln.Close()) })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()                                 //nolint:errcheck // сервер теста: исход рукопожатия проверяет клиент
		_ = c.(*tls.Conn).HandshakeContext(t.Context()) //nolint:errcheck // исход проверяет клиент
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
	require.NoError(t, err)
	client := cfg.Clone()
	client.ServerName = serverName
	conn := tls.Client(raw, client)
	defer conn.Close() //nolint:errcheck // соединение теста
	return conn.HandshakeContext(ctx)
}

// fakeRegistry — реестр схем теста: тема → идентификатор, идентификатор →
// текст; errByID — отказ чтения схемы по идентификатору.
type fakeRegistry struct {
	ids     map[string]int32
	texts   map[int32]string
	errByID error
	lookups int
}

func (r *fakeRegistry) Lookup(_ context.Context, subject, text string) (int32, error) {
	r.lookups++
	id, ok := r.ids[subject]
	if !ok || r.texts[id] != text {
		return 0, schemareg.ErrNotFound
	}
	return id, nil
}

func (r *fakeRegistry) SchemaByID(_ context.Context, id int32) (string, error) {
	if r.errByID != nil {
		return "", r.errByID
	}
	text, ok := r.texts[id]
	if !ok {
		return "", &schemareg.Error{Status: 404, Code: 40403, Message: "No content"}
	}
	return text, nil
}

const (
	testSchemaV1 = `{"type":"record","name":"E","namespace":"t","fields":[{"name":"id","type":"string"},` +
		`{"name":"kind","type":{"type":"enum","name":"K","symbols":["UNKNOWN","A"],"default":"UNKNOWN"}}]}`
	testSchemaV2 = `{"type":"record","name":"E","namespace":"t","fields":[{"name":"id","type":"string"},` +
		`{"name":"kind","type":{"type":"enum","name":"K","symbols":["UNKNOWN","A","B"],"default":"UNKNOWN"}},` +
		`{"name":"note","type":["null","string"],"default":null}]}`
)

func testSchemas(t *testing.T) (*schemas, *fakeRegistry) {
	t.Helper()
	catalog, err := avro.Load(fstest.MapFS{"t.v1.avsc": {Data: []byte(testSchemaV1)}})
	require.NoError(t, err)
	reg := &fakeRegistry{
		ids:   map[string]int32{"t.v1-value": 5},
		texts: map[int32]string{5: testSchemaV1, 6: testSchemaV2},
	}
	return newSchemas(catalog, reg), reg
}

// С реестром тело записи — Avro в формате Confluent, заголовок schema_id —
// идентификатор схемы топика; чтение возвращает тот же JSON.
func TestSchemas_RecordAvroAndBack(t *testing.T) {
	t.Parallel()
	sc, reg := testSchemas(t)
	s := &sink{bus: &Bus{opts: Options{Producer: "alveola"}, schemas: sc}}
	m := outbox.Message{
		ID: uuid.Must(uuid.NewV7()), Key: "k", Kind: outbox.KindDomainEvent, Topic: "t.v1",
		EventType: "t.E", Payload: json.RawMessage(`{"id":"a","kind":"A"}`), CreatedAt: time.Now(),
	}
	rec := mustRecord(t, s, m)
	_ = mustRecord(t, s, m)
	assert.Equal(t, 1, reg.lookups, "идентификатор схемы кэшируется")
	id, _, framed := avro.Unframe(rec.Value)
	require.True(t, framed)
	assert.Equal(t, int32(5), id)
	headers := map[string]string{}
	for _, h := range rec.Headers {
		headers[h.Key] = string(h.Value)
	}
	assert.Equal(t, "5", headers["schema_id"])

	out, _, err := sc.decode(t.Context(), "t.v1", rec.Value)
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"a","kind":"A"}`, string(out))
}

// Запись по более новой схеме (идентификатор 6) читается схемой каталога:
// новый символ — UNKNOWN, новое поле отброшено.
func TestSchemas_DecodeNewerWriter(t *testing.T) {
	t.Parallel()
	sc, _ := testSchemas(t)
	v2, err := avro.Parse(testSchemaV2)
	require.NoError(t, err)
	body, err := v2.Encode([]byte(`{"id":"a","kind":"B","note":"n"}`))
	require.NoError(t, err)
	out, unknown, err := sc.decode(t.Context(), "t.v1", avro.Frame(6, body))
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"a","kind":"UNKNOWN"}`, string(out))
	assert.Equal(t, []string{"t.K"}, unknown, "замена символа — в счётчик потребителя")
}

func TestSchemas_Errors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sc, reg := testSchemas(t)

	_, _, err := sc.encode(ctx, "other.v1", []byte(`{}`))
	require.ErrorContains(t, err, "нет Avro-схемы в каталоге")
	_, _, err = sc.encode(ctx, "t.v1", []byte(`{"id":"a","kind":"Z"}`))
	require.ErrorContains(t, err, "не соответствует схеме")

	// JSON (dev, записи R2.2.2) передаётся как есть.
	out, _, err := sc.decode(ctx, "t.v1", []byte(`{"id":"a"}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"a"}`, string(out))

	// Неизвестный реестру идентификатор и мусор в теле — дефект.
	_, _, err = sc.decode(ctx, "t.v1", avro.Frame(99, []byte{1}))
	assert.True(t, msgbus.Classify(err).Defect, "неизвестный идентификатор схемы")
	assert.Equal(t, msgbus.FailureSchemaInvalid, msgbus.Classify(err).Class)
	_, _, err = sc.decode(ctx, "t.v1", avro.Frame(5, []byte{0x7f}))
	assert.True(t, msgbus.Classify(err).Defect, "тело не читается схемой")

	// Реестр недоступен — повтор, не дефект.
	sc2, reg2 := testSchemas(t)
	reg2.errByID = &schemareg.Error{Status: 503, Message: "unavailable"}
	_, _, err = sc2.decode(ctx, "t.v1", avro.Frame(5, []byte{2, 'a', 2}))
	require.Error(t, err)
	assert.False(t, msgbus.Classify(err).Defect)

	// Схема топика не зарегистрирована — запись не выполняется.
	delete(reg.ids, "t.v1-value")
	sc3 := newSchemas(sc.catalog, reg)
	_, _, err = sc3.encode(ctx, "t.v1", []byte(`{"id":"a","kind":"A"}`))
	require.ErrorContains(t, err, "не зарегистрирована в реестре")

	// Без реестра тело Avro не читается — дефект.
	var none *schemas
	_, _, err = none.decode(ctx, "t.v1", avro.Frame(5, []byte{2, 'a', 2}))
	assert.True(t, msgbus.Classify(err).Defect)
}
