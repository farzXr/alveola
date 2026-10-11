package domain

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func valid() Reading {
	return Reading{
		DeviceID:     uuid.New(),
		ReceivedAt:   time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC),
		CO2PPM:       640,
		TemperatureC: 22.5,
		HumidityPct:  45,
	}
}

// Границы диапазонов включены: 0 и 40000 ppm, −40 и 85 °C, 0 и 100 % —
// допустимые показания.
func TestValidate_Bounds(t *testing.T) {
	t.Parallel()
	for name, mut := range map[string]func(*Reading){
		"штатное":            func(*Reading) {},
		"CO₂ 0":              func(r *Reading) { r.CO2PPM = MinCO2PPM },
		"CO₂ 40000":          func(r *Reading) { r.CO2PPM = MaxCO2PPM },
		"−40 °C":             func(r *Reading) { r.TemperatureC = MinTemperatureC },
		"85 °C":              func(r *Reading) { r.TemperatureC = MaxTemperatureC },
		"влажность 0":        func(r *Reading) { r.HumidityPct = MinHumidityPct },
		"влажность 100":      func(r *Reading) { r.HumidityPct = MaxHumidityPct },
		"время устройства":   func(r *Reading) { r.MeasuredAt = time.UnixMilli(1790845200000) },
		"версия прошивки":    func(r *Reading) { r.FirmwareVersion = "1.2.3-rc.1+esp32s3" },
		"версия 64 символа":  func(r *Reading) { r.FirmwareVersion = strings.Repeat("в", MaxFirmwareVersionLen) },
		"из буфера":          func(r *Reading) { r.Buffered = true },
		"отрицательная темп": func(r *Reading) { r.TemperatureC = -12.5 },
	} {
		r := valid()
		mut(&r)
		assert.NoError(t, r.Validate(), name)
	}
}

// Любое нарушение — ErrSchemaInvalid с именем поля; значение показания в
// текст ошибки не попадает (06, раздел 3.8).
func TestValidate_Defects(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		mut   func(*Reading)
		field string
	}{
		"CO₂ отрицательный":  {func(r *Reading) { r.CO2PPM = -1.25 }, "co2_ppm"},
		"CO₂ выше предела":   {func(r *Reading) { r.CO2PPM = 40000.5 }, "co2_ppm"},
		"CO₂ NaN":            {func(r *Reading) { r.CO2PPM = float32(math.NaN()) }, "co2_ppm"},
		"температура ниже":   {func(r *Reading) { r.TemperatureC = -40.25 }, "temperature_c"},
		"температура выше":   {func(r *Reading) { r.TemperatureC = 85.25 }, "temperature_c"},
		"температура +Inf":   {func(r *Reading) { r.TemperatureC = float32(math.Inf(1)) }, "temperature_c"},
		"влажность ниже":     {func(r *Reading) { r.HumidityPct = -0.75 }, "humidity_pct"},
		"влажность выше":     {func(r *Reading) { r.HumidityPct = 100.75 }, "humidity_pct"},
		"время до 1970":      {func(r *Reading) { r.MeasuredAt = time.UnixMilli(-5) }, "measured_at"},
		"нулевое время 1970": {func(r *Reading) { r.MeasuredAt = time.UnixMilli(0) }, "measured_at"},
		"нет устройства":     {func(r *Reading) { r.DeviceID = uuid.Nil }, "device_id"},
		"нет времени приёма": {func(r *Reading) { r.ReceivedAt = time.Time{} }, "received_at"},
		"длинная версия":     {func(r *Reading) { r.FirmwareVersion = strings.Repeat("1", MaxFirmwareVersionLen+1) }, "firmware_version"},
		"перевод строки":     {func(r *Reading) { r.FirmwareVersion = "1.0\nподделка" }, "firmware_version"},
		"неверный UTF-8":     {func(r *Reading) { r.FirmwareVersion = "1.0\xff" }, "firmware_version"},
	} {
		r := valid()
		c.mut(&r)
		err := r.Validate()
		require.ErrorIs(t, err, ErrSchemaInvalid, name)
		assert.Contains(t, err.Error(), c.field, name)
		for _, v := range []string{"1.25", "40000.5", "40.25", "85.25", "0.75", "100.75", "подделка"} {
			assert.NotContains(t, err.Error(), v, "%s: значение в тексте ошибки", name)
		}
	}
}

// Все нарушения перечисляются одним сообщением: разбор очереди не
// требует нескольких итераций «исправил одно — нашлось другое».
func TestValidate_AllViolations(t *testing.T) {
	t.Parallel()
	r := valid()
	r.CO2PPM, r.HumidityPct = -1, 101
	err := r.Validate()
	require.ErrorIs(t, err, ErrSchemaInvalid)
	assert.Contains(t, err.Error(), "co2_ppm")
	assert.Contains(t, err.Error(), "humidity_pct")
}
