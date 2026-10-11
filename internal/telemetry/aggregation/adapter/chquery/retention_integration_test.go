//go:build integration

package chquery_test

import (
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/telemetry/aggregation/adapter/chquery"
	"alveola/internal/telemetry/aggregation/app/lifecycle"
	"alveola/internal/telemetry/aggregation/port"
)

// reading — показание со сроком хранения и версией методики.
type reading struct {
	tenant, device uuid.UUID
	at             time.Time
	co2            float32
	aqi            uint16
	version        uint8
	retention      uint16
}

func write(t *testing.T, conn driver.Conn, rs ...reading) {
	t.Helper()
	for _, r := range rs {
		version := r.version
		if version == 0 {
			version = 2
		}
		require.NoError(t, conn.Exec(t.Context(), `
			INSERT INTO readings (tenant_id, device_id, observed_at, co2_ppm, temperature_c, humidity_pct, aqi,
			                      aqi_dominant_metric, aqi_formula_version, retention_days)
			VALUES (?, ?, ?, ?, 22, 45, ?, 'CO2_PPM', ?, ?)`,
			r.tenant, r.device, r.at, r.co2, r.aqi, version, r.retention))
	}
}

// settle дожидается мутаций и сливает части всех трёх таблиц: TTL
// применяется при слиянии (OPTIMIZE … FINAL — принудительное слияние).
func settle(t *testing.T, conn driver.Conn) {
	t.Helper()
	require.Eventually(t, func() bool {
		var n uint64
		return conn.QueryRow(t.Context(), `SELECT count() FROM system.mutations
			WHERE database = currentDatabase() AND NOT is_done`).Scan(&n) == nil && n == 0
	}, 30*time.Second, 100*time.Millisecond, "мутации завершены")
	for _, table := range []string{"readings", "readings_hourly", "readings_daily"} {
		require.NoError(t, conn.Exec(t.Context(), "OPTIMIZE TABLE "+table+" FINAL"))
	}
}

func count(t *testing.T, conn driver.Conn, table string, tenant uuid.UUID) uint64 {
	t.Helper()
	var n uint64
	require.NoError(t, conn.QueryRow(t.Context(), "SELECT count() FROM "+table+" WHERE tenant_id = ?", tenant).Scan(&n))
	return n
}

// days — сутки назад от текущего момента (в середине часа: показание и
// его часовой агрегат лежат по одну сторону границы срока).
func days(n int) time.Time {
	return time.Now().UTC().Truncate(time.Hour).Add(-time.Duration(n)*24*time.Hour + 30*time.Minute)
}

// TC-FR37-01: показание старше срока тарифа удаляется (TTL по колонке
// retention_days строки, решение Р-7); младше — остаётся. TC-FR37-03:
// агрегаты удаляются вместе с показаниями — без собственного времени
// жизни они хранились бы вечно.
func TestTTL_TC_FR37_01_03_ExpiredReadingsAndAggregatesDeleted(t *testing.T) {
	t.Parallel()
	conn := newConn(t)
	tenant, device := uuid.New(), uuid.New()
	write(t, conn,
		reading{tenant: tenant, device: device, at: days(16), co2: 900, aqi: 75, retention: 14},
		reading{tenant: tenant, device: device, at: days(13), co2: 700, aqi: 44, retention: 14},
		// Тот же возраст, срок другого тарифа (Basic, 90 суток): остаётся.
		reading{tenant: tenant, device: uuid.New(), at: days(16), co2: 800, aqi: 50, retention: 90},
	)
	// Строка, вышедшая за срок уже при записи, отбрасывается при записи же
	// или при первом слиянии; принудительное слияние делает результат
	// детерминированным.
	settle(t, conn)
	assert.Equal(t, uint64(2), count(t, conn, "readings", tenant), "показание старше 14 суток удалено")
	var oldest time.Time
	require.NoError(t, conn.QueryRow(t.Context(),
		`SELECT min(observed_at) FROM readings WHERE tenant_id = ? AND retention_days = 14`, tenant).Scan(&oldest))
	assert.WithinDuration(t, days(13), oldest, time.Second)
	assert.Equal(t, uint64(2), count(t, conn, "readings_hourly", tenant), "часовой агрегат удалён вместе с показанием")
	assert.Equal(t, uint64(2), count(t, conn, "readings_daily", tenant), "суточный агрегат удалён вместе с показанием")
}

