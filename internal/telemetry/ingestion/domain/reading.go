package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// ErrSchemaInvalid — сообщение не разбирается, не содержит обязательных
// полей или содержит значение вне допустимого диапазона (класс отказа
// SCHEMA_INVALID, 06-data-contracts.md, раздел 3.8). Адаптеры оборачивают
// ошибки разбора в это значение, и конвейер классифицирует отказ по
// errors.Is, не зная формата передачи (go-module-structure.md, раздел
// 2.2, следствие 1).
var ErrSchemaInvalid = errors.New("ingestion: сообщение не соответствует схеме")

// Пределы строгой проверки показания (R0.6.1). Значение вне предела — не
// измерение, а дефект прошивки или датчика: такое показание не должно ни
// попасть в хранилище, ни сработать правилом, ни исказить индекс. Оно
// уходит в очередь неразобранных с классом SCHEMA_INVALID, а не
// отбрасывается (NFR-REL-2).
const (
	// MaxPayloadBytes — наибольший размер тела публикации. Ограничение
	// частоты брокера — 2 КБ/с на устройство (06, раздел 2.3): тело
	// крупнее не укладывается в устойчивый поток одного устройства и
	// означает дефект прошивки, а не показание (штатное тело — около
	// 120 байт).
	MaxPayloadBytes = 2048
	// MinCO2PPM, MaxCO2PPM — диапазон CO₂. Верхняя граница — точка, с
	// которой индекс постоянен и равен 500 (06, раздел 5.3: «при
	// x ≥ 40000 — 500»), она же — предел измерения датчика SCD41
	// тестового устройства. Отрицательная концентрация физически
	// невозможна.
	MinCO2PPM = 0
	MaxCO2PPM = 40000
	// MinTemperatureC, MaxTemperatureC — физический диапазон датчика:
	// «признак отказа — значение вне физического диапазона датчика (ниже
	// −40 или выше +85 °C для типового модуля)» (06, раздел 5.3).
	// Отрицательная температура внутри диапазона — нормальное значение.
	MinTemperatureC = -40
	MaxTemperatureC = 85
	// MinHumidityPct, MaxHumidityPct — относительная влажность по
	// определению.
	MinHumidityPct = 0
	MaxHumidityPct = 100
	// MaxFirmwareVersionLen — наибольшая длина версии прошивки в символах.
	MaxFirmwareVersionLen = 64
)

// Reading — показание устройства до проверки принадлежности (поля
// TelemetryRaw, 06-data-contracts.md, раздел 3.1; 10b/07-enricher.puml,
// Reading). Формат передачи сюда не проникает: разбор — работа адаптера.
type Reading struct {
	// DeviceID — устройство: идентификатор клиента MQTT, подтверждённый
	// брокером (токен на R0, CN сертификата с R1).
	DeviceID uuid.UUID
	// ReceivedAt — время приёма — доверенное, опорное: по нему ведутся
	// правила, группировка и срок хранения (observed_at).
	ReceivedAt time.Time
	// MeasuredAt — время по часам устройства, недоверенное; нулевое — не
	// передано.
	MeasuredAt   time.Time
	CO2PPM       float32
	TemperatureC float32
	HumidityPct  float32
	// FirmwareVersion — версия прошивки; пусто — не передана.
	FirmwareVersion string
	// Buffered — показание выгружено из буфера после потери связи (BR-22).
	Buffered bool
}

// Validate проверяет показание по пределам схемы. Ошибка оборачивает
// ErrSchemaInvalid и называет поля и нарушенные пределы, но не значения:
// текст попадает в failure_message очереди неразобранных, где значений
// телеметрии быть не должно (06, раздел 3.8).
//
// measured_at не сравнивается с текущим временем: часы устройства
// недоверенные по определению и ни на что, кроме справки, не влияют (06,
// раздел 3.2), — отвергается только время до 1970 года, которое не может
// быть показанием часов вовсе.
func (r Reading) Validate() error {
	var bad []string
	if r.DeviceID == uuid.Nil {
		bad = append(bad, "device_id: пустой идентификатор")
	}
	if r.ReceivedAt.IsZero() {
		bad = append(bad, "received_at: не задано")
	}
	if !r.MeasuredAt.IsZero() && r.MeasuredAt.Unix() <= 0 {
		bad = append(bad, "measured_at: не позже 1970-01-01")
	}
	check := func(field string, v float32, lo, hi float32) {
		// Отрицание «внутри диапазона», а не «меньше или больше»: NaN
		// не меньше и не больше ничего и прошёл бы вторую проверку.
		if !(v >= lo && v <= hi) {
			bad = append(bad, fmt.Sprintf("%s: вне диапазона [%g, %g]", field, lo, hi))
		}
	}
	check("co2_ppm", r.CO2PPM, MinCO2PPM, MaxCO2PPM)
	check("temperature_c", r.TemperatureC, MinTemperatureC, MaxTemperatureC)
	check("humidity_pct", r.HumidityPct, MinHumidityPct, MaxHumidityPct)
	if n := utf8.RuneCountInString(r.FirmwareVersion); n > MaxFirmwareVersionLen {
		bad = append(bad, fmt.Sprintf("firmware_version: длиннее %d символов", MaxFirmwareVersionLen))
	}
	if !utf8.ValidString(r.FirmwareVersion) || strings.ContainsFunc(r.FirmwareVersion, isControl) {
		bad = append(bad, "firmware_version: недопустимые символы")
	}
	if len(bad) > 0 {
		return fmt.Errorf("%w: %s", ErrSchemaInvalid, strings.Join(bad, "; "))
	}
	return nil
}

// isControl — управляющий символ: версия прошивки попадает в журналы и
// интерфейс, перевод строки в ней подделывал бы записи журнала.
func isControl(r rune) bool { return r < 0x20 || r == 0x7f }
