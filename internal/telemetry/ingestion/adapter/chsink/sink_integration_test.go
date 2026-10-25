//go:build integration

package chsink_test

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/testkit"
	"alveola/internal/telemetry/ingestion/adapter/chsink"
	"alveola/internal/telemetry/ingestion/port"
	chmigrations "alveola/migrations/clickhouse"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// newConn — база ClickHouse теста с таблицей readings.
func newConn(t *testing.T) driver.Conn {
	t.Helper()
	db := testkit.ClickHouse(t)
	require.NoError(t, chmigrations.Run(t.Context(), db.Options(), chmigrations.CommandUp, os.Stderr))
	conn, err := clickhouse.Open(db.Options())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close()) })
	return conn
}

func event(t *testing.T, v port.TelemetryValidated) msgbus.Event {
	t.Helper()
	payload, err := json.Marshal(v)
	require.NoError(t, err)
	return msgbus.Event{
		ID: uuid.Must(uuid.NewV7()), Topic: port.TopicTelemetryValidated, Type: port.EventTypeTelemetryValidated,
		TenantID: v.TenantID, Key: msgbus.PartitionKey(v.TenantID, v.DeviceID), Payload: payload,
	}
}

func newSink(t *testing.T, conn driver.Conn) *chsink.Sink {
	t.Helper()
	sink, err := chsink.New(conn, nil, nil)
	require.NoError(t, err)
	return sink
}

