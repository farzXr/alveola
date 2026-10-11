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

	runtimeport "alveola/internal/device/runtime/port"
	"alveola/internal/monitoring/adapter/bus"
	"alveola/internal/monitoring/adapter/repo"
	"alveola/internal/monitoring/app/alerts"
	"alveola/internal/monitoring/domain"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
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
// (telemetry.validated) публикуются через исходящую таблицу-образец
// testkit.outbox — тем же путём, каким их публикуют модули-производители;
// события тревог собирает наблюдатель alerts.events. Правила заводятся
// записью в rules.rules тем же репозиторием, что у CreateRule (R0.7.1).
type env struct {
	// metrics — реестр Prometheus метрик модуля (R0.3.8).
	metrics *prometheus.Registry
	pool    *pg.Pool
	admin   *pgx.Conn
	in      msgbus.Publisher
	// svc — жизненный цикл тревог модуля (подтверждение — R0.7.7).
	svc     *alerts.Service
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
	e.svc = alerts.New(alerts.Deps{Pool: pool, Rules: r, States: r, Alerts: r, Events: events, Clock: clk})
	consumers, err := bus.New(e.svc, clk, sdkmetric.NewMeterProvider(sdkmetric.WithReader(exp)))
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

// rule заводит устройству device организации tenant правило
// «CO₂ > 1000 ppm» с срабатыванием на первом показании.
func (e *env) rule(t *testing.T, tenant, device uuid.UUID) domain.Rule {
	t.Helper()
	return e.ruleOf(t, tenant, device, domain.MetricCO2PPM, domain.OperatorGT, 1000)
}

// ruleOf заводит правило «metric op value» со срабатыванием на первом
// показании.
func (e *env) ruleOf(t *testing.T, tenant, device uuid.UUID, metric domain.Metric, op domain.Operator, value float64) domain.Rule {
	t.Helper()
	return e.ruleWith(t, tenant, device, metric, op, value, 0)
}

// ruleWith заводит правило «metric op value» с выдержкой forDuration.
func (e *env) ruleWith(t *testing.T, tenant, device uuid.UUID, metric domain.Metric, op domain.Operator, value float64,
	forDuration time.Duration) domain.Rule {
	t.Helper()
	id, err := uuid.NewV7()
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	r := domain.Rule{ID: id, TenantID: tenant, Scope: domain.ScopeDevice, DeviceID: device,
		Metric: metric, Operator: op, Value: value, ForDuration: forDuration,
		RepeatInterval: domain.DefaultRepeatInterval, Severity: domain.SeverityWarning, Enabled: true,
		CreatedAt: now, UpdatedAt: now}
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		return repo.New().InsertRule(t.Context(), tx, r)
	}))
	return r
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

// Результат задачи R0.3.5: показание выше порога правила создаёт
// тревогу и событие AlertTriggered в alerts.events через rules.outbox;
// показание ниже порога — нет.
func TestMonitoring_ThresholdBreachCreatesAlertAndEvent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device, quiet := uuid.New(), uuid.New(), uuid.New()

	rule := e.rule(t, tenant, device)
	e.rule(t, tenant, quiet)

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
	e.rule(t, tenant, device)
	e.rule(t, tenant, buffered)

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
	e.rule(t, tenantA, device)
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
	e.rule(t, tenant, device)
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

