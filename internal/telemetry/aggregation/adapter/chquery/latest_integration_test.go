//go:build integration

package chquery_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	devicemocks "alveola/internal/device/identity/port/mocks"
	monitoringport "alveola/internal/monitoring/port"
	monitoringmocks "alveola/internal/monitoring/port/mocks"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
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
// результата не меняет. Перечень устройств — из реестра (R0.6.7):
// отвязанное устройство с показаниями организации в ответ не попадает;
// признак устаревания — по интервалу передачи устройства, число
// открытых тревог — из Monitoring & Rules.
func TestLatest(t *testing.T) {
	t.Parallel()
	conn := newConn(t)
	tenant, foreign := uuid.New(), uuid.New()
	d1, d2, d3, alien, unbound := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	now := time.Now().UTC().Truncate(time.Second)
	registry := devicemocks.NewDeviceRegistry(t)
	registry.EXPECT().ListDevices(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req deviceport.ListDevicesRequest) (deviceport.ListDevicesResponse, error) {
			if req.TenantID != tenant {
				return deviceport.ListDevicesResponse{}, nil
			}
			// Две страницы: перечень обходится целиком.
			if req.Page.Cursor == "" {
				return deviceport.ListDevicesResponse{Devices: []deviceport.Device{
					{DeviceID: d1, RequestedTelemetryIntervalSec: 30},
					{DeviceID: d2, RequestedTelemetryIntervalSec: 3600, ReportedTelemetryIntervalSec: 3600},
				}, Page: deviceport.PageResponse{NextCursor: "p2"}}, nil
			}
			return deviceport.ListDevicesResponse{Devices: []deviceport.Device{
				{DeviceID: d3, RequestedTelemetryIntervalSec: 600, ReportedTelemetryIntervalSec: 10},
			}}, nil
		}).Maybe()
	alerts := monitoringmocks.NewMonitoringRules(t)
	alerts.EXPECT().ListAlerts(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req monitoringport.ListAlertsRequest) (monitoringport.ListAlertsResponse, error) {
			assert.ElementsMatch(t, []monitoringport.AlertState{monitoringport.AlertStateFiring,
				monitoringport.AlertStateAcknowledged}, req.States, "открытые тревоги")
			if req.TenantID != tenant {
				return monitoringport.ListAlertsResponse{}, nil
			}
			return monitoringport.ListAlertsResponse{Alerts: []monitoringport.Alert{
				{DeviceID: d1}, {DeviceID: d1}, {DeviceID: unbound},
			}}, nil
		}).Maybe()
	svc := latest.New(chquery.New(conn), registry, alerts, clock.NewFake(now))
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
		// d3: показание 25 с назад при подтверждённом интервале 10 с —
		// ещё текущее (три интервала — 30 с).
		row{tenant: tenant, device: d3, at: now.Add(-25 * time.Second), co2: 700, aqi: 44, metric: "CO2_PPM"},
		// Отвязанное устройство: показания организации есть, в реестре нет.
		row{tenant: tenant, device: unbound, at: now.Add(-time.Minute), co2: 900, aqi: 75, metric: "CO2_PPM"},
	)

	resp, err := svc.GetLatestReadings(t.Context(), port.GetLatestReadingsRequest{TenantID: tenant})
	require.NoError(t, err)
	require.Len(t, resp.Items, 3, "только устройства организации по реестру")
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
	assert.True(t, first.Stale, "сутки при интервале 30 с — устарело (TC-FR25a-01)")
	assert.Equal(t, int32(2), first.ActiveAlertCount)
	assert.True(t, second.Stale, "сутки при интервале 1 ч — устарело")
	assert.Zero(t, second.ActiveAlertCount)
	third := byID[d3]
	assert.False(t, third.Stale, "25 с при подтверждённом интервале 10 с — текущее")
	_, listed := byID[unbound]
	assert.False(t, listed, "отвязанное устройство — не устройство организации")

	// Перечень устройств с чужим устройством: чужого в ответе нет.
	resp, err = svc.GetLatestReadings(t.Context(), port.GetLatestReadingsRequest{
		TenantID: tenant, DeviceIDs: []uuid.UUID{alien, d2, d2},
	})
	require.NoError(t, err)
	require.Len(t, resp.Items, 1)
	assert.Equal(t, d2, resp.Items[0].DeviceID)

	resp, err = svc.GetLatestReadings(t.Context(), port.GetLatestReadingsRequest{TenantID: uuid.New()})
	require.NoError(t, err)
	assert.Empty(t, resp.Items, "организация без устройств")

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