// Агрегаты: среднее, максимум и число показаний за час и за сутки;
// суточный строится из часовых (06-data-contracts.md, раздел 4.4); версия
// методики — в ключе группировки: показания двух версий в одном часе —
// две строки, а не смешанное среднее (раздел 5.4).
func TestAggregates_HourlyDailyByFormulaVersion(t *testing.T) {
	t.Parallel()
	conn := newConn(t)
	tenant, device := uuid.New(), uuid.New()
	// Час — 01:00 UTC позавчерашних суток: все показания теста (до
	// +90 мин) лежат в одних сутках при любом времени запуска. От
	// текущего часа отсчитывать нельзя: после 22:30 UTC последнее
	// показание уходит в следующие сутки, и суточных строк становится
	// три.
	hour := time.Now().UTC().Truncate(24 * time.Hour).Add(-48*time.Hour + time.Hour)
	write(t, conn,
		reading{tenant: tenant, device: device, at: hour.Add(time.Minute), co2: 600, aqi: 38, retention: 14},
		reading{tenant: tenant, device: device, at: hour.Add(10 * time.Minute), co2: 1000, aqi: 100, retention: 14},
		reading{tenant: tenant, device: device, at: hour.Add(20 * time.Minute), co2: 800, aqi: 50, retention: 14},
		reading{tenant: tenant, device: device, at: hour.Add(30 * time.Minute), co2: 900, aqi: 75, version: 1, retention: 14},
		reading{tenant: tenant, device: device, at: hour.Add(90 * time.Minute), co2: 1200, aqi: 125, retention: 14},
	)
	type agg struct {
		version        uint8
		avg, max       float64
		aqiAvg, aqiMax float64
		samples        uint64
		retention      uint16
		bucket         time.Time
	}
	read := func(query string) []agg {
		rows, err := conn.Query(t.Context(), query, tenant)
		require.NoError(t, err)
		defer rows.Close() //nolint:errcheck // ошибка — через rows.Err
		var out []agg
		for rows.Next() {
			var a agg
			var aqiMax uint16
			require.NoError(t, rows.Scan(&a.bucket, &a.version, &a.avg, &a.max, &a.aqiAvg, &aqiMax, &a.samples, &a.retention))
			a.aqiMax = float64(aqiMax)
			out = append(out, a)
		}
		require.NoError(t, rows.Err())
		return out
	}
	hourly := read(`
		SELECT hour, aqi_formula_version, avgMerge(co2_avg), toFloat64(maxMerge(co2_max)), avgMerge(aqi_avg), maxMerge(aqi_max),
		       countMerge(samples), max(retention_days)
		FROM readings_hourly WHERE tenant_id = ?
		GROUP BY tenant_id, device_id, aqi_formula_version, hour ORDER BY hour, aqi_formula_version`)
	require.Len(t, hourly, 3)
	assert.Equal(t, agg{bucket: hour, version: 1, avg: 900, max: 900, aqiAvg: 75, aqiMax: 75, samples: 1, retention: 14}, hourly[0])
	assert.Equal(t, agg{bucket: hour, version: 2, avg: 800, max: 1000, aqiAvg: 188.0 / 3, aqiMax: 100, samples: 3, retention: 14},
		hourly[1], "версии методики — разные строки часа")
	assert.Equal(t, uint64(1), hourly[2].samples)

	daily := read(`
		SELECT toDateTime(day), aqi_formula_version, avgMerge(co2_avg), toFloat64(maxMerge(co2_max)), avgMerge(aqi_avg),
		       maxMerge(aqi_max), countMerge(samples), max(retention_days)
		FROM readings_daily WHERE tenant_id = ?
		GROUP BY tenant_id, device_id, aqi_formula_version, day ORDER BY day, aqi_formula_version`)
	require.Len(t, daily, 2)
	assert.Equal(t, uint8(2), daily[1].version)
	assert.Equal(t, uint64(4), daily[1].samples, "суточный из часовых: 3 + 1")
	assert.InDelta(t, 900, daily[1].avg, 1e-6, "(600 + 1000 + 800 + 1200) / 4")
	assert.InDelta(t, 1200, daily[1].max, 0)
}

