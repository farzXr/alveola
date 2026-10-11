package httpin_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/telemetry/aggregation/port"
)

var (
	historyFrom = time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC)
	historyTo   = historyFrom.Add(2 * time.Hour)
)

func historyPath(tenant, device string, q url.Values) string {
	return "/api/v1/organizations/" + tenant + "/devices/" + device + "/telemetry/history?" + q.Encode()
}

func window(extra map[string]string) url.Values {
	q := url.Values{"from": {historyFrom.Format(time.RFC3339)}, "to": {historyTo.Format(time.RFC3339)}}
	for k, v := range extra {
		q.Set(k, v)
	}
	return q
}

// US-902 (Gateway): история — право device.view; разрешение по умолчанию
// hour, maxPoints по умолчанию 5000; точки агрегата — схема AggregatePoint
// (среднее, максимум, число показаний), версии методики и признак
// сравнимости; доступное начало — при начале окна старше срока хранения.
func TestGetTelemetryHistory_Aggregated(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user, id := uuid.New(), uuid.New(), uuid.New()
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(id)).Return(authz.Placement{}, true, nil)
	available := historyFrom.Add(30 * time.Minute)
	e.port.EXPECT().GetHistory(mock.Anything, port.GetHistoryRequest{TenantID: tenant, DeviceID: id,
		Range: port.TimeRange{From: historyFrom, To: historyTo}, Resolution: port.ResolutionHour, MaxPoints: 5000}).
		Return(port.GetHistoryResponse{DeviceID: id, Resolution: port.ResolutionHour, AQIFormulaVersions: []int32{1, 2},
			AvailableFrom: available, Aggregated: []port.AggregatePoint{{
				BucketStart: historyFrom.Add(time.Hour), Samples: 120, AQIFormulaVersion: 2,
				CO2PPM: port.AggregateValue{Avg: 950, Max: 1200}, TemperatureC: port.AggregateValue{Avg: 22, Max: 23},
				HumidityPct: port.AggregateValue{Avg: 45, Max: 50}, AQI: port.AggregateValue{Avg: 90, Max: 125},
			}}}, nil).Once()
	status, _, body := e.get(t, historyPath(tenant.String(), id.String(), window(nil)), e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"deviceId":"`+id.String()+`","resolution":"hour","aqiFormulaVersions":[1,2],"comparable":false,
		"availableFrom":"2026-10-03T00:30:00Z","points":[{"timestamp":"2026-10-03T01:00:00Z","samples":120,
		"aqiFormulaVersion":2,"co2Ppm":{"avg":950,"max":1200},"temperatureC":{"avg":22,"max":23},
		"humidityPct":{"avg":45,"max":50},"aqi":{"avg":90,"max":125}}]}`, string(body))
}

// Сырые точки — схема RawPoint: значение, индекс, доминирующая метрика
// (UNKNOWN не передаётся); пустой ряд — пустые массивы.
func TestGetTelemetryHistory_Raw(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user, id := uuid.New(), uuid.New(), uuid.New()
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(id)).Return(authz.Placement{}, true, nil)
	e.port.EXPECT().GetHistory(mock.Anything, mock.MatchedBy(func(r port.GetHistoryRequest) bool {
		return r.Resolution == port.ResolutionRaw && r.MaxPoints == 100
	})).Return(port.GetHistoryResponse{DeviceID: id, Resolution: port.ResolutionRaw, AQIFormulaVersions: []int32{2},
		Comparable: true, Raw: []port.RawPoint{
			{ObservedAt: historyFrom.Add(time.Minute), CO2PPM: 1200, TemperatureC: 22.5, HumidityPct: 41, AQI: 125,
				AQIDominantMetric: port.MetricCO2PPM, AQIFormulaVersion: 2},
			{ObservedAt: historyFrom.Add(2 * time.Minute), CO2PPM: 450, TemperatureC: 22, HumidityPct: 50, AQI: 28,
				AQIDominantMetric: port.MetricUnknown, AQIFormulaVersion: 2},
		}}, nil).Once()
	status, _, body := e.get(t, historyPath(tenant.String(), id.String(), window(map[string]string{
		"resolution": "raw", "maxPoints": "100"})), e.idp.Token(t, user, tenant))
	require.Equal(t, http.StatusOK, status, string(body))
	assert.JSONEq(t, `{"deviceId":"`+id.String()+`","resolution":"raw","aqiFormulaVersions":[2],"comparable":true,
		"points":[{"timestamp":"2026-10-03T00:01:00Z","co2Ppm":1200,"temperatureC":22.5,"humidityPct":41,"aqi":125,
		"aqiDominantMetric":"co2Ppm","aqiFormulaVersion":2},{"timestamp":"2026-10-03T00:02:00Z","co2Ppm":450,
		"temperatureC":22,"humidityPct":50,"aqi":28,"aqiFormulaVersion":2}]}`, string(body))
}

// Окно шире допустимого — 400 bad-request с допустимым разрешением и
// шириной окна (HistoryRangeProblem, TC-FR25-01); неверные параметры —
// 400 без них, порт не вызывается; чужое и несуществующее устройство —
// одинаковый 404 (FR-51), а не пустой ряд.
func TestGetTelemetryHistory_Rejections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.role(authz.OrgViewer)
	tenant, user, id, foreign := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	token := e.idp.Token(t, user, tenant)
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(id)).Return(authz.Placement{}, true, nil)
	e.located.EXPECT().Locate(mock.Anything, tenant, authz.Device(foreign)).Return(authz.Placement{}, false, nil)
	e.port.EXPECT().GetHistory(mock.Anything, mock.Anything).Return(port.GetHistoryResponse{},
		apperr.TooWide(apperr.Window{AllowedResolution: "hour", MaxWindow: 24 * time.Hour}, nil,
			"Для разрешения raw окно не шире 24 ч.")).Once()

	status, _, body := e.get(t, historyPath(tenant.String(), id.String(), window(map[string]string{"resolution": "raw"})), token)
	require.Equal(t, http.StatusBadRequest, status, string(body))
	var p map[string]any
	require.NoError(t, json.Unmarshal(body, &p))
	assert.Equal(t, "https://api.alveola.ru/problems/bad-request", p["type"])
	assert.Equal(t, "hour", p["allowedResolution"])
	assert.InDelta(t, 86400, p["maxWindowSeconds"], 0)
	assert.Equal(t, "Для разрешения raw окно не шире 24 ч.", p["detail"])

	for name, q := range map[string]url.Values{
		"from не раньше to":  {"from": {historyTo.Format(time.RFC3339)}, "to": {historyFrom.Format(time.RFC3339)}},
		"maxPoints выше":     window(map[string]string{"maxPoints": "20001"}),
		"maxPoints ноль":     window(map[string]string{"maxPoints": "0"}),
		"нет to":             {"from": {historyFrom.Format(time.RFC3339)}},
		"неразбираемый from": window(map[string]string{"from": "вчера"}),
		"разрешение":         window(map[string]string{"resolution": "week"}),
	} {
		status, _, body := e.get(t, historyPath(tenant.String(), id.String(), q), token)
		assert.Equal(t, http.StatusBadRequest, status, "%s: %s", name, body)
		assert.NotContains(t, string(body), "allowedResolution", name)
	}

	f, _, fbody := e.get(t, historyPath(tenant.String(), foreign.String(), window(nil)), token)
	m, _, mbody := e.get(t, historyPath(tenant.String(), "not-a-uuid", window(nil)), token)
	assert.Equal(t, http.StatusNotFound, f)
	assert.Equal(t, http.StatusNotFound, m)
	assert.Equal(t, problemOf(t, mbody), problemOf(t, fbody))
}
