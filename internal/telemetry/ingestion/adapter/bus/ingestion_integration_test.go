//go:build integration

package bus_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/eclipse/paho.golang/paho"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	devicemocks "alveola/internal/device/identity/port/mocks"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
	"alveola/internal/telemetry/ingestion/adapter/bus"
	"alveola/internal/telemetry/ingestion/adapter/chsink"
	ingestionmqtt "alveola/internal/telemetry/ingestion/adapter/mqtt"
	"alveola/internal/telemetry/ingestion/app/pipeline"
	"alveola/internal/telemetry/ingestion/app/validate"
	"alveola/internal/telemetry/ingestion/port"
	chmigrations "alveola/migrations/clickhouse"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// env — конвейер приёма целиком: брокер EMQX с конфигурацией deploy/emqx,
// подписчик MQTT, конвейер, шина поверх outbox и river, приёмник
// ClickHouse. Реестр устройств — мок порта Device Identity: модуль
// приёма видит устройства только через порт.
type env struct {
	db       testkit.PostgresDB
	broker   testkit.EMQXBroker
	ch       driver.Conn
	admin    *pgx.Conn
	devices  map[uuid.UUID]deviceport.ResolveDeviceResponse
	mu       sync.Mutex
	received []port.TelemetryValidated
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{
		db:      testkit.PostgresDatabase(t),
		broker:  testkit.EMQX(t),
		devices: map[uuid.UUID]deviceport.ResolveDeviceResponse{},
	}
	ctx := t.Context()

	chdb := testkit.ClickHouse(t)
	require.NoError(t, chmigrations.Run(ctx, chdb.Options(), chmigrations.CommandUp, &bytes.Buffer{}))
	var err error
	e.ch, err = clickhouse.Open(chdb.Options())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, e.ch.Close()) })
	e.admin, err = pgx.Connect(ctx, e.db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, e.admin.Close(context.Background())) })

	pool, closePool, err := pg.New(ctx, config.PG{DSN: config.Secret(e.db.AppDSN), MaxConns: 8})
	require.NoError(t, err)
	t.Cleanup(closePool)
	cipher, err := crypto.New(bytes.Repeat([]byte{7}, crypto.KeySize))
	require.NoError(t, err)
	clk := clock.System{}
	dlq, err := msgbus.NewFailedMessages(pool, cipher, clk, nil)
	require.NoError(t, err)
	b, err := inproc.New(pool, clk, inproc.Options{DeadLetters: dlq, FetchPollInterval: 100 * time.Millisecond,
		Outbox: outbox.PublisherOptions{Interval: 50 * time.Millisecond}})
	require.NoError(t, err)

	// Приёмник ClickHouse и наблюдатель за telemetry.validated — два
	// независимых потребителя одного топика.
	require.NoError(t, b.Subscribe(chsink.New(e.ch).Subscription()))
	require.NoError(t, b.Subscribe(msgbus.Subscription{
		Topic: port.TopicTelemetryValidated, Consumer: "test.validated",
		Handler: func(_ context.Context, ev msgbus.Event) error {
			v, err := msgbus.Decode[port.TelemetryValidated](ev)
			if err != nil {
				return err
			}
			e.mu.Lock()
			defer e.mu.Unlock()
			e.received = append(e.received, v)
			return nil
		},
	}))
	events, err := b.Publisher(outbox.Table("ingestion"))
	require.NoError(t, err)

	registry := devicemocks.NewDeviceRegistry(t)
	registry.EXPECT().ResolveDevice(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req deviceport.ResolveDeviceRequest) (deviceport.ResolveDeviceResponse, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			if r, ok := e.devices[req.DeviceID]; ok {
				return r, nil
			}
			return deviceport.ResolveDeviceResponse{Failure: deviceport.FailureDeviceUnknown, CacheTTLSeconds: 60}, nil
		}).Maybe()

	p, err := pipeline.New(ingestionmqtt.Decoder{}, validate.New(registry), pool, events, dlq, nil)
	require.NoError(t, err)
	src, err := ingestionmqtt.NewSource(config.MQTT{
		BrokerURL: e.broker.InternalURL,
		ClientID:  "alveola-ingestion-" + uuid.NewString(),
		Username:  e.broker.ServiceUsername,
		Password:  config.Secret(e.broker.ServicePassword),
	}, ingestionmqtt.Options{ShareGroup: "test-" + uuid.NewString()[:8]})
	require.NoError(t, err)
	consumer := bus.NewRawConsumer(src, p, bus.RetryPolicy{Initial: 50 * time.Millisecond, Max: time.Second}, nil)

	runCtx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); assert.NoError(t, b.Run(runCtx)) }()
	go func() { defer wg.Done(); assert.NoError(t, consumer.Run(runCtx)) }()
	t.Cleanup(func() { cancel(); wg.Wait() })
	// Подписка оформляется после подключения: ждём, пока брокер не
	// увидит подписчика (публикация до этого ушла бы в никуда).
	time.Sleep(2 * time.Second)
	return e
}

