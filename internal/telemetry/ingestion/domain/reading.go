package domain

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// ErrSchemaInvalid — сообщение не разбирается либо не содержит
// обязательных полей (класс отказа SCHEMA_INVALID, 06-data-contracts.md,
// раздел 3.8). Адаптеры оборачивают ошибки разбора в это значение, и
// конвейер классифицирует отказ по errors.Is, не зная формата передачи
// (go-module-structure.md, раздел 2.2, следствие 1).
var ErrSchemaInvalid = errors.New("ingestion: сообщение не соответствует схеме")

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
