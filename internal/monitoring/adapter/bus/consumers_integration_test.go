//go:build integration

package bus_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/monitoring/adapter/bus"
	"alveola/internal/monitoring/adapter/repo"
	"alveola/internal/monitoring/app/alerts"
	"alveola/internal/monitoring/app/rules"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
	ingestionport "alveola/internal/telemetry/ingestion/port"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// env — модуль monitoring на работающей шине. Входящие события
// (device.binding.changed, telemetry.validated) публикуются через
// исходящую таблицу-образец testkit.outbox — тем же путём, каким их
// публикуют модули-производители; события тревог собирает наблюдатель
// alerts.events.
type env struct {
	// metrics — реестр Prometheus метрик модуля (R0.3.8).
	metrics *prometheus.Registry
	pool    *pg.Pool
	admin   *pgx.Conn
	in      msgbus.Publisher
	mu      sync.Mutex
	alerted []msgbus.Event
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := t.Context()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(ctx, config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 8})
	require.NoError(t, err)
	t.Cleanup(closePool)
	admin, err := pgx.Connect(ctx, db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })

	cipher, err := crypto.New(bytes.Repeat([]byte{9}, crypto.KeySize))
	require.NoError(t, err)
	clk := clock.System{}
	dlq, err := msgbus.NewFailedMessages(pool, cipher, clk, nil)
	require.NoError(t, err)
	b, err := inproc.New(pool, clk, inproc.Options{DeadLetters: dlq, FetchPollInterval: 100 * time.Millisecond,
		Outbox: outbox.PublisherOptions{Interval: 50 * time.Millisecond}})
	require.NoError(t, err)

	reg := prometheus.NewRegistry()
	exp, err := otelprom.New(otelprom.WithRegisterer(reg))
	require.NoError(t, err)
	e := &env{pool: pool, admin: admin, metrics: reg}
	events, err := b.Publisher(outbox.Table("rules"))
	require.NoError(t, err)
	r := repo.New()
	consumers, err := bus.New(alerts.New(pool, r, r, r, events, clk), rules.New(pool, r), clk,
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(exp)))
	require.NoError(t, err)
	for _, s := range consumers.Subscriptions() {
		require.NoError(t, b.Subscribe(s))
	}
	require.NoError(t, b.Subscribe(msgbus.Subscription{
		Topic: port.TopicAlertEvents, Consumer: "test.alerts",
		Handler: func(_ context.Context, ev msgbus.Event) error {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.alerted = append(e.alerted, ev)
			return nil
		},
	}))
	e.in, err = b.Publisher(outbox.Table("testkit"))
	require.NoError(t, err)

	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); assert.NoError(t, b.Run(runCtx)) }()
	t.Cleanup(func() { cancel(); <-done })
	return e
}

// publish записывает входящее событие организации tenant в testkit.outbox.
func (e *env) publish(t *testing.T, tenant uuid.UUID, topic, typ, key string, body any) {
	t.Helper()
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		return e.in.Publish(t.Context(), tx, msgbus.Event{
			Topic: topic, Type: typ, TenantID: tenant, Key: key, Payload: payload,
		})
	}))
}

func (e *env) bind(t *testing.T, tenant, device uuid.UUID) {
	t.Helper()
	e.publish(t, tenant, deviceport.TopicDeviceBindingChanged, deviceport.EventTypeDeviceBindingChanged,
		device.String(), deviceport.DeviceBindingChanged{
			DeviceID: device, ChangeKind: deviceport.BindingBound, CurrentTenantID: &tenant,
			BindingGeneration: 1, ChangedAt: msgbus.At(time.Now()),
		})
}

func (e *env) reading(t *testing.T, tenant, device uuid.UUID, co2 float32, buffered bool) {
	t.Helper()
	e.readingAt(t, tenant, device, co2, buffered, time.Now())
}

// readingAt — показание с моментом приёма observed (received_at).
func (e *env) readingAt(t *testing.T, tenant, device uuid.UUID, co2 float32, buffered bool, observed time.Time) {
	t.Helper()
	e.publish(t, tenant, ingestionport.TopicTelemetryValidated, ingestionport.EventTypeTelemetryValidated,
		msgbus.PartitionKey(tenant, device), ingestionport.TelemetryValidated{
			TenantID: tenant, DeviceID: device, ObservedAt: msgbus.At(observed),
			CO2PPM: co2, TemperatureC: 22, HumidityPct: 50, AQI: 100,
			AQIDominantMetric: ingestionport.MetricCO2PPM, AQIFormulaVersion: 1, RetentionDays: 14,
			Buffered: buffered,
		})
}

// count выполняет запрос подсчёта в контексте организации tenant.
func (e *env) count(t *testing.T, tenant uuid.UUID, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), query, args...).Scan(&n)
	}))
	return n
}

func (e *env) alertEvents() []msgbus.Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]msgbus.Event(nil), e.alerted...)
}

