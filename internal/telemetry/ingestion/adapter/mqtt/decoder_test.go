package mqtt

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/telemetry/ingestion/app/pipeline"
	"alveola/internal/telemetry/ingestion/domain"
)

var received = time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)

func raw(key string, body string) pipeline.RawMessage {
	return pipeline.RawMessage{Key: []byte(key), Value: []byte(body), ReceivedAt: received}
}

func TestDecode_FullPayload(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	r, err := Decoder{}.Decode(raw(id.String(), `{"measured_at":1790845200123,"co2_ppm":640.5,
		"temperature_c":22.4,"humidity_pct":45.1,"firmware_version":"0.1.0","buffered":true,"rssi_dbm":-60}`))
	require.NoError(t, err, "неизвестное поле rssi_dbm игнорируется")
	assert.Equal(t, domain.Reading{
		DeviceID:        id,
		ReceivedAt:      received,
		MeasuredAt:      time.UnixMilli(1790845200123).UTC(),
		CO2PPM:          640.5,
		TemperatureC:    22.4,
		HumidityPct:     45.1,
		FirmwareVersion: "0.1.0",
		Buffered:        true,
	}, r)
}

func TestDecode_MinimalPayload(t *testing.T) {
	t.Parallel()
	r, err := Decoder{}.Decode(raw(uuid.NewString(), `{"co2_ppm":400,"temperature_c":-5,"humidity_pct":0}`))
	require.NoError(t, err)
	assert.True(t, r.MeasuredAt.IsZero(), "время устройства не передано")
	assert.False(t, r.Buffered)
	assert.InDelta(t, -5, r.TemperatureC, 0, "отрицательная температура — нормальное значение (06, раздел 5.3)")
}

// Любой дефект — domain.ErrSchemaInvalid, и в тексте ошибки нет значений
// показаний (06-data-contracts.md, раздел 3.8).
func TestDecode_Defects(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	for name, m := range map[string]pipeline.RawMessage{
		"не UUID в топике":       raw("device-1", `{"co2_ppm":1,"temperature_c":1,"humidity_pct":1}`),
		"не JSON":                raw(id, `co2=640`),
		"пустое тело":            raw(id, ``),
		"массив вместо объекта":  raw(id, `[640]`),
		"нет обязательного поля": raw(id, `{"co2_ppm":640,"temperature_c":22.5}`),
		"строка вместо числа":    raw(id, `{"co2_ppm":"640","temperature_c":22.5,"humidity_pct":45}`),
		"мусор после объекта":    raw(id, `{"co2_ppm":640,"temperature_c":22.5,"humidity_pct":45} {}`),
		// Строгая проверка схемы (R0.6.1): диапазоны, размер, типы.
		"CO₂ отрицательный":      raw(id, `{"co2_ppm":-640,"temperature_c":22.5,"humidity_pct":45}`),
		"CO₂ выше 40000":         raw(id, `{"co2_ppm":640640,"temperature_c":22.5,"humidity_pct":45}`),
		"температура выше 85":    raw(id, `{"co2_ppm":400,"temperature_c":640,"humidity_pct":45}`),
		"влажность выше 100":     raw(id, `{"co2_ppm":400,"temperature_c":22.5,"humidity_pct":640}`),
		"число вне float32":      raw(id, `{"co2_ppm":6.4e40,"temperature_c":22.5,"humidity_pct":45}`),
		"null вместо значения":   raw(id, `{"co2_ppm":null,"temperature_c":22.5,"humidity_pct":45}`),
		"время устройства 1970":  raw(id, `{"measured_at":-640,"co2_ppm":400,"temperature_c":22.5,"humidity_pct":45}`),
		"дробное время":          raw(id, `{"measured_at":1.5,"co2_ppm":400,"temperature_c":22.5,"humidity_pct":45}`),
		"buffered не логическое": raw(id, `{"co2_ppm":400,"temperature_c":22.5,"humidity_pct":45,"buffered":"yes"}`),
		"тело больше 2 КиБ": raw(id, `{"co2_ppm":640,"temperature_c":22.5,"humidity_pct":45,"pad":"`+
			strings.Repeat("x", 2048)+`"}`),
	} {
		_, err := Decoder{}.Decode(m)
		require.ErrorIs(t, err, domain.ErrSchemaInvalid, name)
		assert.NotContains(t, err.Error(), "640", "%s: значение показания в тексте ошибки", name)
	}
}

// Тело ровно предельного размера принимается: предел — включительно.
func TestDecode_PayloadLimit(t *testing.T) {
	t.Parallel()
	body := `{"co2_ppm":640,"temperature_c":22.5,"humidity_pct":45,"pad":"`
	body += strings.Repeat("x", 2048-len(body)-2) + `"}`
	require.Len(t, body, 2048)
	_, err := Decoder{}.Decode(raw(uuid.NewString(), body))
	require.NoError(t, err)
}

func TestDeviceFromTopic(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	assert.Equal(t, id, DeviceFromTopic("devices/"+id+"/telemetry"))
	for _, topic := range []string{"devices/" + id + "/heartbeat", "devices/" + id, "x/" + id + "/telemetry", "devices//telemetry/x"} {
		assert.Empty(t, DeviceFromTopic(topic), topic)
	}
}