// R0.7.2: значение float32 события сравнивается и сохраняется десятичным
// числом устройства. Правило «температура ≥ 22.4» срабатывает на
// показании 22.4 (с хвостом 22.399999618530273 оно бы не сработало), и в
// тревоге и событии значение — 22.4.
func TestMonitoring_Float32ReadingMatchesDecimalThreshold(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device := uuid.New(), uuid.New()
	e.ruleOf(t, tenant, device, domain.MetricTemperatureC, domain.OperatorGTE, 22.4)
	e.publish(t, tenant, ingestionport.TopicTelemetryValidated, ingestionport.EventTypeTelemetryValidated,
		msgbus.PartitionKey(tenant, device), ingestionport.TelemetryValidated{
			TenantID: tenant, DeviceID: device, ObservedAt: msgbus.At(time.Now()),
			CO2PPM: 600, TemperatureC: 22.4, HumidityPct: 45.55, AQI: 20,
			AQIDominantMetric: ingestionport.MetricTemperatureC, AQIFormulaVersion: 2, RetentionDays: 14,
		})
	require.Eventually(t, func() bool { return len(e.alertEvents()) == 1 }, 10*time.Second, 100*time.Millisecond,
		"22.4 ≥ 22.4")
	body, err := msgbus.Decode[port.AlertTriggeredEvent](e.alertEvents()[0])
	require.NoError(t, err)
	require.NotNil(t, body.Payload.Value)
	assert.Equal(t, 22.4, *body.Payload.Value, "значение без хвоста float32")
	var value float64
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT value FROM rules.alerts WHERE alert_id = $1`, body.AlertID).Scan(&value)
	}))
	assert.Equal(t, 22.4, value)
}

// waitReadings ждёт, пока потребитель monitoring.readings обработает n
// показаний (у базы теста — свой журнал доставок шины). Ожидание «нет
// PENDING» не годится: доставка показания появляется после записи в
// outbox с задержкой публикатора, и пустой журнал — ещё не «обработано».
func (e *env) waitReadings(t *testing.T, n int) {
	t.Helper()
	require.Eventually(t, func() bool {
		var done int
		require.NoError(t, e.admin.QueryRow(t.Context(), `
			SELECT count(*) FROM platform.bus_deliveries
			WHERE consumer = 'monitoring.readings' AND status = 'PROCESSED'`).Scan(&done))
		return done >= n
	}, 20*time.Second, 100*time.Millisecond)
}

// US-503: «Given значение держится выше порога 10 минут при интервале
// опроса 30 секунд, When обработаны все 20 показаний, Then создана ровно
// одна тревога». Выдержка 60 с (FR-21a): тревога — на третьем показании
// (непрерывное нарушение 60 с), дальше — та же тревога, без новых
// событий (FR-22a; TC-FR22a-01). Периодичность напоминаний — R0.7.4.
func TestMonitoring_US503_OneAlertForSustainedBreach(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device := uuid.New(), uuid.New()
	e.ruleWith(t, tenant, device, domain.MetricCO2PPM, domain.OperatorGT, 1000, time.Minute)
	start := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	for i := range 20 {
		e.readingAt(t, tenant, device, float32(1100+i*10), false, start.Add(time.Duration(i)*30*time.Second))
	}
	e.waitReadings(t, 20)
	require.Eventually(t, func() bool { return len(e.alertEvents()) >= 1 }, 10*time.Second, 100*time.Millisecond)
	assert.Len(t, e.alertEvents(), 1, "одно событие AlertTriggered на продолжающуюся проблему")
	assert.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.alerts`), "ровно одна тревога")
	body, err := msgbus.Decode[port.AlertTriggeredEvent](e.alertEvents()[0])
	require.NoError(t, err)
	require.NotNil(t, body.Payload.Value)
	assert.InDelta(t, 1120, *body.Payload.Value, 0, "тревога — на третьем показании: выдержка 60 с при интервале 30 с")
}

// FR-21a: отсчёт выдержки сбрасывается при возврате в норму — «10 минут
// с перерывами» не «10 минут подряд»: нарушение, норма, нарушение — без
// тревоги, пока нарушение не продлится выдержку непрерывно.
func TestMonitoring_ForDurationResetsOnNormalReading(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device := uuid.New(), uuid.New()
	e.ruleWith(t, tenant, device, domain.MetricCO2PPM, domain.OperatorGT, 1000, time.Minute)
	start := time.Now().Add(-5 * time.Minute).Truncate(time.Second)
	for i, co2 := range []float32{1200, 1200, 900, 1200, 1200} {
		e.readingAt(t, tenant, device, co2, false, start.Add(time.Duration(i)*30*time.Second))
	}
	e.waitReadings(t, 5)
	assert.Empty(t, e.alertEvents(), "непрерывного нарушения 60 с не было")
	e.readingAt(t, tenant, device, 1200, false, start.Add(5*30*time.Second))
	require.Eventually(t, func() bool { return len(e.alertEvents()) == 1 }, 10*time.Second, 100*time.Millisecond,
		"60 с непрерывно — тревога")
}

