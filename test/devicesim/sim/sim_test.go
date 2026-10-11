package sim_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	ingestionmqtt "alveola/internal/telemetry/ingestion/adapter/mqtt"
	"alveola/internal/telemetry/ingestion/app/pipeline"
	"alveola/test/devicesim/sim"
)

// goldenDir — эталонные тела публикаций прошивки (alveola_core): их же
// сравнивает с выводом C-кода host test прошивки.
const goldenDir = "../../../firmware/alveola-device/components/alveola_core/test"

func decode(t *testing.T, device uuid.UUID, body []byte) (r struct {
	CO2, T, H float32
	Measured  time.Time
	Firmware  string
	Buffered  bool
}) {
	t.Helper()
	got, err := ingestionmqtt.Decoder{}.Decode(pipeline.RawMessage{
		Key: []byte(device.String()), Value: body, ReceivedAt: time.Now(),
	})
	require.NoError(t, err, string(body))
	r.CO2, r.T, r.H = got.CO2PPM, got.TemperatureC, got.HumidityPct
	r.Measured, r.Firmware, r.Buffered = got.MeasuredAt, got.FirmwareVersion, got.Buffered
	return r
}

// Тело показания симулятора разбирает декодер конвейера приёма (R0.3.4):
// формат симулятора и сервера — один.
func TestTelemetry_DecodedByIngestion(t *testing.T) {
	t.Parallel()
	device := uuid.New()
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	body, err := json.Marshal(sim.NewGenerator(sim.ScenarioExceed, 1).Next(at, "devicesim-0.1.0"))
	require.NoError(t, err)
	r := decode(t, device, body)
	assert.InDelta(t, 1400, r.CO2, 50)
	assert.Equal(t, at, r.Measured.UTC())
	assert.Equal(t, "devicesim-0.1.0", r.Firmware)
	assert.False(t, r.Buffered)
}

// Эталонное тело прошивки (golden_telemetry.json) разбирается декодером
// конвейера приёма с ожидаемыми значениями; эталон признака живости —
// корректный JSON с полями DeviceHeartbeat.avsc.
func TestFirmwareGolden_DecodedByIngestion(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile(filepath.Join(goldenDir, "golden_telemetry.json"))
	require.NoError(t, err)
	r := decode(t, uuid.New(), []byte(strings.TrimSpace(string(body))))
	assert.InDelta(t, 1250.0, r.CO2, 0.01)
	assert.InDelta(t, 23.4, r.T, 0.01)
	assert.InDelta(t, 41.7, r.H, 0.01)
	assert.Equal(t, time.UnixMilli(1790845200000).UTC(), r.Measured.UTC())
	assert.Equal(t, "0.1.0", r.Firmware)

	hbBody, err := os.ReadFile(filepath.Join(goldenDir, "golden_heartbeat.json"))
	require.NoError(t, err)
	var hb map[string]any
	require.NoError(t, json.Unmarshal(hbBody, &hb))
	assert.InDelta(t, 1790845200000, hb["sent_at"], 0)
	assert.Equal(t, "0.1.0", hb["firmware_version"])
	assert.InDelta(t, 3600, hb["uptime_sec"], 0)
	assert.InDelta(t, -61, hb["rssi_dbm"], 0)
	assert.NotContains(t, hb, "device_id", "device_id проставляет платформа")
}

// Значения сценариев — в своих диапазонах, ряд воспроизводим по зерну.
func TestGenerator(t *testing.T) {
	t.Parallel()
	at := time.Now()
	normal, exceed := sim.NewGenerator(sim.ScenarioNormal, 7), sim.NewGenerator(sim.ScenarioExceed, 7)
	for range 200 {
		n, e := normal.Next(at, ""), exceed.Next(at, "")
		assert.InDelta(t, 600, n.CO2PPM, 50)
		assert.Less(t, n.CO2PPM, 1000.0, "норма ниже порога правила")
		assert.InDelta(t, 1400, e.CO2PPM, 50)
		assert.Greater(t, e.CO2PPM, 1000.0, "превышение выше порога правила")
		assert.InDelta(t, 22, n.TemperatureC, 0.5)
		assert.InDelta(t, 45, n.HumidityPct, 3)
	}
	a, b := sim.NewGenerator(sim.ScenarioNormal, 42), sim.NewGenerator(sim.ScenarioNormal, 42)
	assert.Equal(t, a.Next(at, "x"), b.Next(at, "x"))
}

