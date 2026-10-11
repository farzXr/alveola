//go:build integration

package chquery_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/telemetry/aggregation/adapter/chquery"
	"alveola/internal/telemetry/aggregation/app/history"
	"alveola/internal/telemetry/aggregation/port"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

// historyEnv — сервис истории над ClickHouse testkit; срок хранения
// тарифа — 14 суток (пробный период) из мока порта Tenant.
type historyEnv struct {
	svc            *history.Service
	write          func(...reading)
	now            time.Time
	tenant, device uuid.UUID
}

func newHistoryEnv(t *testing.T) historyEnv {
	t.Helper()
	conn := newConn(t)
	tenants := tenantmocks.NewTenant(t)
	tenants.EXPECT().GetPlanLimits(mock.Anything, mock.Anything).
		Return(tenantport.GetPlanLimitsResponse{Plan: tenantport.PlanTrial, HistoryRetentionDays: 14}, nil).Maybe()
	now := time.Now().UTC().Truncate(time.Hour).Add(-3 * time.Hour)
	return historyEnv{
		svc:    history.New(chquery.New(conn), tenants, clock.NewFake(now.Add(3*time.Hour))),
		write:  func(rs ...reading) { write(t, conn, rs...) },
		now:    now,
		tenant: uuid.New(), device: uuid.New(),
	}
}

func (e historyEnv) get(t *testing.T, res port.Resolution, from, to time.Time, maxPoints int32) (port.GetHistoryResponse, error) {
	t.Helper()
	return e.svc.GetHistory(t.Context(), port.GetHistoryRequest{TenantID: e.tenant, DeviceID: e.device,
		Range: port.TimeRange{From: from, To: to}, Resolution: res, MaxPoints: maxPoints})
}

// Сырые показания окна — по возрастанию времени, дубликат строки
// (повторная вставка) схлопнут, показания другой организации с тем же
// идентификатором устройства не видны (предикат по организации).
func TestHistory_Raw(t *testing.T) {
	t.Parallel()
	e := newHistoryEnv(t)
	at := e.now.Add(10 * time.Minute)
	e.write(
		reading{tenant: e.tenant, device: e.device, at: at.Add(time.Minute), co2: 1200, aqi: 125, retention: 14},
		reading{tenant: e.tenant, device: e.device, at: at, co2: 800, aqi: 50, retention: 14},
		reading{tenant: e.tenant, device: e.device, at: at, co2: 800, aqi: 50, retention: 14}, // дубликат
		reading{tenant: uuid.New(), device: e.device, at: at, co2: 3000, aqi: 233, retention: 14},
		reading{tenant: e.tenant, device: uuid.New(), at: at, co2: 3000, aqi: 233, retention: 14},
	)
	resp, err := e.get(t, port.ResolutionRaw, e.now, e.now.Add(time.Hour), 0)
	require.NoError(t, err)
	require.Len(t, resp.Raw, 2)
	assert.Equal(t, at, resp.Raw[0].ObservedAt)
	assert.InDelta(t, 800, resp.Raw[0].CO2PPM, 0)
	assert.Equal(t, int32(125), resp.Raw[1].AQI)
	assert.Equal(t, port.MetricCO2PPM, resp.Raw[1].AQIDominantMetric)
	assert.Equal(t, []int32{2}, resp.AQIFormulaVersions)
	assert.True(t, resp.Comparable)
	assert.True(t, resp.AvailableFrom.IsZero(), "окно в пределах срока и ряд не пуст")
	assert.Empty(t, resp.Aggregated)
}

// TC-FR25-01: запрос сырых значений за период шире 24 ч — отказ с
// указанием допустимого разрешения и ширины окна, а не молчаливое
// понижение; число сырых точек больше maxPoints — тоже отказ.
func TestHistory_TC_FR25_01_NoSilentDowngrade(t *testing.T) {
	t.Parallel()
	e := newHistoryEnv(t)
	_, err := e.get(t, port.ResolutionRaw, e.now.Add(-25*time.Hour), e.now, 0)
	require.Error(t, err)
	assert.True(t, apperr.Is(err, apperr.BadRequest))
	w, ok := apperr.WindowOf(err)
	require.True(t, ok)
	assert.Equal(t, apperr.Window{AllowedResolution: "hour", MaxWindow: 24 * time.Hour}, w)
	assert.Contains(t, apperr.DetailOf(err), "допустимо разрешение hour")

	for i := range 4 {
		e.write(reading{tenant: e.tenant, device: e.device, at: e.now.Add(time.Duration(i) * time.Minute), co2: 700,
			aqi: 44, retention: 14})
	}
	_, err = e.get(t, port.ResolutionRaw, e.now, e.now.Add(time.Hour), 3)
	require.Error(t, err)
	w, ok = apperr.WindowOf(err)
	require.True(t, ok)
	assert.Equal(t, apperr.Window{AllowedResolution: "hour", MaxWindow: 45 * time.Minute}, w, "1 ч × 3 / 4")

	_, err = e.get(t, port.ResolutionHour, e.now.Add(-48*time.Hour), e.now, 24)
	require.Error(t, err)
	w, _ = apperr.WindowOf(err)
	assert.Equal(t, "day", w.AllowedResolution)
}