// Открытая тревога не дублируется и тогда, когда состояние оценки
// потеряно (решение Decide — молчаливое обновление, 10c/10): автомат
// снова подтверждает нарушение, но новой тревоги и нового события нет.
func TestMonitoring_OpenAlertNotDuplicatedAfterStateLoss(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device := uuid.New(), uuid.New()
	e.rule(t, tenant, device)
	e.reading(t, tenant, device, 1200, false)
	require.Eventually(t, func() bool { return len(e.alertEvents()) == 1 }, 10*time.Second, 100*time.Millisecond)
	_, err := e.admin.Exec(t.Context(), `DELETE FROM rules.rule_eval_state WHERE device_id = $1`, device)
	require.NoError(t, err)
	e.reading(t, tenant, device, 1300, false)
	e.waitReadings(t, 2)
	assert.Len(t, e.alertEvents(), 1, "события нет")
	assert.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.alerts`), "тревога одна")
	assert.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.rule_eval_state WHERE phase = 'FIRING'`),
		"автомат снова в FIRING")
}

// eventsOf — события тревог типа typ по порядку получения.
func (e *env) eventsOf(typ string) []msgbus.Event {
	var out []msgbus.Event
	for _, ev := range e.alertEvents() {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

// hysteresisRule — правило «CO₂ > 1000 ppm» с гистерезисом 950 и
// выдержкой 60 с.
func (e *env) hysteresisRule(t *testing.T, tenant, device uuid.UUID) {
	t.Helper()
	h := 950.0
	now := time.Now().UTC().Truncate(time.Microsecond)
	r := domain.Rule{ID: uuid.Must(uuid.NewV7()), TenantID: tenant, Scope: domain.ScopeDevice, DeviceID: device,
		Metric: domain.MetricCO2PPM, Operator: domain.OperatorGT, Value: 1000, Hysteresis: &h, ForDuration: time.Minute,
		RepeatInterval: domain.DefaultRepeatInterval, Severity: domain.SeverityWarning, Enabled: true,
		CreatedAt: now, UpdatedAt: now}
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		return repo.New().InsertRule(t.Context(), tx, r)
	}))
}