// bind делает устройство привязанным к организации в моке реестра.
func (e *env) bind(device, tenant uuid.UUID) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.devices[device] = deviceport.ResolveDeviceResponse{
		Valid: true, TenantID: tenant, RetentionDays: 14, BindingGeneration: 1, CacheTTLSeconds: 60,
	}
}

func (e *env) reject(device uuid.UUID, failure deviceport.FailureClass) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.devices[device] = deviceport.ResolveDeviceResponse{Failure: failure, CacheTTLSeconds: 60}
}

// publish публикует тело от имени устройства через слушатель устройств
// брокера (токен JWT, как у тестового устройства R0.3.10).
func (e *env) publish(t *testing.T, device uuid.UUID, body string) {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: []byte(e.broker.DeviceTokenSecret)},
		(&jose.SignerOptions{}).WithType("JWT"))
	require.NoError(t, err)
	tok, err := jwt.Signed(signer).Claims(jwt.Claims{Subject: device.String(),
		Expiry: jwt.NewNumericDate(time.Now().Add(time.Hour))}).Serialize()
	require.NoError(t, err)
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", e.broker.Addr)
	require.NoError(t, err)
	c := paho.NewClient(paho.ClientConfig{Conn: conn})
	ack, err := c.Connect(t.Context(), &paho.Connect{ClientID: device.String(), CleanStart: true, KeepAlive: 30,
		UsernameFlag: true, Username: device.String(), PasswordFlag: true, Password: []byte(tok)})
	require.NoError(t, err)
	require.Equal(t, byte(0), ack.ReasonCode)
	defer func() { assert.NoError(t, c.Disconnect(&paho.Disconnect{})) }()
	resp, err := c.Publish(t.Context(), &paho.Publish{
		Topic: "devices/" + device.String() + "/telemetry", QoS: 1, Payload: []byte(body),
	})
	require.NoError(t, err)
	require.Equal(t, byte(0), resp.ReasonCode, "брокер доставил публикацию подписчику")
}

func (e *env) validated(device uuid.UUID) (port.TelemetryValidated, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, v := range e.received {
		if v.DeviceID == device {
			return v, true
		}
	}
	return port.TelemetryValidated{}, false
}

func (e *env) readings(t *testing.T, device uuid.UUID) uint64 {
	t.Helper()
	var n uint64
	require.NoError(t, e.ch.QueryRow(t.Context(), `SELECT count() FROM readings WHERE device_id = ?`, device).Scan(&n))
	return n
}