// Результат задачи R0.3.5: показание выше порога жёстко заданного
// правила создаёт тревогу и событие AlertTriggered в alerts.events через
// rules.outbox; показание ниже порога — нет.
func TestMonitoring_ThresholdBreachCreatesAlertAndEvent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device, quiet := uuid.New(), uuid.New(), uuid.New()

	e.bind(t, tenant, device)
	e.bind(t, tenant, quiet)
	require.Eventually(t, func() bool {
		return e.count(t, tenant, `SELECT count(*) FROM rules.rules`) == 2
	}, 10*time.Second, 100*time.Millisecond, "правило заведено каждому привязанному устройству")
	rule := rules.SkeletonRule(tenant, device)

	e.reading(t, tenant, quiet, 800, false)
	e.reading(t, tenant, device, 1200, false)
	require.Eventually(t, func() bool { return len(e.alertEvents()) == 1 }, 10*time.Second, 100*time.Millisecond,
		"AlertTriggered доставлен потребителю alerts.events")

	ev := e.alertEvents()[0]
	assert.Equal(t, port.EventTypeAlertTriggered, ev.Type)
	assert.Equal(t, tenant, ev.TenantID)
	body, err := msgbus.Decode[port.AlertTriggeredEvent](ev)
	require.NoError(t, err)
	assert.Equal(t, ev.Key, body.AlertID.String(), "ключ события — alert_id (06, раздел 3)")
	assert.Equal(t, tenant, body.TenantID)
	assert.Positive(t, body.Seq)
	p := body.Payload
	assert.Equal(t, device, p.DeviceID)
	require.NotNil(t, p.RuleID)
	assert.Equal(t, rule.ID, *p.RuleID)
	assert.Equal(t, port.AlertKindThresholdBreach, p.Kind)
	assert.Equal(t, port.SeverityWarning, p.Severity)
	require.NotNil(t, p.Metric)
	assert.Equal(t, port.MetricCO2PPM, *p.Metric)
	require.NotNil(t, p.Value)
	assert.InDelta(t, 1200, *p.Value, 0)
	require.NotNil(t, p.Threshold)
	assert.InDelta(t, 1000, *p.Threshold, 0)
	assert.Equal(t, tenant.String()+":"+device.String()+":"+rule.ID.String()+":THRESHOLD_BREACH", p.DedupKey)
	assert.Zero(t, p.RepeatIndex)
	assert.Nil(t, p.SiteID)

	// Тревога в rules.alerts — та же, что в событии; alert_id присвоен
	// здесь (FR-22c).
	var (
		state, kind string
		seq         int64
	)
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT state, kind, seq FROM rules.alerts WHERE alert_id = $1`,
			body.AlertID).Scan(&state, &kind, &seq)
	}))
	assert.Equal(t, "FIRING", state)
	assert.Equal(t, "THRESHOLD_BREACH", kind)
	assert.Equal(t, body.Seq, seq)
	assert.Zero(t, e.count(t, tenant, `SELECT count(*) FROM rules.alerts WHERE device_id = $1`, quiet),
		"показание ниже порога тревоги не даёт")
	assert.Zero(t, e.count(t, tenant, `SELECT count(*) FROM rules.rule_eval_state WHERE device_id = $1`, quiet),
		"фаза NORMAL не хранится")
	assert.Equal(t, 1, e.count(t, tenant, `
		SELECT count(*) FROM rules.rule_eval_state WHERE device_id = $1 AND phase = 'FIRING'`, device))
}

// Продолжающееся нарушение не создаёт второй тревоги и второго события
// (FR-22a); показание из буфера устройства не порождает тревогу (BR-22).
func TestMonitoring_NoDuplicateAndBufferedIgnored(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device, buffered := uuid.New(), uuid.New(), uuid.New()
	e.bind(t, tenant, device)
	e.bind(t, tenant, buffered)
	require.Eventually(t, func() bool {
		return e.count(t, tenant, `SELECT count(*) FROM rules.rules`) == 2
	}, 10*time.Second, 100*time.Millisecond)

	e.reading(t, tenant, buffered, 3000, true)
	e.reading(t, tenant, device, 1200, false)
	e.reading(t, tenant, device, 1500, false)
	require.Eventually(t, func() bool { return len(e.alertEvents()) >= 1 }, 10*time.Second, 100*time.Millisecond)
	// Обработку второго показания дожидаемся по журналу доставок шины.
	require.Eventually(t, func() bool {
		var pending int
		require.NoError(t, e.admin.QueryRow(t.Context(), `
			SELECT count(*) FROM platform.bus_deliveries
			WHERE consumer = 'monitoring.readings' AND status = 'PENDING'`).Scan(&pending))
		return pending == 0
	}, 10*time.Second, 100*time.Millisecond)

	assert.Len(t, e.alertEvents(), 1, "одна тревога на продолжающееся нарушение")
	assert.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.alerts`))
	assert.Zero(t, e.count(t, tenant, `SELECT count(*) FROM rules.alerts WHERE device_id = $1`, buffered),
		"показание из буфера тревогу не порождает")
}