// US-504: «Given значение колеблется вокруг порога в пределах
// гистерезиса, When обработаны показания, Then новых тревог не создаётся;
// When значение устойчиво ниже гистерезиса в течение for_duration, Then
// тревога переходит в RESOLVED». Правило > 1000, гистерезис 950, выдержка
// 60 с, показания раз в 30 с: тревога — после 60 с выше порога;
// колебания 960…1040 (TC-FR22a-02) и прерванный возврат (900, затем 1010)
// её не закрывают и новой не создают; 60 с не выше 950 — RESOLVED с
// основанием RECOVERY_CONFIRMED и AlertStateChanged (SYSTEM); новое
// нарушение после закрытия — новая тревога с новым идентификатором
// (TC-FR22a-03: индекс ключа подавления частичный).
func TestMonitoring_US504_HysteresisAndAutoResolve(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device := uuid.New(), uuid.New()
	e.hysteresisRule(t, tenant, device)
	start := time.Now().Add(-30 * time.Minute).Truncate(time.Second)
	n := 0
	feed := func(values ...float32) {
		for _, v := range values {
			e.readingAt(t, tenant, device, v, false, start.Add(time.Duration(n)*30*time.Second))
			n++
		}
		e.waitReadings(t, n)
	}
	feed(1100, 1100, 1100)
	require.Eventually(t, func() bool { return len(e.eventsOf(port.EventTypeAlertTriggered)) == 1 },
		10*time.Second, 100*time.Millisecond, "60 с выше порога — тревога")
	first, err := msgbus.Decode[port.AlertTriggeredEvent](e.eventsOf(port.EventTypeAlertTriggered)[0])
	require.NoError(t, err)

	// Отрицательные проверки — по базе: показания обработаны (feed ждёт),
	// а событие, если бы оно было, могло ещё не дойти до наблюдателя.
	feed(960, 1040, 970, 1030, 990, 1010)
	assert.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.alerts`), "колебания — новых тревог нет")
	assert.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.alerts WHERE state = 'FIRING'`), "и закрытия нет")

	feed(900, 1010, 900, 900)
	assert.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.alerts WHERE state = 'FIRING'`),
		"возврат прерван — отсчёт сначала, 30 с мало")
	feed(900)
	require.Eventually(t, func() bool { return len(e.eventsOf(port.EventTypeAlertStateChanged)) == 1 },
		10*time.Second, 100*time.Millisecond, "60 с не выше гистерезиса — закрыта")
	closed, err := msgbus.Decode[port.AlertStateChangedEvent](e.eventsOf(port.EventTypeAlertStateChanged)[0])
	require.NoError(t, err)
	assert.Equal(t, first.AlertID, closed.AlertID)
	assert.Equal(t, "RESOLVED", closed.Payload.State)
	require.NotNil(t, closed.Payload.Resolution)
	assert.Equal(t, "RECOVERY_CONFIRMED", *closed.Payload.Resolution)
	assert.Equal(t, "SYSTEM", closed.Payload.ActorType)
	assert.Greater(t, closed.Seq, first.Seq)
	assert.Zero(t, e.count(t, tenant, `SELECT count(*) FROM rules.rule_eval_state`), "автомат в NORMAL")

	feed(1100, 1100, 1100)
	require.Eventually(t, func() bool { return len(e.eventsOf(port.EventTypeAlertTriggered)) == 2 },
		10*time.Second, 100*time.Millisecond, "новое нарушение после закрытия — новая тревога")
	second, err := msgbus.Decode[port.AlertTriggeredEvent](e.eventsOf(port.EventTypeAlertTriggered)[1])
	require.NoError(t, err)
	assert.NotEqual(t, first.AlertID, second.AlertID)
	assert.Equal(t, 2, e.count(t, tenant, `SELECT count(*) FROM rules.alerts`))
}

// TC-FR22b-01: значение между порогом и гистерезисом НЕ закрывает
// подтверждённую тревогу — сколько бы ни держалось; закрывает только
// возврат за гистерезис (ACKNOWLEDGED → RESOLVED).
func TestMonitoring_TC_FR22b_01_BetweenThresholdAndHysteresisKeepsAcknowledged(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device := uuid.New(), uuid.New()
	e.hysteresisRule(t, tenant, device)
	start := time.Now().Add(-30 * time.Minute).Truncate(time.Second)
	n := 0
	feed := func(values ...float32) {
		for _, v := range values {
			e.readingAt(t, tenant, device, v, false, start.Add(time.Duration(n)*30*time.Second))
			n++
		}
		e.waitReadings(t, n)
	}
	feed(1100, 1100, 1100)
	require.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.alerts WHERE state = 'FIRING'`))
	_, err := e.admin.Exec(t.Context(), `
		UPDATE rules.alerts SET state = 'ACKNOWLEDGED', acknowledged_at = now(), acknowledged_by_user_id = $2
		WHERE device_id = $1`, device, uuid.New())
	require.NoError(t, err)

	feed(980, 980, 980, 980, 980, 980)
	assert.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.alerts WHERE state = 'ACKNOWLEDGED'`),
		"между порогом и гистерезисом — не возврат")
	feed(940, 940, 940)
	require.Eventually(t, func() bool {
		return e.count(t, tenant, `SELECT count(*) FROM rules.alerts WHERE state = 'RESOLVED'
			AND resolution = 'RECOVERY_CONFIRMED' AND acknowledged_at IS NOT NULL`) == 1
	}, 10*time.Second, 100*time.Millisecond, "ACKNOWLEDGED → RESOLVED, подтверждение сохранено")
}

// status публикует смену состояния связи устройства (device.status.changed),
// как Device Runtime (R0.5.5).
func (e *env) status(t *testing.T, tenant, device uuid.UUID, st runtimeport.ConnectivityState, reason runtimeport.StatusReason) {
	t.Helper()
	now := time.Now()
	e.publish(t, tenant, runtimeport.TopicDeviceStatusChanged, runtimeport.EventTypeDeviceStatusChanged,
		msgbus.PartitionKey(tenant, device), runtimeport.DeviceStatusChanged{
			TenantID: tenant, DeviceID: device, Status: st, Reason: reason,
			LastSeenAt: msgbus.At(now.Add(-85 * time.Second)), ChangedAt: msgbus.At(now),
		})
}

// waitStatuses ждёт, пока потребитель monitoring.statuses обработает n
// событий.
func (e *env) waitStatuses(t *testing.T, n int) {
	t.Helper()
	require.Eventually(t, func() bool {
		var done int
		require.NoError(t, e.admin.QueryRow(t.Context(), `
			SELECT count(*) FROM platform.bus_deliveries
			WHERE consumer = 'monitoring.statuses' AND status = 'PROCESSED'`).Scan(&done))
		return done >= n
	}, 20*time.Second, 100*time.Millisecond)
}

// US-505: «Given устройство не присылает признак живости дольше порога
// ожидания, When обход индекса присутствия фиксирует истечение порога,
// Then создана тревога с собственным alert_id, которую можно
// подтвердить». По событию OFFLINE / HEARTBEAT_TIMEOUT — тревога
// DEVICE_OFFLINE без правила, метрики и значения, с ключом подавления с
// пустым сегментом правила и событием AlertTriggered; повтор события
// второй тревоги не даёт (засев индекса присутствия повторяет события);
// тревога подтверждается; RECONNECT закрывает её (DEVICE_ONLINE), повтор
// RECONNECT ничего не меняет; новая потеря связи — новая тревога.
func TestMonitoring_US505_OfflineAlertLifecycle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device := uuid.New(), uuid.New()
	e.status(t, tenant, device, runtimeport.StateOffline, runtimeport.ReasonHeartbeatTimeout)
	e.status(t, tenant, device, runtimeport.StateOffline, runtimeport.ReasonHeartbeatTimeout)
	e.waitStatuses(t, 2)
	assert.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.alerts`), "повтор события — одна тревога")
	require.Eventually(t, func() bool { return len(e.eventsOf(port.EventTypeAlertTriggered)) == 1 },
		10*time.Second, 100*time.Millisecond)
	ev, err := msgbus.Decode[port.AlertTriggeredEvent](e.eventsOf(port.EventTypeAlertTriggered)[0])
	require.NoError(t, err)
	assert.Equal(t, port.AlertKindDeviceOffline, ev.Payload.Kind)
	assert.Nil(t, ev.Payload.RuleID, "у тревоги о потере связи нет правила")
	assert.Nil(t, ev.Payload.Metric)
	assert.Nil(t, ev.Payload.Value)
	assert.Equal(t, tenant.String()+":"+device.String()+"::DEVICE_OFFLINE", ev.Payload.DedupKey)
	assert.Equal(t, byte(7), byte(ev.AlertID.Version()), "собственный alert_id, присвоенный M&R")
	require.NotNil(t, ev.Payload.OfflineReason)
	assert.Equal(t, "HEARTBEAT_TIMEOUT", *ev.Payload.OfflineReason)

	acked, err := e.svc.AcknowledgeAlert(t.Context(), port.AcknowledgeAlertRequest{AlertID: ev.AlertID, TenantID: tenant,
		AcknowledgedByUserID: uuid.New()})
	require.NoError(t, err, "тревогу о потере связи можно подтвердить")
	assert.Equal(t, port.AlertStateAcknowledged, acked.Alert.State)

	e.status(t, tenant, device, runtimeport.StateOnline, runtimeport.ReasonReconnect)
	e.status(t, tenant, device, runtimeport.StateOnline, runtimeport.ReasonReconnect)
	e.waitStatuses(t, 4)
	assert.Equal(t, 1, e.count(t, tenant, `
		SELECT count(*) FROM rules.alerts WHERE state = 'RESOLVED' AND resolution = 'DEVICE_ONLINE'`))
	require.Eventually(t, func() bool { return len(e.eventsOf(port.EventTypeAlertStateChanged)) == 2 },
		10*time.Second, 100*time.Millisecond, "подтверждение и закрытие — два события; повтор RECONNECT — без события")

	e.status(t, tenant, device, runtimeport.StateOffline, runtimeport.ReasonHeartbeatTimeout)
	e.waitStatuses(t, 5)
	assert.Equal(t, 2, e.count(t, tenant, `SELECT count(*) FROM rules.alerts`), "новая потеря связи — новая тревога")
}