// TC-FR25-02: при пустом ответе указано фактически доступное начало
// периода; начало окна старше срока хранения — то же поле и чтение только
// доступной части.
func TestHistory_TC_FR25_02_AvailableFrom(t *testing.T) {
	t.Parallel()
	e := newHistoryEnv(t)
	horizon := e.now.Add(3 * time.Hour).Add(-14 * 24 * time.Hour)

	resp, err := e.get(t, port.ResolutionHour, e.now.Add(-24*time.Hour), e.now, 0)
	require.NoError(t, err)
	assert.Empty(t, resp.Aggregated)
	assert.Empty(t, resp.AQIFormulaVersions, "версий в пустом окне нет")
	assert.Equal(t, horizon, resp.AvailableFrom, "пустой ряд — с доступным началом")

	e.write(reading{tenant: e.tenant, device: e.device, at: e.now.Add(-24 * time.Hour), co2: 700, aqi: 44, retention: 14})
	resp, err = e.get(t, port.ResolutionDay, e.now.Add(-60*24*time.Hour), e.now, 0)
	require.NoError(t, err)
	require.Len(t, resp.Aggregated, 1)
	assert.Equal(t, horizon, resp.AvailableFrom, "начало окна старше срока хранения")

	// Окно целиком за горизонтом — пустой ряд с доступным началом, а не
	// отказ (контракт: availableFrom обязателен при пустом ответе).
	resp, err = e.get(t, port.ResolutionRaw, e.now.Add(-40*24*time.Hour), e.now.Add(-39*24*time.Hour), 0)
	require.NoError(t, err)
	assert.Empty(t, resp.Raw)
	assert.Equal(t, horizon, resp.AvailableFrom)
}

// TC-FR25-03: агрегаты возвращают среднее, максимум и число показаний, а
// не одно значение; окно со сменой методики — две версии, несравнимо.
func TestHistory_TC_FR25_03_Aggregates(t *testing.T) {
	t.Parallel()
	e := newHistoryEnv(t)
	e.write(
		reading{tenant: e.tenant, device: e.device, at: e.now.Add(5 * time.Minute), co2: 600, aqi: 38, version: 1, retention: 14},
		reading{tenant: e.tenant, device: e.device, at: e.now.Add(65 * time.Minute), co2: 800, aqi: 50, retention: 14},
		reading{tenant: e.tenant, device: e.device, at: e.now.Add(70 * time.Minute), co2: 1200, aqi: 125, retention: 14},
	)
	resp, err := e.get(t, port.ResolutionHour, e.now.Add(30*time.Minute), e.now.Add(2*time.Hour), 0)
	require.NoError(t, err)
	require.Len(t, resp.Aggregated, 2, "час, частично попавший в окно, входит целиком")
	assert.Equal(t, port.AggregatePoint{BucketStart: e.now, Samples: 1, AQIFormulaVersion: 1,
		CO2PPM: port.AggregateValue{Avg: 600, Max: 600}, TemperatureC: port.AggregateValue{Avg: 22, Max: 22},
		HumidityPct: port.AggregateValue{Avg: 45, Max: 45}, AQI: port.AggregateValue{Avg: 38, Max: 38}}, resp.Aggregated[0])
	second := resp.Aggregated[1]
	assert.Equal(t, e.now.Add(time.Hour), second.BucketStart)
	assert.Equal(t, int64(2), second.Samples)
	assert.Equal(t, port.AggregateValue{Avg: 1000, Max: 1200}, second.CO2PPM)
	assert.Equal(t, port.AggregateValue{Avg: 87.5, Max: 125}, second.AQI)
	assert.Equal(t, []int32{1, 2}, resp.AQIFormulaVersions)
	assert.False(t, resp.Comparable, "окно охватывает смену методики")

	day, err := e.get(t, port.ResolutionDay, e.now.Add(-24*time.Hour), e.now.Add(2*time.Hour), 0)
	require.NoError(t, err)
	var samples int64
	for _, p := range day.Aggregated {
		samples += p.Samples
	}
	assert.Equal(t, int64(3), samples, "суточные — из часовых")
}

// Ошибки запроса — BadRequest; недоступный Tenant Management — ошибка без
// обращения к хранилищу.
func TestHistory_BadRequest(t *testing.T) {
	t.Parallel()
	e := newHistoryEnv(t)
	for name, req := range map[string]port.GetHistoryRequest{
		"пустое окно":        {Range: port.TimeRange{From: e.now, To: e.now}, Resolution: port.ResolutionRaw},
		"разрешение":         {Range: port.TimeRange{From: e.now, To: e.now.Add(time.Hour)}, Resolution: "WEEK"},
		"maxPoints выше":     {Range: port.TimeRange{From: e.now, To: e.now.Add(time.Hour)}, Resolution: port.ResolutionRaw, MaxPoints: 20001},
		"maxPoints отрицат.": {Range: port.TimeRange{From: e.now, To: e.now.Add(time.Hour)}, Resolution: port.ResolutionRaw, MaxPoints: -1},
	} {
		req.TenantID, req.DeviceID = e.tenant, e.device
		_, err := e.svc.GetHistory(t.Context(), req)
		require.Error(t, err, name)
		assert.True(t, apperr.Is(err, apperr.BadRequest), name)
	}

	tenants := tenantmocks.NewTenant(t)
	tenants.EXPECT().GetPlanLimits(mock.Anything, mock.Anything).Return(tenantport.GetPlanLimitsResponse{}, errors.New("нет базы"))
	svc := history.New(nil, tenants, nil)
	_, err := svc.GetHistory(t.Context(), port.GetHistoryRequest{TenantID: e.tenant, DeviceID: e.device,
		Range: port.TimeRange{From: e.now, To: e.now.Add(time.Hour)}, Resolution: port.ResolutionRaw})
	require.Error(t, err)
}
