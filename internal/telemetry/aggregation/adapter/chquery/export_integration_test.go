//go:build integration

package chquery_test

import (
	"bytes"
	"encoding/csv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/telemetry/aggregation/adapter/chquery"
	"alveola/internal/telemetry/aggregation/app/lifecycle"
	"alveola/internal/telemetry/aggregation/port"
)

// Выгрузка показаний организации (FR-46): CSV с заголовком, только
// показания своей организации (предикат tenant_id), по устройствам и
// времени; дубликат ReplacingMergeTree (повтор вставки) — одна строка;
// отбор по устройствам и окну.
func TestExportHistory_TenantRowsOnly(t *testing.T) {
	t.Parallel()
	conn := newConn(t)
	svc := lifecycle.New(chquery.New(conn), chquery.New(conn))
	tenant, foreign := uuid.New(), uuid.New()
	d1, d2 := uuid.MustParse("00000000-0000-7000-8000-000000000001"), uuid.MustParse("00000000-0000-7000-8000-000000000002")
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	write(t, conn,
		reading{tenant: tenant, device: d2, at: at, co2: 812.5, aqi: 40, retention: 14},
		reading{tenant: tenant, device: d1, at: at.Add(time.Minute), co2: 950, aqi: 55, retention: 14},
		reading{tenant: tenant, device: d1, at: at, co2: 900, aqi: 50, retention: 14},
		reading{tenant: tenant, device: d1, at: at, co2: 900, aqi: 50, retention: 14}, // повтор
		reading{tenant: foreign, device: d1, at: at, co2: 2000, aqi: 99, retention: 14},
	)

	var buf bytes.Buffer
	resp, err := svc.ExportHistory(t.Context(), port.ExportHistoryRequest{TenantID: tenant}, &buf)
	require.NoError(t, err)
	assert.Equal(t, int64(3), resp.RowsWritten)
	records, err := csv.NewReader(&buf).ReadAll()
	require.NoError(t, err)
	require.Len(t, records, 4, "заголовок и три показания")
	assert.Equal(t, []string{"device_id", "site_id", "observed_at", "measured_at", "co2_ppm", "temperature_c",
		"humidity_pct", "aqi", "aqi_dominant_metric", "aqi_formula_version", "buffered"}, records[0])
	assert.Equal(t, []string{d1.String(), "", at.Format("2006-01-02T15:04:05.000Z07:00"), "", "900", "22", "45", "50",
		"CO2_PPM", "2", "false"}, records[1], "по устройству и времени")
	assert.Equal(t, "950", records[2][4])
	assert.Equal(t, d2.String(), records[3][0])
	assert.Equal(t, "812.5", records[3][4])
	assert.NotContains(t, buf.String(), "2000", "показания другой организации")

	buf.Reset()
	resp, err = svc.ExportHistory(t.Context(), port.ExportHistoryRequest{TenantID: tenant, DeviceIDs: []uuid.UUID{d1},
		Range: port.TimeRange{From: at.Add(30 * time.Second), To: at.Add(time.Hour)}}, &buf)
	require.NoError(t, err)
	assert.Equal(t, int64(1), resp.RowsWritten, "отбор по устройству и окну")

	_, err = svc.ExportHistory(t.Context(), port.ExportHistoryRequest{TenantID: tenant, Resolution: port.ResolutionHour}, &buf)
	assert.True(t, apperr.Is(err, apperr.Invalid), "агрегаты не выгружаются")
	_, err = svc.ExportHistory(t.Context(), port.ExportHistoryRequest{}, &buf)
	assert.True(t, apperr.Is(err, apperr.Invalid), "без организации")
}