// R1.2.5 (FR-23, FR-19b): штатное отключение (OFFLINE / CLEAN_DISCONNECT)
// тревоги не создаёт; не вернувшееся к сроку устройство (OFFLINE /
// NOT_RETURNED_AFTER_MAINTENANCE) — тревога о потере связи с этой
// причиной в таблице, в событии AlertTriggered и в тревоге, прочитанной
// при подтверждении; возврат
// (RECONNECT) закрывает её. Открытую тревогу штатное отключение не
// закрывает.
func TestMonitoring_NotReturnedAfterMaintenance(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device, other := uuid.New(), uuid.New(), uuid.New()
	e.status(t, tenant, device, runtimeport.StateOffline, runtimeport.ReasonCleanDisconnect)
	e.waitStatuses(t, 1)
	assert.Equal(t, 0, e.count(t, tenant, `SELECT count(*) FROM rules.alerts`), "штатное отключение — без тревоги")

	e.status(t, tenant, device, runtimeport.StateOffline, runtimeport.ReasonNotReturnedAfterMaintenance)
	e.waitStatuses(t, 2)
	assert.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.alerts
		WHERE kind = 'DEVICE_OFFLINE' AND state = 'FIRING' AND offline_reason = 'NOT_RETURNED_AFTER_MAINTENANCE'`))
	require.Eventually(t, func() bool { return len(e.eventsOf(port.EventTypeAlertTriggered)) == 1 },
		10*time.Second, 100*time.Millisecond)
	ev, err := msgbus.Decode[port.AlertTriggeredEvent](e.eventsOf(port.EventTypeAlertTriggered)[0])
	require.NoError(t, err)
	assert.Equal(t, port.AlertKindDeviceOffline, ev.Payload.Kind)
	require.NotNil(t, ev.Payload.OfflineReason)
	assert.Equal(t, "NOT_RETURNED_AFTER_MAINTENANCE", *ev.Payload.OfflineReason)
	acked, err := e.svc.AcknowledgeAlert(t.Context(), port.AcknowledgeAlertRequest{AlertID: ev.AlertID, TenantID: tenant,
		AcknowledgedByUserID: uuid.New()})
	require.NoError(t, err)
	assert.Equal(t, port.OfflineNotReturned, acked.Alert.OfflineReason, "причина читается из таблицы")

	e.status(t, tenant, device, runtimeport.StateOnline, runtimeport.ReasonReconnect)
	e.waitStatuses(t, 3)
	assert.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.alerts WHERE state = 'RESOLVED' AND resolution = 'DEVICE_ONLINE'`))

	e.status(t, tenant, other, runtimeport.StateOffline, runtimeport.ReasonHeartbeatTimeout)
	e.status(t, tenant, other, runtimeport.StateOffline, runtimeport.ReasonCleanDisconnect)
	e.waitStatuses(t, 5)
	assert.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.alerts WHERE device_id = $1 AND state = 'FIRING'
		AND offline_reason = 'HEARTBEAT_TIMEOUT'`, other), "открытая тревога штатным отключением не закрывается")
}

// Отвязка устройства (OFFLINE / DEVICE_UNBOUND, 06, раздел 3.4) закрывает
// ВСЕ открытые тревоги устройства — о потере связи и по правилам — с
// основанием DEVICE_UNBOUND и сбрасывает состояние оценки его правил;
// тревоги другого устройства не трогаются. Событие с неизвестной
// причиной не создаёт и не закрывает.
func TestMonitoring_DeviceUnboundClosesAllDeviceAlerts(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device, other := uuid.New(), uuid.New(), uuid.New()
	e.rule(t, tenant, device)
	e.rule(t, tenant, other)
	e.reading(t, tenant, device, 1200, false)
	e.reading(t, tenant, other, 1200, false)
	e.waitReadings(t, 2)
	e.status(t, tenant, device, runtimeport.StateOffline, runtimeport.ReasonHeartbeatTimeout)
	e.status(t, tenant, device, runtimeport.StateUnknown, runtimeport.ReasonUnknown)
	e.waitStatuses(t, 2)
	require.Equal(t, 3, e.count(t, tenant, `SELECT count(*) FROM rules.alerts WHERE state = 'FIRING'`))

	e.status(t, tenant, device, runtimeport.StateOffline, runtimeport.ReasonDeviceUnbound)
	e.waitStatuses(t, 3)
	assert.Equal(t, 2, e.count(t, tenant, `
		SELECT count(*) FROM rules.alerts WHERE device_id = $1 AND state = 'RESOLVED' AND resolution = 'DEVICE_UNBOUND'`,
		device), "тревога по правилу и о потере связи")
	assert.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.alerts WHERE device_id = $1 AND state = 'FIRING'`,
		other), "другое устройство")
	assert.Zero(t, e.count(t, tenant, `SELECT count(*) FROM rules.rule_eval_state WHERE device_id = $1`, device),
		"состояние оценки сброшено")
}