func (e *env) deadLetters(t *testing.T, class string) int {
	t.Helper()
	var n int
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT count(*) FROM platform.failed_messages
		WHERE failure_class = $1 AND original_topic = 'telemetry.raw.v1' AND consumer_group = 'telemetry.ingestion'`,
		class).Scan(&n))
	return n
}

// Результат задачи R0.3.4: показание, опубликованное устройством в MQTT,
// проходит проверку принадлежности, получает индекс, публикуется в
// telemetry.validated и записывается в ClickHouse отдельным потребителем.
func TestIngestion_MQTTToClickHouseAndEvent(t *testing.T) {
	e := newEnv(t)
	device, tenant := uuid.New(), uuid.New()
	e.bind(device, tenant)
	before := time.Now()

	e.publish(t, device, `{"measured_at":1790845200000,"co2_ppm":1200,"temperature_c":22,"humidity_pct":50}`)

	require.Eventually(t, func() bool { return e.readings(t, device) == 1 }, 15*time.Second, 100*time.Millisecond,
		"показание видно в ClickHouse")
	v, ok := e.validated(device)
	require.True(t, ok, "событие telemetry.validated доставлено подписчику")
	assert.Equal(t, tenant, v.TenantID)
	assert.Nil(t, v.SiteID, "устройство нераспределено")
	assert.InDelta(t, 1200, v.CO2PPM, 0)
	assert.Equal(t, int32(125), v.AQI, "1200 ppm — середина [1000, 1400) → 125 (06, раздел 5.3)")
	assert.Equal(t, port.MetricCO2PPM, v.AQIDominantMetric)
	assert.Equal(t, int32(1), v.AQIFormulaVersion)
	assert.Equal(t, int32(14), v.RetentionDays)
	assert.False(t, v.ObservedAt.Before(before.Truncate(time.Millisecond)), "observed_at — время приёма")
	require.NotNil(t, v.MeasuredAt)
	assert.Equal(t, int64(1790845200000), v.MeasuredAt.UnixMilli(), "время устройства сохранено справочно")

	var aqi uint16
	var retention uint16
	require.NoError(t, e.ch.QueryRow(t.Context(),
		`SELECT aqi, retention_days FROM readings WHERE device_id = ?`, device).Scan(&aqi, &retention))
	assert.Equal(t, uint16(125), aqi)
	assert.Equal(t, uint16(14), retention)

	// Событие записано в исходящую таблицу конвейера с организацией и
	// ключом «организация + устройство» (NFR-SCAL-1).
	var key string
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT relation_key FROM ingestion.outbox WHERE tenant_id = $1`, tenant).Scan(&key))
	assert.Equal(t, tenant.String()+":"+device.String(), key)
}

// Дефектное тело — в очередь неразобранных SCHEMA_INVALID; неизвестное
// устройство — DEVICE_UNKNOWN; непривязанное — отбрасывается без очереди
// (штатное состояние, 06-data-contracts.md, раздел 3.8). Ни одно из них
// не попадает ни в ClickHouse, ни в telemetry.validated.
func TestIngestion_Rejections(t *testing.T) {
	e := newEnv(t)
	broken, unknown, unbound, valid := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	e.bind(broken, uuid.New())
	e.reject(unbound, deviceport.FailureDeviceUnbound)
	e.bind(valid, uuid.New())

	e.publish(t, broken, `{"co2_ppm":640}`)
	e.publish(t, unknown, `{"co2_ppm":640,"temperature_c":22,"humidity_pct":45}`)
	e.publish(t, unbound, `{"co2_ppm":640,"temperature_c":22,"humidity_pct":45}`)
	// Контрольное показание: когда оно записано, предыдущие уже
	// обработаны (общая подписка у теста своя, обработка — по порядку).
	e.publish(t, valid, `{"co2_ppm":640,"temperature_c":22,"humidity_pct":45}`)
	require.Eventually(t, func() bool { return e.readings(t, valid) == 1 }, 15*time.Second, 100*time.Millisecond)

	assert.Equal(t, 1, e.deadLetters(t, "SCHEMA_INVALID"), "дефектное тело — в очередь неразобранных")
	assert.Equal(t, 1, e.deadLetters(t, "DEVICE_UNKNOWN"), "неизвестное устройство — в очередь неразобранных")
	assert.Zero(t, e.deadLetters(t, "DEVICE_UNBOUND"), "непривязанное устройство — не дефект")
	for _, d := range []uuid.UUID{broken, unknown, unbound} {
		assert.Zero(t, e.readings(t, d))
		_, ok := e.validated(d)
		assert.False(t, ok)
	}

	// Тело в очереди — шифротекст (И-7), заголовки — топик MQTT.
	var headers []byte
	require.NoError(t, e.admin.QueryRow(t.Context(), `
		SELECT original_headers FROM platform.failed_messages WHERE failure_class = 'SCHEMA_INVALID'`).Scan(&headers))
	var h map[string]string
	require.NoError(t, json.Unmarshal(headers, &h))
	assert.Equal(t, "devices/"+broken.String()+"/telemetry", h["mqtt_topic"])
	assert.NotEmpty(t, h["received_at"])
}