// Тревоги и правила одной организации не видны другой (RLS); событие
// с организацией тела, отличной от заголовка, — дефект: в очередь
// неразобранных без оценки.
func TestMonitoring_TenantIsolation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenantA, tenantB, device := uuid.New(), uuid.New(), uuid.New()
	e.bind(t, tenantA, device)
	require.Eventually(t, func() bool {
		return e.count(t, tenantA, `SELECT count(*) FROM rules.rules`) == 1
	}, 10*time.Second, 100*time.Millisecond)
	e.reading(t, tenantA, device, 1200, false)
	require.Eventually(t, func() bool { return len(e.alertEvents()) == 1 }, 10*time.Second, 100*time.Millisecond)

	assert.Zero(t, e.count(t, tenantB, `SELECT count(*) FROM rules.rules`))
	assert.Zero(t, e.count(t, tenantB, `SELECT count(*) FROM rules.alerts`))

	// Тело говорит «tenant-A», заголовок — «tenant-B».
	payload, err := json.Marshal(ingestionport.TelemetryValidated{TenantID: tenantA, DeviceID: device,
		ObservedAt: msgbus.At(time.Now()), CO2PPM: 2000, RetentionDays: 14})
	require.NoError(t, err)
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenantB, func(tx pgx.Tx) error {
		return e.in.Publish(t.Context(), tx, msgbus.Event{Topic: ingestionport.TopicTelemetryValidated,
			Type: ingestionport.EventTypeTelemetryValidated, TenantID: tenantB,
			Key: msgbus.PartitionKey(tenantB, device), Payload: payload})
	}))
	require.Eventually(t, func() bool {
		var n int
		require.NoError(t, e.admin.QueryRow(t.Context(), `
			SELECT count(*) FROM platform.failed_messages
			WHERE consumer_group = 'monitoring.readings' AND failure_class = 'SCHEMA_INVALID'`).Scan(&n))
		return n == 1
	}, 10*time.Second, 100*time.Millisecond, "событие с расхождением организаций — дефект")
}

// latency — гистограмма alveola_pipeline_alert_latency_seconds из реестра
// Prometheus; nil — наблюдений ещё не было.
func (e *env) latency(t *testing.T) *dto.Histogram {
	t.Helper()
	families, err := e.metrics.Gather()
	require.NoError(t, err)
	for _, f := range families {
		if f.GetName() == "alveola_pipeline_alert_latency_seconds" {
			require.Equal(t, dto.MetricType_HISTOGRAM, f.GetType())
			require.Len(t, f.GetMetric(), 1, "меток с неограниченным числом значений нет")
			return f.GetMetric()[0].GetHistogram()
		}
	}
	return nil
}

// Результат задачи R0.3.8: фиксация тревоги даёт одно наблюдение
// сквозной задержки от received_at (observed_at) показания; показание,
// не создавшее тревоги (продолжение нарушения), наблюдения не даёт.
// Корзины — вокруг 4 и 5 с (NFR-PERF-1).
func TestMonitoring_AlertLatencyHistogram(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device := uuid.New(), uuid.New()
	e.bind(t, tenant, device)
	require.Eventually(t, func() bool {
		return e.count(t, tenant, `SELECT count(*) FROM rules.rules`) == 1
	}, 10*time.Second, 100*time.Millisecond)
	assert.Nil(t, e.latency(t), "без тревог наблюдений нет")

	// Показание принято 3 с назад: задержка до фиксации — не меньше 3 с.
	start := time.Now()
	e.readingAt(t, tenant, device, 1200, false, start.Add(-3*time.Second))
	require.Eventually(t, func() bool { return len(e.alertEvents()) == 1 }, 10*time.Second, 100*time.Millisecond)
	elapsed := time.Since(start)
	var h *dto.Histogram
	require.Eventually(t, func() bool { h = e.latency(t); return h != nil }, 5*time.Second, 50*time.Millisecond)
	assert.Equal(t, uint64(1), h.GetSampleCount())
	assert.GreaterOrEqual(t, h.GetSampleSum(), 3.0)
	assert.LessOrEqual(t, h.GetSampleSum(), 3.0+elapsed.Seconds())
	var bounds []float64
	for _, b := range h.GetBucket() {
		bounds = append(bounds, b.GetUpperBound())
	}
	assert.Contains(t, bounds, 4.0, "граница внутренней цели P95")
	assert.Contains(t, bounds, 5.0, "граница внешнего обещания P95")

	e.reading(t, tenant, device, 1500, false)
	require.Eventually(t, func() bool {
		var pending int
		require.NoError(t, e.admin.QueryRow(t.Context(), `
			SELECT count(*) FROM platform.bus_deliveries
			WHERE consumer = 'monitoring.readings' AND status = 'PENDING'`).Scan(&pending))
		return pending == 0
	}, 10*time.Second, 100*time.Millisecond)
	assert.Equal(t, uint64(1), e.latency(t).GetSampleCount(), "продолжение нарушения тревоги не создаёт")
}