// TC-FR22d-01 (US-506): ручное закрытие сбрасывает состояние оценки
// правила, и продолжающееся нарушение создаёт новую тревогу. Тревога по
// правилу закрывается основанием MANUAL с закрывшим и комментарием,
// AlertStateChanged несёт актора USER; строки состояния оценки нет.
// Следующее показание выше порога — новая тревога с новым
// идентификатором (без сброса автомат остался бы в фазе Firing, и
// перехода «нарушение подтверждено» не было бы). Тревогу о потере связи
// тоже можно закрыть вручную; повторное закрытие — Conflict, короткий
// комментарий — Invalid, тревога чужой организации — NotFound.
func TestMonitoring_TC_FR22d_01_ManualResolveResetsEvaluation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device, user := uuid.New(), uuid.New(), uuid.New()
	e.rule(t, tenant, device)
	e.reading(t, tenant, device, 1200, false)
	e.waitReadings(t, 1)
	require.Eventually(t, func() bool { return len(e.eventsOf(port.EventTypeAlertTriggered)) == 1 },
		10*time.Second, 100*time.Millisecond)
	first, err := msgbus.Decode[port.AlertTriggeredEvent](e.eventsOf(port.EventTypeAlertTriggered)[0])
	require.NoError(t, err)
	require.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.rule_eval_state`), "автомат в фазе Firing")

	_, err = e.svc.ResolveAlert(t.Context(), port.ResolveAlertRequest{AlertID: first.AlertID, TenantID: tenant,
		ResolvedByUserID: user, Comment: "ок"})
	require.True(t, apperr.Is(err, apperr.Invalid), "комментарий короче трёх символов: %v", err)
	_, err = e.svc.ResolveAlert(t.Context(), port.ResolveAlertRequest{AlertID: first.AlertID, TenantID: uuid.New(),
		ResolvedByUserID: user, Comment: "чужая организация"})
	require.True(t, apperr.Is(err, apperr.NotFound), "%v", err)

	resp, err := e.svc.ResolveAlert(t.Context(), port.ResolveAlertRequest{AlertID: first.AlertID, TenantID: tenant,
		ResolvedByUserID: user, Comment: "Датчик перенесён, помещение проветрено"})
	require.NoError(t, err)
	assert.Equal(t, port.AlertStateResolved, resp.Alert.State)
	assert.Equal(t, port.ResolutionManual, resp.Alert.Resolution)
	assert.Equal(t, user, resp.Alert.ResolvedBy)
	assert.Equal(t, "Датчик перенесён, помещение проветрено", resp.Alert.ResolutionComment)
	assert.Equal(t, 1, e.count(t, tenant, `
		SELECT count(*) FROM rules.alerts WHERE alert_id = $1 AND state = 'RESOLVED' AND resolution = 'MANUAL'
		  AND resolved_by_user_id = $2 AND resolution_comment = 'Датчик перенесён, помещение проветрено'`,
		first.AlertID, user))
	assert.Zero(t, e.count(t, tenant, `SELECT count(*) FROM rules.rule_eval_state`), "состояние оценки сброшено")
	require.Eventually(t, func() bool { return len(e.eventsOf(port.EventTypeAlertStateChanged)) == 1 },
		10*time.Second, 100*time.Millisecond)
	closed, err := msgbus.Decode[port.AlertStateChangedEvent](e.eventsOf(port.EventTypeAlertStateChanged)[0])
	require.NoError(t, err)
	assert.Equal(t, "RESOLVED", closed.Payload.State)
	require.NotNil(t, closed.Payload.Resolution)
	assert.Equal(t, "MANUAL", *closed.Payload.Resolution)
	assert.Equal(t, "USER", closed.Payload.ActorType)
	require.NotNil(t, closed.Payload.ActorID)
	assert.Equal(t, user, *closed.Payload.ActorID)

	_, err = e.svc.ResolveAlert(t.Context(), port.ResolveAlertRequest{AlertID: first.AlertID, TenantID: tenant,
		ResolvedByUserID: user, Comment: "повторное закрытие"})
	require.True(t, apperr.Is(err, apperr.Conflict), "%v", err)

	e.reading(t, tenant, device, 1200, false)
	e.waitReadings(t, 2)
	require.Eventually(t, func() bool { return len(e.eventsOf(port.EventTypeAlertTriggered)) == 2 },
		10*time.Second, 100*time.Millisecond, "продолжающееся нарушение после ручного закрытия — новая тревога")
	second, err := msgbus.Decode[port.AlertTriggeredEvent](e.eventsOf(port.EventTypeAlertTriggered)[1])
	require.NoError(t, err)
	assert.NotEqual(t, first.AlertID, second.AlertID)

	e.status(t, tenant, device, runtimeport.StateOffline, runtimeport.ReasonHeartbeatTimeout)
	e.waitStatuses(t, 1)
	var offline uuid.UUID
	require.NoError(t, e.pool.InTenantTx(t.Context(), tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT alert_id FROM rules.alerts WHERE kind = 'DEVICE_OFFLINE'`).Scan(&offline)
	}))
	resp, err = e.svc.ResolveAlert(t.Context(), port.ResolveAlertRequest{AlertID: offline, TenantID: tenant,
		ResolvedByUserID: user, Comment: "Устройство снято с объекта"})
	require.NoError(t, err)
	assert.Equal(t, port.ResolutionManual, resp.Alert.Resolution, "тревога о потере связи закрывается вручную")
}

