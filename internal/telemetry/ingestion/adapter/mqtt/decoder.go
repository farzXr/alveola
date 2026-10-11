package mqtt

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"alveola/internal/telemetry/ingestion/app/pipeline"
	"alveola/internal/telemetry/ingestion/domain"
)

// HeaderTopic — заголовок RawMessage с топиком MQTT сообщения.
const HeaderTopic = "mqtt_topic"

// payload — тело публикации устройства в devices/{device_id}/telemetry.
//
// Поля — те, что TelemetryRaw (06-data-contracts.md, раздел 3.1) получает
// от устройства, с теми же именами; device_id, mqtt_client_id и
// received_at устройство не передаёт: их проставляет приёмная сторона
// (топик, подтверждённый брокером, и время приёма). Обязательны три
// показания (в Avro-схеме — не null), остальное — по умолчанию:
//
//	{"measured_at": 1790845200000, "co2_ppm": 640.5, "temperature_c": 22.4,
//	 "humidity_pct": 45.1, "firmware_version": "0.1.0", "buffered": false}
//
// measured_at — миллисекунды UTC по часам устройства (timestamp-millis).
// Неизвестные поля игнорируются: новая прошивка с дополнительным полем
// не ломает приём старым сервером (совместимость в обе стороны, 06,
// раздел 6.1). Диапазоны значений проверяет домен (Reading.Validate,
// R0.6.1).
type payload struct {
	MeasuredAt      *int64   `json:"measured_at"`
	CO2PPM          *float32 `json:"co2_ppm"`
	TemperatureC    *float32 `json:"temperature_c"`
	HumidityPct     *float32 `json:"humidity_pct"`
	FirmwareVersion *string  `json:"firmware_version"`
	Buffered        *bool    `json:"buffered"`
}

// Decoder разбирает JSON-тело публикации устройства (реализует
// pipeline.Decoder).
type Decoder struct{}

var _ pipeline.Decoder = Decoder{}

// Decode разбирает сообщение. Устройство — из ключа (идентификатор,
// извлечённый из топика); тело — JSON payload. Строгая проверка схемы
// (R0.6.1): размер тела — до разбора, обязательные поля и типы — при
// разборе, диапазоны значений — Reading.Validate после него. Любая
// ошибка оборачивает domain.ErrSchemaInvalid и не содержит значений
// показаний.
func (Decoder) Decode(m pipeline.RawMessage) (domain.Reading, error) {
	deviceID, err := uuid.Parse(string(m.Key))
	if err != nil {
		return domain.Reading{}, fmt.Errorf("%w: идентификатор устройства в топике не UUID", domain.ErrSchemaInvalid)
	}
	if len(m.Value) > domain.MaxPayloadBytes {
		// Размер — до разбора: тело в мегабайт не должно разбираться
		// целиком ради того, чтобы быть отвергнутым.
		return domain.Reading{}, fmt.Errorf("%w: тело больше %d байт", domain.ErrSchemaInvalid, domain.MaxPayloadBytes)
	}
	var p payload
	dec := json.NewDecoder(bytes.NewReader(m.Value))
	if err := dec.Decode(&p); err != nil {
		return domain.Reading{}, fmt.Errorf("%w: тело не разбирается как JSON-объект показания: %s",
			domain.ErrSchemaInvalid, jsonProblem(err))
	}
	if dec.More() {
		return domain.Reading{}, fmt.Errorf("%w: после объекта показания есть данные", domain.ErrSchemaInvalid)
	}
	var missing []string
	if p.CO2PPM == nil {
		missing = append(missing, "co2_ppm")
	}
	if p.TemperatureC == nil {
		missing = append(missing, "temperature_c")
	}
	if p.HumidityPct == nil {
		missing = append(missing, "humidity_pct")
	}
	if len(missing) > 0 {
		return domain.Reading{}, fmt.Errorf("%w: нет обязательных полей %s",
			domain.ErrSchemaInvalid, strings.Join(missing, ", "))
	}
	r := domain.Reading{
		DeviceID:     deviceID,
		ReceivedAt:   m.ReceivedAt.UTC(),
		CO2PPM:       *p.CO2PPM,
		TemperatureC: *p.TemperatureC,
		HumidityPct:  *p.HumidityPct,
	}
	if p.MeasuredAt != nil {
		r.MeasuredAt = time.UnixMilli(*p.MeasuredAt).UTC()
	}
	if p.FirmwareVersion != nil {
		r.FirmwareVersion = *p.FirmwareVersion
	}
	if p.Buffered != nil {
		r.Buffered = *p.Buffered
	}
	if err := r.Validate(); err != nil {
		return domain.Reading{}, err
	}
	return r, nil
}

// jsonProblem — описание ошибки разбора без фрагмента тела: сообщение
// попадает в failure_message очереди неразобранных, где значений
// телеметрии быть не должно (06, раздел 3.8).
func jsonProblem(err error) string {
	switch e := err.(type) { //nolint:errorlint // типы ошибок encoding/json не оборачиваются
	case *json.SyntaxError:
		return fmt.Sprintf("синтаксическая ошибка на позиции %d", e.Offset)
	case *json.UnmarshalTypeError:
		return fmt.Sprintf("поле %s: ожидается %s", e.Field, e.Type)
	default:
		return "тело пустое или не объект"
	}
}

// DeviceFromTopic извлекает идентификатор устройства из топика
// devices/{device_id}/telemetry. Другой формат — пустая строка: такое
// сообщение уйдёт в очередь неразобранных как SCHEMA_INVALID.
func DeviceFromTopic(topic string) string {
	parts := strings.Split(topic, "/")
	if len(parts) != 3 || parts[0] != "devices" || parts[2] != "telemetry" {
		return ""
	}
	return parts[1]
}