func TestParseScenario(t *testing.T) {
	t.Parallel()
	s, err := sim.ParseScenario("exceed")
	require.NoError(t, err)
	assert.Equal(t, sim.ScenarioExceed, s)
	_, err = sim.ParseScenario("storm")
	require.Error(t, err)
}

// FR-18, FR-18a (R0.10.8): интервал показаний по умолчанию — 30 с внутри
// допустимых 10…3600 с; признак живости — каждые 30 с независимо от
// интервала показаний.
func TestDeviceTiming(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 30*time.Second, sim.DefaultInterval)
	assert.Equal(t, 10*time.Second, sim.MinInterval)
	assert.Equal(t, time.Hour, sim.MaxInterval)
	assert.Equal(t, 30*time.Second, sim.HeartbeatPeriod)
}

// Решение симулятора по команде — как у прошивки (alveola_command_decide):
// интервал в 10–3600 с применяется, истёкшая, неизвестная и вне диапазона —
// FAILED с кодом.
func TestApplyCommand(t *testing.T) {
	t.Parallel()
	now := time.Now()
	ack, interval := sim.ApplyCommand(sim.Command{CommandID: "c", Kind: "SET_TELEMETRY_INTERVAL", TelemetryIntervalSec: 60,
		ExpiresAt: now.Add(time.Hour).UnixMilli()}, now)
	assert.Equal(t, sim.CommandAck{CommandID: "c", Status: "APPLIED", TelemetryIntervalSec: 60}, ack)
	assert.Equal(t, time.Minute, interval)
	for code, c := range map[string]sim.Command{
		"EXPIRED":          {Kind: "SET_TELEMETRY_INTERVAL", TelemetryIntervalSec: 60, ExpiresAt: now.Add(-time.Second).UnixMilli()},
		"UNSUPPORTED_KIND": {Kind: "REBOOT"},
		"INTERVAL_RANGE":   {Kind: "SET_TELEMETRY_INTERVAL", TelemetryIntervalSec: 5},
	} {
		ack, interval := sim.ApplyCommand(c, now)
		assert.Equal(t, "FAILED", ack.Status, code)
		assert.Equal(t, code, ack.Error)
		assert.Zero(t, interval)
	}
}

// Буфер показаний (FR-18b): час без связи при 30 с — 120 показаний в
// порядке измерения с отметкой «из буфера»; при переполнении вытесняются
// самые старые.
func TestBuffer(t *testing.T) {
	t.Parallel()
	b := sim.NewBuffer(sim.DefaultBufferSize)
	assert.GreaterOrEqual(t, sim.DefaultBufferSize*30, 2*3600, "FR-18b: не меньше 2 ч при 30 с")
	for i := range 120 {
		b.Push(sim.Telemetry{MeasuredAt: int64(i)})
	}
	assert.Equal(t, 120, b.Len())
	for i := range 120 {
		tm, ok := b.Peek()
		require.True(t, ok)
		assert.Equal(t, int64(i), tm.MeasuredAt)
		assert.True(t, tm.Buffered)
		b.Pop()
	}
	_, ok := b.Peek()
	assert.False(t, ok)
	small := sim.NewBuffer(3)
	for i := range 5 {
		small.Push(sim.Telemetry{MeasuredAt: int64(i)})
	}
	tm, _ := small.Peek()
	assert.Equal(t, int64(2), tm.MeasuredAt)
	assert.Equal(t, 2, small.Dropped)
}
