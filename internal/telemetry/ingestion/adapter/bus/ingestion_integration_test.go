//go:build integration

package bus_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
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
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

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
	"alveola/internal/telemetry/ingestion/adapter/brokerauthz"
	"alveola/internal/telemetry/ingestion/adapter/bus"
	"alveola/internal/telemetry/ingestion/adapter/cache"
	"alveola/internal/telemetry/ingestion/adapter/chsink"
	ingestionmqtt "alveola/internal/telemetry/ingestion/adapter/mqtt"
	"alveola/internal/telemetry/ingestion/app/pipeline"
	"alveola/internal/telemetry/ingestion/app/validate"
	"alveola/internal/telemetry/ingestion/port"
	chmigrations "alveola/migrations/clickhouse"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// env — конвейер приёма целиком: брокер EMQX с конфигурацией deploy/emqx
// и авторизационным hook приложения (R0.6.1), подписчик MQTT, конвейер с
// кэшем разрешения в Redis и его инвалидацией по device.binding.changed
// (R0.6.3), шина поверх outbox и river, приёмник ClickHouse. Реестр
// устройств — мок порта Device Identity: модуль приёма видит устройства
// только через порт; hook и конвейер спрашивают один и тот же реестр
// через один кэш. Метрики — в памяти (reader).
type env struct {
	db       testkit.PostgresDB
	broker   testkit.EMQXBroker
	ch       driver.Conn
	admin    *pgx.Conn
	pool     *pg.Pool
	cipher   *crypto.Cipher
	reader   *sdkmetric.ManualReader
	bindings msgbus.Publisher
	position *cache.Position
	devices  map[uuid.UUID]deviceport.ResolveDeviceResponse
	// resolves — число вызовов ResolveDevice по устройству.
	resolves map[uuid.UUID]int
	mu       sync.Mutex
	received []port.TelemetryValidated
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{
		db:       testkit.PostgresDatabase(t),
		broker:   testkit.EMQX(t),
		reader:   sdkmetric.NewManualReader(),
		devices:  map[uuid.UUID]deviceport.ResolveDeviceResponse{},
		resolves: map[uuid.UUID]int{},
	}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(e.reader))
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
	e.pool = pool
	e.cipher, err = crypto.New(bytes.Repeat([]byte{7}, crypto.KeySize))
	require.NoError(t, err)
	clk := clock.System{}
	dlq, err := msgbus.NewFailedMessages(pool, e.cipher, clk, nil)
	require.NoError(t, err)
	b, err := inproc.New(pool, clk, inproc.Options{DeadLetters: dlq, FetchPollInterval: 100 * time.Millisecond,
		Outbox: outbox.PublisherOptions{Interval: 50 * time.Millisecond}})
	require.NoError(t, err)

	// Приёмник ClickHouse и наблюдатель за telemetry.validated — два
	// независимых потребителя одного топика.
	sink, err := chsink.New(e.ch, clk, mp)
	require.NoError(t, err)
	require.NoError(t, b.Subscribe(sink.Subscription()))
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
	// События смены привязки тест пишет в devices.outbox, как модуль
	// device/identity; кэш разрешения сбрасывает подписчик конвейера.
	e.bindings, err = b.Publisher(outbox.Table("devices"))
	require.NoError(t, err)
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	resolutions := cache.NewResolutions(rdb)
	require.NoError(t, b.Subscribe(bus.NewBindings(resolutions).Subscription()))

	registry := devicemocks.NewDeviceRegistry(t)
	registry.EXPECT().ResolveDevice(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req deviceport.ResolveDeviceRequest) (deviceport.ResolveDeviceResponse, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.resolves[req.DeviceID]++
			if r, ok := e.devices[req.DeviceID]; ok {
				return r, nil
			}
			return deviceport.ResolveDeviceResponse{Failure: deviceport.FailureDeviceUnknown, CacheTTLSeconds: 60}, nil
		}).Maybe()

	validator, err := validate.New(registry, validate.Options{Cache: resolutions, MeterProvider: mp})
	require.NoError(t, err)
	p, err := pipeline.New(ingestionmqtt.Decoder{}, validator, pool, events, dlq, nil, mp)
	require.NoError(t, err)
	e.position, err = cache.NewPosition(rdb, mp, nil)
	require.NoError(t, err)
	p.WithPosition(e.position)
	hook, err := brokerauthz.New(validator, nil, nil)
	require.NoError(t, err)
	e.broker.Authorize(t, hook)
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
func (e *env) bind(device, tenant uuid.UUID) { e.bindGen(device, tenant, 1, 60) }