// TC-FR37-02: при смене тарифа срок хранения существующих показаний
// пересчитывается (Cleaner решения Р-7) — при понижении старые удаляются
// вместе с агрегатами, при повышении сохраняются; другая организация не
// затронута (предикат по организации в каждой команде); повтор с тем же
// сроком ничего не меняет.
func TestUpdateRetention_TC_FR37_02_TariffChange(t *testing.T) {
	t.Parallel()
	conn := newConn(t)
	svc := lifecycle.New(chquery.New(conn), nil)
	down, up, other := uuid.New(), uuid.New(), uuid.New()
	write(t, conn,
		// Pro (365 суток) → Trial (14): показание 30-суточной давности удаляется.
		reading{tenant: down, device: uuid.New(), at: days(30), co2: 900, aqi: 75, retention: 365},
		reading{tenant: down, device: uuid.New(), at: days(5), co2: 700, aqi: 44, retention: 365},
		// Trial → Basic (90): показание 13-суточной давности переживёт
		// прежний срок.
		reading{tenant: up, device: uuid.New(), at: days(13), co2: 800, aqi: 50, retention: 14},
		// Чужая организация с тем же возрастом и сроком.
		reading{tenant: other, device: uuid.New(), at: days(30), co2: 900, aqi: 75, retention: 365},
	)

	resp, err := svc.UpdateRetention(t.Context(), port.UpdateRetentionRequest{TenantID: down, RetentionDays: 14})
	require.NoError(t, err)
	assert.Equal(t, port.UpdateRetentionResponse{AffectedRows: 2, MaterializationStarted: true}, resp)
	resp, err = svc.UpdateRetention(t.Context(), port.UpdateRetentionRequest{TenantID: up, RetentionDays: 90})
	require.NoError(t, err)
	assert.Equal(t, port.UpdateRetentionResponse{AffectedRows: 1, MaterializationStarted: true}, resp)
	settle(t, conn)

	assert.Equal(t, uint64(1), count(t, conn, "readings", down), "понижение: показание старше 14 суток удалено")
	assert.Equal(t, uint64(1), count(t, conn, "readings_hourly", down), "и его часовой агрегат")
	assert.Equal(t, uint64(1), count(t, conn, "readings_daily", down), "и суточный")
	for _, table := range []string{"readings", "readings_hourly", "readings_daily"} {
		var retention uint16
		require.NoError(t, conn.QueryRow(t.Context(),
			"SELECT max(retention_days) FROM "+table+" WHERE tenant_id = ?", up).Scan(&retention))
		assert.Equal(t, uint16(90), retention, "повышение: новый срок в %s", table)
	}
	assert.Equal(t, uint64(1), count(t, conn, "readings", up), "повышение: показание сохранено")
	assert.Equal(t, uint64(1), count(t, conn, "readings", other), "чужая организация не затронута")
	assert.Equal(t, uint64(1), count(t, conn, "readings_hourly", other))

	// Повтор с тем же сроком (событие без смены тарифа) — мутаций нет.
	resp, err = svc.UpdateRetention(t.Context(), port.UpdateRetentionRequest{TenantID: down, RetentionDays: 14})
	require.NoError(t, err)
	assert.Equal(t, port.UpdateRetentionResponse{}, resp)
}

// Срок вне 1…65535 и запрос без организации — отказ вида Invalid до
// обращения к хранилищу: нулевой срок удалил бы все показания при первом
// слиянии.
func TestUpdateRetention_Invalid(t *testing.T) {
	t.Parallel()
	svc := lifecycle.New(chquery.New(newConn(t)), nil)
	for _, req := range []port.UpdateRetentionRequest{
		{TenantID: uuid.New(), RetentionDays: 0},
		{TenantID: uuid.New(), RetentionDays: -14},
		{TenantID: uuid.New(), RetentionDays: port.MaxRetentionDays + 1},
		{RetentionDays: 14},
	} {
		_, err := svc.UpdateRetention(t.Context(), req)
		require.Error(t, err, "%+v", req)
		assert.True(t, apperr.Is(err, apperr.Invalid), "%+v", req)
	}
}

// FR-47 (R1.5.3): удаление данных организации — показания и оба уровня
// агрегатов организации удаляются сразу (облегчённое удаление, без
// ожидания слияния); чужая организация не затронута; повтор — нечего
// удалять (шаг саги идемпотентен).
func TestPurgeTenantData_FR47(t *testing.T) {
	t.Parallel()
	conn := newConn(t)
	svc := lifecycle.New(chquery.New(conn), nil)
	gone, other := uuid.New(), uuid.New()
	write(t, conn,
		reading{tenant: gone, device: uuid.New(), at: days(2), co2: 900, aqi: 75, retention: 365},
		reading{tenant: gone, device: uuid.New(), at: days(1), co2: 700, aqi: 44, retention: 365},
		reading{tenant: other, device: uuid.New(), at: days(1), co2: 800, aqi: 50, retention: 365},
	)

	resp, err := svc.PurgeTenantData(t.Context(), port.PurgeTenantDataRequest{TenantID: gone, DataRequestID: uuid.New()})
	require.NoError(t, err)
	assert.Equal(t, int64(2), resp.DeletedReadings)
	assert.Equal(t, int64(2), resp.DeletedHourly)
	assert.Positive(t, resp.DeletedDaily)
	assert.False(t, resp.AlreadyPurged)
	for _, table := range []string{"readings", "readings_hourly", "readings_daily"} {
		assert.Zero(t, count(t, conn, table, gone), "строки организации в %s", table)
		assert.Equal(t, uint64(1), count(t, conn, table, other), "чужая организация в %s", table)
	}

	resp, err = svc.PurgeTenantData(t.Context(), port.PurgeTenantDataRequest{TenantID: gone, DataRequestID: uuid.New()})
	require.NoError(t, err)
	assert.True(t, resp.AlreadyPurged)
	_, err = svc.PurgeTenantData(t.Context(), port.PurgeTenantDataRequest{})
	assert.True(t, apperr.Is(err, apperr.Invalid))
}