// Показание события записывается строкой readings со всеми колонками;
// повтор доставки того же события (тот же event_id) второй строки не
// создаёт — токен дедупликации (06-data-contracts.md, раздел 3.0).
func TestSink_WritesReadingOnce(t *testing.T) {
	t.Parallel()
	conn := newConn(t)
	sink := newSink(t, conn)
	// От текущего времени: с R0.6.5 строка старше срока хранения (14
	// суток) удаляется TTL при слиянии частей.
	observed := time.Now().UTC().Truncate(time.Second).Add(-time.Hour + 123*time.Millisecond)
	site := uuid.New()
	v := port.TelemetryValidated{
		TenantID: uuid.New(), DeviceID: uuid.New(), SiteID: &site,
		ObservedAt: msgbus.At(observed), MeasuredAt: msgbus.AtPtr(observed.Add(-2 * time.Second)),
		CO2PPM: 1200, TemperatureC: 23.5, HumidityPct: 41,
		AQI: 125, AQIDominantMetric: port.MetricCO2PPM, AQIFormulaVersion: 1, RetentionDays: 14,
	}
	e := event(t, v)
	require.NoError(t, sink.Handle(t.Context(), e))
	require.NoError(t, sink.Handle(t.Context(), e), "повтор доставки — без ошибки")

	var (
		count                      uint64
		tenant, device             uuid.UUID
		siteID                     *uuid.UUID
		room                       *string
		observedAt                 time.Time
		measuredAt                 *time.Time
		co2, temperature, humidity float32
		aqi, retention             uint16
		dominant                   string
		version, buffered          uint8
	)
	require.NoError(t, conn.QueryRow(t.Context(), `SELECT count() FROM readings_dist`).Scan(&count))
	assert.Equal(t, uint64(1), count, "повтор события отсечён токеном дедупликации")
	// Повтор отсечён и в агрегатах (R2.1.3: deduplicate_blocks_in_dependent_materialized_views):
	// до R2.1.3 представления складывали повторную вставку с состоянием.
	var hourly, daily uint64
	require.NoError(t, conn.QueryRow(t.Context(), `SELECT countMerge(samples) FROM readings_hourly_dist`).Scan(&hourly))
	require.NoError(t, conn.QueryRow(t.Context(), `SELECT countMerge(samples) FROM readings_daily_dist`).Scan(&daily))
	assert.Equal(t, uint64(1), hourly, "часовой агрегат — одно показание")
	assert.Equal(t, uint64(1), daily, "суточный агрегат — одно показание")
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT tenant_id, device_id, site_id, room, observed_at, measured_at, co2_ppm, temperature_c,
		       humidity_pct, aqi, aqi_dominant_metric, aqi_formula_version, retention_days, buffered
		FROM readings_dist`).Scan(&tenant, &device, &siteID, &room, &observedAt, &measuredAt, &co2,
		&temperature, &humidity, &aqi, &dominant, &version, &retention, &buffered))
	assert.Equal(t, v.TenantID, tenant)
	assert.Equal(t, v.DeviceID, device)
	require.NotNil(t, siteID)
	assert.Equal(t, site, *siteID)
	assert.Nil(t, room)
	assert.True(t, observed.Equal(observedAt), "observed_at с миллисекундами")
	require.NotNil(t, measuredAt)
	assert.True(t, observed.Add(-2*time.Second).Equal(*measuredAt))
	assert.InDelta(t, 1200, co2, 0)
	assert.Equal(t, uint16(125), aqi)
	assert.Equal(t, "CO2_PPM", dominant)
	assert.Equal(t, uint8(1), version)
	assert.Equal(t, uint16(14), retention, "срок хранения — в колонке строки (Р-7)")
	assert.Zero(t, buffered)
}

// Тело, которое не разбирается или не укладывается в типы колонок, —
// дефект данных: в очередь неразобранных без повторов.
func TestSink_DefectsAreNotRetried(t *testing.T) {
	t.Parallel()
	sink := newSink(t, newConn(t))
	bad := event(t, port.TelemetryValidated{TenantID: uuid.New(), DeviceID: uuid.New(), AQI: -1, RetentionDays: 14})
	err := sink.Handle(t.Context(), bad)
	require.Error(t, err)
	assert.True(t, msgbus.Classify(err).Defect, "индекс вне шкалы — дефект")

	broken := msgbus.Event{ID: uuid.New(), Topic: port.TopicTelemetryValidated, Payload: []byte(`{"aqi":"x"}`)}
	err = sink.Handle(t.Context(), broken)
	require.Error(t, err)
	assert.Equal(t, msgbus.FailureSchemaInvalid, msgbus.Classify(err).Class)
}

// US-401, измерение целевой задержки: подтверждённая вставка
// записывает задержку от приёма брокером (observed_at) до записи;
// показание из буфера устройства в измерение не входит — его задержка
// характеризует потерю связи, а не конвейер.
func TestSink_StoreLatency(t *testing.T) {
	t.Parallel()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	now := time.Now().UTC().Truncate(time.Second)
	sink, err := chsink.New(newConn(t), clock.NewFake(now), mp)
	require.NoError(t, err)

	reading := func(observed time.Time, buffered bool) port.TelemetryValidated {
		return port.TelemetryValidated{TenantID: uuid.New(), DeviceID: uuid.New(), ObservedAt: msgbus.At(observed),
			CO2PPM: 640, TemperatureC: 22, HumidityPct: 45, AQI: 40, AQIDominantMetric: port.MetricCO2PPM,
			AQIFormulaVersion: 2, RetentionDays: 14, Buffered: buffered}
	}
	require.NoError(t, sink.Handle(t.Context(), event(t, reading(now.Add(-1500*time.Millisecond), false))))
	require.NoError(t, sink.Handle(t.Context(), event(t, reading(now.Add(-time.Hour), true))))

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	var found bool
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != chsink.StoreLatencyMetric {
				continue
			}
			h, ok := m.Data.(metricdata.Histogram[float64])
			require.True(t, ok)
			require.Len(t, h.DataPoints, 1)
			assert.Equal(t, uint64(1), h.DataPoints[0].Count, "показание из буфера не учтено")
			assert.InDelta(t, 1.5, h.DataPoints[0].Sum, 1e-9)
			found = true
		}
	}
	assert.True(t, found, "гистограмма задержки записи")
}