// bindGen — привязка с номером привязки и сроком кэширования результата.
func (e *env) bindGen(device, tenant uuid.UUID, generation int64, ttlSeconds int32) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.devices[device] = deviceport.ResolveDeviceResponse{
		Valid: true, TenantID: tenant, RetentionDays: 14, BindingGeneration: generation, CacheTTLSeconds: ttlSeconds,
	}
}

// resolved — сколько раз конвейер и hook спрашивали реестр об устройстве.
func (e *env) resolved(device uuid.UUID) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.resolves[device]
}

// bindingChanged публикует device.binding.changed, как модуль
// device/identity: запись в devices.outbox, доставка — шиной.
func (e *env) bindingChanged(t *testing.T, ev deviceport.DeviceBindingChanged, tenant uuid.UUID) {
	t.Helper()
	payload, err := json.Marshal(ev)
	require.NoError(t, err)
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		return e.bindings.Publish(t.Context(), tx, msgbus.Event{
			Topic: deviceport.TopicDeviceBindingChanged, Type: deviceport.EventTypeDeviceBindingChanged,
			TenantID: tenant, Key: ev.DeviceID.String(), Payload: payload,
		})
	}))
}

// brokerAccepted — счётчик правила брокера telemetry_received
// (deploy/emqx/emqx.conf): публикации показаний, принятые брокером.
func (e *env) brokerAccepted(t *testing.T) int64 {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		e.broker.DashboardURL+"/api/v5/prometheus/data_integration", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	m := regexp.MustCompile(`(?m)^emqx_rule_matched\{id="telemetry_received"\} (\d+)$`).FindSubmatch(body)
	require.NotNil(t, m, "метрика правила telemetry_received на брокере")
	n, err := strconv.ParseInt(string(m[1]), 10, 64)
	require.NoError(t, err)
	return n
}

// histogram — точки гистограммы name из метрик конвейера.
func (e *env) histogram(t *testing.T, name string) []metricdata.HistogramDataPoint[float64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, e.reader.Collect(t.Context(), &rm))
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == name {
				h, ok := m.Data.(metricdata.Histogram[float64])
				require.True(t, ok, name)
				return h.DataPoints
			}
		}
	}
	return nil
}

// within — число наблюдений гистограммы не больше границы le (граница
// обязана быть одной из корзин).
func within(t *testing.T, p metricdata.HistogramDataPoint[float64], le float64) uint64 {
	t.Helper()
	var n uint64
	for i, b := range p.Bounds {
		n += p.BucketCounts[i]
		if b == le {
			return n
		}
	}
	t.Fatalf("нет корзины %v", le)
	return 0
}

func (e *env) reject(device uuid.UUID, failure deviceport.FailureClass) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.devices[device] = deviceport.ResolveDeviceResponse{Failure: failure, CacheTTLSeconds: 60}
}

// publish публикует тело от имени устройства через слушатель устройств
// брокера (токен JWT, как у тестового устройства R0.3.10) и ждёт, что
// брокер её принял.
func (e *env) publish(t *testing.T, device uuid.UUID, body string) {
	t.Helper()
	require.Equal(t, byte(0), e.publishCode(t, device, body), "брокер доставил публикацию подписчику")
}

