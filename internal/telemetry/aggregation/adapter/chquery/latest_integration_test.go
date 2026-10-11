//go:build integration

package chquery_test

import (
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/testkit"
	"alveola/internal/telemetry/aggregation/adapter/chquery"
	"alveola/internal/telemetry/aggregation/app/latest"
	"alveola/internal/telemetry/aggregation/port"
	chmigrations "alveola/migrations/clickhouse"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

func newConn(t *testing.T) driver.Conn {
	t.Helper()
	db := testkit.ClickHouse(t)
	require.NoError(t, chmigrations.Run(t.Context(), db.Options(), chmigrations.CommandUp, os.Stderr))
	conn, err := clickhouse.Open(db.Options())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close()) })
	return conn
}

type row struct {
	tenant, device uuid.UUID
	site           *uuid.UUID
	room           *string
	at             time.Time
	co2            float32
	aqi            uint16
	metric         string
	buffered       uint8
}

func insert(t *testing.T, conn driver.Conn, rows ...row) {
	t.Helper()
	for _, r := range rows {
		// Пустой указатель — NULL; типизированный nil драйвер разыменовал
		// бы при подстановке (uuid.UUID.Value на nil).
		var site, room any
		if r.site != nil {
			site = *r.site
		}
		if r.room != nil {
			room = *r.room
		}
		require.NoError(t, conn.Exec(t.Context(), `
			INSERT INTO readings (tenant_id, device_id, site_id, room, observed_at, co2_ppm, temperature_c,
			                      humidity_pct, aqi, aqi_dominant_metric, aqi_formula_version, retention_days, buffered)
			VALUES (?, ?, ?, ?, ?, ?, 22.5, 41, ?, ?, 1, 14, ?)`,
			r.tenant, r.device, site, room, r.at, r.co2, r.aqi, r.metric, r.buffered))
	}
}

// Последнее показание каждого устройства — из одной строки (кортеж
// argMax); показания других организаций не видны ни при каком перечне
// устройств; показание из буфера текущим не считается; дубликат строки
// результата не меняет.
func TestLatest(t *testing.T) {
	t.Parallel()
	conn := newConn(t)
	svc := latest.New(chquery.New(conn))
	tenant, foreign := uuid.New(), uuid.New()
	d1, d2, alien := uuid.New(), uuid.New(), uuid.New()
	site, room := uuid.New(), "Класс 101"
	// Время — от текущего, а не фиксированное: с R0.6.5 у таблицы TTL по
	// retention_days (14 суток), и показание с давней датой удалилось бы
	// при слиянии частей.
	t0 := time.Now().UTC().Truncate(time.Hour).Add(-24 * time.Hour)

	insert(t, conn,
		// d1: был на площадке, последнее показание — уже без площадки.
		row{tenant: tenant, device: d1, site: &site, room: &room, at: t0, co2: 800, aqi: 50, metric: "CO2_PPM"},
		row{tenant: tenant, device: d1, at: t0.Add(time.Minute), co2: 1200, aqi: 125, metric: "CO2_PPM"},
		row{tenant: tenant, device: d1, at: t0.Add(time.Minute), co2: 1200, aqi: 125, metric: "CO2_PPM"}, // дубликат
		// Из буфера, позже по observed_at, но не текущее.
		row{tenant: tenant, device: d1, at: t0.Add(2 * time.Minute), co2: 400, aqi: 0, metric: "UNKNOWN", buffered: 1},
		row{tenant: tenant, device: d2, site: &site, room: &room, at: t0.Add(30 * time.Second), co2: 600, aqi: 0, metric: "UNKNOWN"},
		// Устройство другой организации — и с тем же device_id, что у d2.
		row{tenant: foreign, device: alien, at: t0.Add(5 * time.Minute), co2: 2000, aqi: 200, metric: "CO2_PPM"},
		row{tenant: foreign, device: d2, at: t0.Add(5 * time.Minute), co2: 2100, aqi: 210, metric: "CO2_PPM"},
	)

	resp, err := svc.GetLatestReadings(t.Context(), port.GetLatestReadingsRequest{TenantID: tenant})
	require.NoError(t, err)
	require.Len(t, resp.Items, 2, "только устройства своей организации")
	byID := map[uuid.UUID]port.LatestReading{}
	for _, it := range resp.Items {
		byID[it.DeviceID] = it
	}
	first := byID[d1]
	assert.Equal(t, t0.Add(time.Minute), first.Point.ObservedAt)
	assert.InDelta(t, 1200, first.Point.CO2PPM, 0)
	assert.InDelta(t, 22.5, first.Point.TemperatureC, 0)
	assert.Equal(t, int32(125), first.Point.AQI)
	assert.Equal(t, port.MetricCO2PPM, first.Point.AQIDominantMetric)
	assert.Equal(t, int32(1), first.Point.AQIFormulaVersion)
	assert.Equal(t, uuid.Nil, first.SiteID, "площадка — из той же строки, что и значение")
	assert.Empty(t, first.Room)
	second := byID[d2]
	assert.Equal(t, site, second.SiteID)
	assert.Equal(t, room, second.Room)
	assert.InDelta(t, 600, second.Point.CO2PPM, 0, "строка чужой организации с тем же device_id не видна")
	assert.Equal(t, port.MetricUnknown, second.Point.AQIDominantMetric)

	// Перечень устройств с чужим устройством: чужого в ответе нет.
	resp, err = svc.GetLatestReadings(t.Context(), port.GetLatestReadingsRequest{
		TenantID: tenant, DeviceIDs: []uuid.UUID{alien, d2, d2},
	})
	require.NoError(t, err)
	require.Len(t, resp.Items, 1)
	assert.Equal(t, d2, resp.Items[0].DeviceID)

	resp, err = svc.GetLatestReadings(t.Context(), port.GetLatestReadingsRequest{TenantID: uuid.New()})
	require.NoError(t, err)
	assert.Empty(t, resp.Items, "организация без показаний")

	_, err = svc.GetLatestReadings(t.Context(), port.GetLatestReadingsRequest{})
	assert.True(t, apperr.Is(err, apperr.Invalid), "без организации запрос не выполняется")

	many := make([]uuid.UUID, port.MaxLatestDevices+1)
	for i := range many {
		many[i] = uuid.New()
	}
	_, err = svc.GetLatestReadings(t.Context(), port.GetLatestReadingsRequest{TenantID: tenant, DeviceIDs: many})
	assert.True(t, apperr.Is(err, apperr.Invalid), "перечень длиннее предела")

	_, err = chquery.New(conn).Latest(t.Context(), uuid.Nil, nil, 10)
	require.Error(t, err, "читатель не выполняет запрос без организации")
}