// US-507, FR-22e (R1.6.2): отзыв сертификата без отвязки (OFFLINE,
// CERTIFICATE_REVOKED) закрывает открытые тревоги устройства — о потере
// связи и по правилу — основанием DEVICE_UNBOUND (10c/06, reasonPolicy) и
// сбрасывает состояние оценки; новой тревоги о потере связи нет. Другое
// устройство не затронуто.
func TestMonitoring_US507_CertificateRevokedClosesDeviceAlerts(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tenant, device, other := uuid.New(), uuid.New(), uuid.New()
	e.rule(t, tenant, device)
	e.rule(t, tenant, other)
	e.reading(t, tenant, device, 1200, false)
	e.reading(t, tenant, other, 1200, false)
	e.waitReadings(t, 2)
	e.status(t, tenant, device, runtimeport.StateOffline, runtimeport.ReasonHeartbeatTimeout)
	e.waitStatuses(t, 1)
	require.Equal(t, 3, e.count(t, tenant, `SELECT count(*) FROM rules.alerts WHERE state = 'FIRING'`))

	e.status(t, tenant, device, runtimeport.StateOffline, runtimeport.ReasonCertificateRevoked)
	e.waitStatuses(t, 2)
	assert.Equal(t, 2, e.count(t, tenant, `
		SELECT count(*) FROM rules.alerts WHERE device_id = $1 AND state = 'RESOLVED' AND resolution = 'DEVICE_UNBOUND'`,
		device), "тревога о потере связи и по правилу")
	assert.Equal(t, 2, e.count(t, tenant, `SELECT count(*) FROM rules.alerts WHERE device_id = $1`, device),
		"новой тревоги о потере связи нет")
	assert.Equal(t, 1, e.count(t, tenant, `SELECT count(*) FROM rules.alerts WHERE device_id = $1 AND state = 'FIRING'`,
		other), "другое устройство")
	assert.Zero(t, e.count(t, tenant, `SELECT count(*) FROM rules.rule_eval_state WHERE device_id = $1`, device),
		"состояние оценки сброшено")
}