// publishCode публикует тело и возвращает код причины PUBACK: 0 —
// принято, 0x87 — отклонено авторизацией брокера.
func (e *env) publishCode(t *testing.T, device uuid.UUID, body string) byte {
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
	if resp == nil {
		// paho возвращает ошибку вместе с ответом, если код причины —
		// отказ; без ответа — сбой соединения.
		require.NoError(t, err)
	}
	return resp.ReasonCode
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
	assert.Equal(t, int32(2), v.AQIFormulaVersion, "показание после вступления версии 2 методики (R0.6.2)")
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
// устройство — DEVICE_UNKNOWN; непривязанное устройство и устройство
// приостановленной организации — штатные состояния: их публикацию
// отклоняет брокер по ответу hook (0x87), и до конвейера и очереди они
// не доходят (06-data-contracts.md, раздел 3.8; NFR-REL-2). Ни одно из
// них не попадает ни в ClickHouse, ни в telemetry.validated.
func TestIngestion_Rejections(t *testing.T) {
	e := newEnv(t)
	broken, unknown, unbound, suspended, valid := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	e.bind(broken, uuid.New())
	e.reject(unbound, deviceport.FailureDeviceUnbound)
	e.reject(suspended, deviceport.FailureTenantSuspended)
	e.bind(valid, uuid.New())

	e.publish(t, broken, `{"co2_ppm":640}`)
	e.publish(t, unknown, `{"co2_ppm":640,"temperature_c":22,"humidity_pct":45}`)
	assert.Equal(t, byte(0x87), e.publishCode(t, unbound, `{"co2_ppm":640,"temperature_c":22,"humidity_pct":45}`),
		"непривязанное устройство отклонено брокером")
	assert.Equal(t, byte(0x87), e.publishCode(t, suspended, `{"co2_ppm":640,"temperature_c":22,"humidity_pct":45}`),
		"устройство приостановленной организации отклонено брокером")
	// Контрольное показание: когда оно записано, предыдущие уже
	// обработаны (общая подписка у теста своя, обработка — по порядку).
	e.publish(t, valid, `{"co2_ppm":640,"temperature_c":22,"humidity_pct":45}`)
	require.Eventually(t, func() bool { return e.readings(t, valid) == 1 }, 15*time.Second, 100*time.Millisecond)

	assert.Equal(t, 1, e.deadLetters(t, "SCHEMA_INVALID"), "дефектное тело — в очередь неразобранных")
	assert.Equal(t, 1, e.deadLetters(t, "DEVICE_UNKNOWN"), "неизвестное устройство — в очередь неразобранных")
	assert.Zero(t, e.deadLetters(t, "DEVICE_UNBOUND"), "непривязанное устройство — не дефект")
	assert.Zero(t, e.deadLetters(t, "TENANT_SUSPENDED"), "приостановленная организация — не дефект")
	for _, d := range []uuid.UUID{broken, unknown, unbound, suspended} {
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

// TC-NFR-REL2-01 (US-402): намеренно невалидное сообщение телеметрии
// попадает в очередь неразобранных (на R0 — platform.failed_messages,
// на R2 — telemetry.raw.dlq.v1) и не теряется: тело сохранено целиком и
// расшифровывается в исходное, класс отказа — SCHEMA_INVALID, повтор
// бессмыслен (replayable = false), брокер подтвердил публикацию (приём
// продолжается, а не встаёт на дефектном сообщении).
func TestIngestion_TC_NFR_REL2_01_InvalidMessageToDeadLetters(t *testing.T) {
	e := newEnv(t)
	tenant := uuid.New()
	bodies := map[string]string{
		"нет обязательного поля": `{"co2_ppm":640,"temperature_c":22}`,
		"CO₂ вне диапазона":      `{"co2_ppm":-5,"temperature_c":22,"humidity_pct":45}`,
		"температура вне":        `{"co2_ppm":640,"temperature_c":120,"humidity_pct":45}`,
		"влажность вне":          `{"co2_ppm":640,"temperature_c":22,"humidity_pct":101}`,
		"не JSON":                `co2=640`,
		"тип поля":               `{"co2_ppm":"много","temperature_c":22,"humidity_pct":45}`,
		"больше 2 КиБ":           `{"co2_ppm":640,"temperature_c":22,"humidity_pct":45,"pad":"` + strings.Repeat("x", 2100) + `"}`,
	}
	devices := map[string]uuid.UUID{}
	for name, body := range bodies {
		d := uuid.New()
		devices[name] = d
		e.bind(d, tenant)
		e.publish(t, d, body)
	}
	valid := uuid.New()
	e.bind(valid, tenant)
	e.publish(t, valid, `{"co2_ppm":640,"temperature_c":22,"humidity_pct":45}`)
	require.Eventually(t, func() bool { return e.readings(t, valid) == 1 }, 15*time.Second, 100*time.Millisecond,
		"приём продолжается после дефектных сообщений")

	for name, d := range devices {
		var (
			id         uuid.UUID
			key        []byte
			payload    []byte
			class, msg string
			replayable bool
		)
		require.NoError(t, e.admin.QueryRow(t.Context(), `
			SELECT id, original_key, original_payload, failure_class, failure_message, replayable
			FROM platform.failed_messages
			WHERE original_topic = 'telemetry.raw.v1' AND original_key = $1`, []byte(d.String())).
			Scan(&id, &key, &payload, &class, &msg, &replayable), name)
		assert.Equal(t, "SCHEMA_INVALID", class, name)
		assert.False(t, replayable, "%s: дефект данных не переигрывается", name)
		plain, err := e.cipher.Open(payload, id[:])
		require.NoError(t, err, name)
		assert.Equal(t, bodies[name], string(plain), "%s: тело сохранено без изменений", name)
		assert.NotContains(t, msg, "640", "%s: значений показаний в тексте отказа нет", name)
		assert.Zero(t, e.readings(t, d), name)
		_, ok := e.validated(d)
		assert.False(t, ok, name)
	}
}

// US-401 (FR-18): показание привязанного устройства записано и доступно
// для расчёта AQI в течение целевой задержки (07-slo-catalog.md):
// обработка конвейером до telemetry.validated — P95 ≤ 1 с (раздел 10),
// от приёма брокером до подтверждённой записи в ClickHouse — ≤ 3 с
// (раздел 11: запись P95 ≤ 2 с). Устройство публикует с частотой выше
// наименьшего интервала FR-18 (10 с) — раз в секунду, на пределе
// брокера, — и ни одно показание не теряется. Реестр спрошен один раз:
// остальные разрешения — из кэша (коэффициент попаданий, раздел 10).
func TestIngestion_US401_RecordedWithinTargetLatency(t *testing.T) {
	e := newEnv(t)
	device, tenant := uuid.New(), uuid.New()
	e.bind(device, tenant)
	const n = 8
	for i := range n {
		e.publish(t, device, fmt.Sprintf(`{"co2_ppm":%d,"temperature_c":22,"humidity_pct":45}`, 600+i))
		time.Sleep(1100 * time.Millisecond) // предел брокера — 1 сообщение/с на устройство
	}
	require.Eventually(t, func() bool { return e.readings(t, device) == n }, 15*time.Second, 100*time.Millisecond,
		"все показания записаны")

	assert.Equal(t, 1, e.resolved(device), "реестр спрошен один раз, остальное — кэш")

	var validated *metricdata.HistogramDataPoint[float64]
	for _, p := range e.histogram(t, "alveola_ingestion_process") {
		if v, ok := p.Attributes.Value("result"); ok && v.AsString() == "validated" {
			validated = &p
		}
	}
	require.NotNil(t, validated, "гистограмма обработки конвейером")
	assert.Equal(t, uint64(n), validated.Count)
	assert.Equal(t, uint64(n), within(t, *validated, 1), "обработка — не дольше 1 с")

	stored := e.histogram(t, chsink.StoreLatencyMetric)
	require.Len(t, stored, 1)
	assert.Equal(t, uint64(n), stored[0].Count)
	assert.Equal(t, uint64(n), within(t, stored[0], 3), "запись в ClickHouse — не позже 3 с от приёма")
}

// FR-18, верхняя граница интервала: показания, разделённые промежутком
// дольше срока записи кэша (интервал 3600 с против 60 с), принимаются —
// по истечении срока разрешение перечитывается из реестра, а не
// отвергается и не берётся из устаревшей записи. Срок здесь — 1 с.
func TestIngestion_FR18_LongIntervalRereadsRegistry(t *testing.T) {
	e := newEnv(t)
	device, tenant := uuid.New(), uuid.New()
	e.bindGen(device, tenant, 1, 1)

	e.publish(t, device, `{"co2_ppm":610,"temperature_c":22,"humidity_pct":45}`)
	require.Eventually(t, func() bool { return e.readings(t, device) == 1 }, 15*time.Second, 100*time.Millisecond)
	assert.Equal(t, 1, e.resolved(device))

	time.Sleep(1500 * time.Millisecond)
	e.publish(t, device, `{"co2_ppm":620,"temperature_c":22,"humidity_pct":45}`)
	require.Eventually(t, func() bool { return e.readings(t, device) == 2 }, 15*time.Second, 100*time.Millisecond)
	assert.Equal(t, 2, e.resolved(device), "срок записи истёк — разрешение перечитано")
}

// Кэш разрешения следует за сменой привязки (10b/04, 10b/05): пока
// событие не пришло, запись действует до срока (60 с); событие
// device.binding.changed сбрасывает её и оставляет маркер с номером
// привязки, и следующее сообщение разрешается заново — отвязанное
// устройство отклоняется брокером, привязанное к другой организации
// записывается ей, а не прежней (NFR-SEC-2).
func TestIngestion_BindingChangeInvalidatesCache(t *testing.T) {
	e := newEnv(t)
	device, tenantA, tenantB := uuid.New(), uuid.New(), uuid.New()
	e.bindGen(device, tenantA, 1, 60)
	body := `{"co2_ppm":640,"temperature_c":22,"humidity_pct":45}`

	e.publish(t, device, body)
	require.Eventually(t, func() bool { return e.readings(t, device) == 1 }, 15*time.Second, 100*time.Millisecond)

	// Отвязка в реестре без события: запись кэша ещё действует.
	e.reject(device, deviceport.FailureDeviceUnbound)
	e.mu.Lock()
	unbound := e.devices[device]
	unbound.BindingGeneration = 2
	e.devices[device] = unbound
	e.mu.Unlock()
	time.Sleep(1100 * time.Millisecond)
	assert.Equal(t, byte(0), e.publishCode(t, device, body), "без события действует запись кэша")

	// Событие UNBOUND с номером 2 — запись сброшена, брокер отклоняет.
	e.bindingChanged(t, deviceport.DeviceBindingChanged{DeviceID: device, ChangeKind: deviceport.BindingUnbound,
		PreviousTenantID: &tenantA, BindingGeneration: 2, ChangedAt: msgbus.At(time.Now())}, tenantA)
	require.Eventually(t, func() bool {
		time.Sleep(1100 * time.Millisecond)
		return e.publishCode(t, device, body) == 0x87
	}, 20*time.Second, 100*time.Millisecond, "после события отвязки брокер отклоняет")

	// Привязка к другой организации (номер 3): показание — организации B.
	e.bindGen(device, tenantB, 3, 60)
	e.bindingChanged(t, deviceport.DeviceBindingChanged{DeviceID: device, ChangeKind: deviceport.BindingBound,
		CurrentTenantID: &tenantB, BindingGeneration: 3, ChangedAt: msgbus.At(time.Now())}, tenantB)
	require.Eventually(t, func() bool {
		time.Sleep(1100 * time.Millisecond)
		return e.publishCode(t, device, `{"co2_ppm":700,"temperature_c":22,"humidity_pct":45}`) == 0
	}, 20*time.Second, 100*time.Millisecond, "после события привязки публикация принята")
	require.Eventually(t, func() bool {
		var n uint64
		return e.ch.QueryRow(t.Context(), `SELECT count() FROM readings WHERE device_id = ? AND tenant_id = ?`,
			device, tenantB).Scan(&n) == nil && n >= 1
	}, 15*time.Second, 100*time.Millisecond, "показание записано организации B")
	var leaked uint64
	require.NoError(t, e.ch.QueryRow(t.Context(),
		`SELECT count() FROM readings WHERE device_id = ? AND tenant_id = ? AND co2_ppm = 700`, device, tenantA).Scan(&leaked))
	assert.Zero(t, leaked, "прежняя организация показаний новой не получила")
}

// US-403 (NFR-REL-1, TC-NFR-REL1-01 в объёме тестового контура): число
// показаний, принятых брокером (счётчик правила telemetry_received), и
// прирост позиции конвейера во внутренней шине совпадают — расхождение
// 0 при пороге 0,01 %. В поток входят и дефектные сообщения (позиция
// продвигается и при передаче в очередь неразобранных), а публикации,
// отклонённые брокером (организация приостановлена), не считаются ни
// там, ни там. Срабатывание оповещения при расхождении проверяют
// модульные тесты правил (make lint-alerts).
func TestIngestion_US403_BrokerAcceptedEqualsBusPosition(t *testing.T) {
	e := newEnv(t)
	tenant := uuid.New()
	devices := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	for _, d := range devices {
		e.bind(d, tenant)
	}
	broken, unknown, suspended := uuid.New(), uuid.New(), uuid.New()
	e.bind(broken, tenant)
	e.reject(suspended, deviceport.FailureTenantSuspended)

	accepted0 := e.brokerAccepted(t)
	position0, err := e.position.Value(t.Context())
	require.NoError(t, err)

	const perDevice = 3
	for i := range perDevice {
		for _, d := range devices {
			e.publish(t, d, fmt.Sprintf(`{"co2_ppm":%d,"temperature_c":22,"humidity_pct":45}`, 600+i))
		}
		time.Sleep(1100 * time.Millisecond)
	}
	e.publish(t, broken, `{"co2_ppm":640}`)
	e.publish(t, unknown, `{"co2_ppm":640,"temperature_c":22,"humidity_pct":45}`)
	assert.Equal(t, byte(0x87), e.publishCode(t, suspended, `{"co2_ppm":640,"temperature_c":22,"humidity_pct":45}`))

	want := int64(len(devices)*perDevice + 2)
	require.Eventually(t, func() bool {
		p, err := e.position.Value(t.Context())
		return err == nil && p-position0 == want
	}, 20*time.Second, 100*time.Millisecond, "позиция в шине продвинулась на каждое принятое сообщение")
	for _, d := range devices {
		assert.Equal(t, uint64(perDevice), e.readings(t, d))
	}
	accepted := e.brokerAccepted(t) - accepted0
	position, err := e.position.Value(t.Context())
	require.NoError(t, err)
	assert.Equal(t, want, accepted, "брокер принял все публикации, кроме отклонённой")
	assert.Equal(t, accepted, position-position0, "расхождение «принято брокером ↔ позиция в шине» — 0")

	// Позиция отдаётся метрикой alveola_ingestion_bus_position (значение
	// кластера из Redis) — её и сверяет правило AL-INGEST-LOSS.
	var rm metricdata.ResourceMetrics
	require.NoError(t, e.reader.Collect(t.Context(), &rm))
	var exported int64 = -1
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == cache.PositionMetric {
				sum, ok := m.Data.(metricdata.Sum[int64])
				require.True(t, ok)
				require.True(t, sum.IsMonotonic, "счётчик")
				exported = sum.DataPoints[0].Value
			}
		}
	}
	assert.Equal(t, position, exported)
}
