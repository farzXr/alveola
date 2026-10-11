// Package chsink — приёмник аналитического хранилища (C4 L4
// 10b/09-clickhouse-writer.puml): ОТДЕЛЬНЫЙ потребитель
// telemetry.validated со своим учётом доставки, а не шаг конвейера
// приёма (06-data-contracts.md, раздел 2.2 и раздел 4.4, «Восстановление и
// пересчёт»).
//
// Доставка подтверждается шине только после подтверждённой вставки:
// отказ ClickHouse — повтор события шиной (а по исчерпании попыток —
// очередь неразобранных с replayable = true), а не молчаливая потеря.
//
// На R0–R1 шина доставляет события по одному (msgbus/inproc), и вставка —
// построчная; при нагрузке тестового контура это единицы вставок в
// секунду. Пакетная вставка со сбросом по времени и объёму (10b/09,
// FlushPolicy) появится вместе с Kafka на R2, где потребитель читает
// пакеты партиции.
package chsink

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/msgbus"
	"alveola/internal/telemetry/ingestion/port"
)

// Consumer — имя потребителя в шине (msgbus.Subscription.Consumer):
// своя группа, свой порядок, своя очередь неразобранных.
const Consumer = "ingestion.clickhouse-sink"

// Sink записывает проверенные показания в таблицу readings.
type Sink struct {
	conn driver.Conn
}

// New возвращает приёмник поверх соединения с базой телеметрии.
func New(conn driver.Conn) *Sink { return &Sink{conn: conn} }

// Subscription — подписка приёмника на telemetry.validated.
func (s *Sink) Subscription() msgbus.Subscription {
	return msgbus.Subscription{Topic: port.TopicTelemetryValidated, Consumer: Consumer, Handler: s.Handle}
}

// insertReading — вставка одной строки. Колонки — в порядке таблицы
// (migrations/clickhouse/0030401_telemetry_readings.sql).
const insertReading = `INSERT INTO readings (tenant_id, device_id, site_id, room, observed_at, measured_at,
	co2_ppm, temperature_c, humidity_pct, aqi, aqi_dominant_metric, aqi_formula_version, retention_days, buffered)`

// Handle записывает показание события e.
//
// Идемпотентность (10b/09, idempotencyRule): повтор доставки того же
// события отсекается ДО вставки токеном дедупликации, равным event_id
// (06-data-contracts.md, раздел 3.0); повтор того же показания с другим
// event_id (повторная обработка входного сообщения) схлопывается движком
// ReplacingMergeTree по ключу сортировки при слиянии.
func (s *Sink) Handle(ctx context.Context, e msgbus.Event) error {
	v, err := msgbus.Decode[port.TelemetryValidated](e)
	if err != nil {
		return err
	}
	var measured any
	if v.MeasuredAt != nil {
		measured = v.MeasuredAt.Time
	}
	var buffered uint8
	if v.Buffered {
		buffered = 1
	}
	aqi, errAQI := toUint16("aqi", v.AQI)
	version, errVersion := toUint8("aqi_formula_version", v.AQIFormulaVersion)
	retention, errRetention := toUint16("retention_days", v.RetentionDays)
	if err := errors.Join(errAQI, errVersion, errRetention); err != nil {
		// Значение не укладывается в тип колонки — дефект события, повтор
		// не поможет. Проверка — до PrepareBatch: подготовленный пакет
		// держит соединение пула до Send или Abort.
		return msgbus.Defect(msgbus.FailureSchemaInvalid, err)
	}

	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"insert_deduplication_token": e.ID.String(),
	}))
	batch, err := s.conn.PrepareBatch(ctx, insertReading)
	if err != nil {
		return unavailable(err)
	}
	if err := batch.Append(v.TenantID, v.DeviceID, v.SiteID, v.Room, v.ObservedAt.Time, measured,
		v.CO2PPM, v.TemperatureC, v.HumidityPct, aqi, v.AQIDominantMetric,
		version, retention, buffered); err != nil {
		// Пакет не отправлен: Abort возвращает соединение в пул, иначе оно
		// занято навсегда, и после исчерпания пула запись встаёт.
		return errors.Join(msgbus.Defect(msgbus.FailureSchemaInvalid, fmt.Errorf("строка readings: %w", err)),
			batch.Abort())
	}
	if err := batch.Send(); err != nil {
		return unavailable(err)
	}
	return nil
}

// toUint16 и toUint8 — значение события в беззнаковый тип колонки.
// Выход за диапазон — дефект события (индекс ограничен 0..500, срок
// хранения — сутками тарифа), и запись не должна молча усекать его.
func toUint16(field string, v int32) (uint16, error) {
	if v < 0 || v > math.MaxUint16 {
		return 0, fmt.Errorf("%s вне диапазона UInt16", field)
	}
	return uint16(v), nil
}

func toUint8(field string, v int32) (uint8, error) {
	if v < 0 || v > math.MaxUint8 {
		return 0, fmt.Errorf("%s вне диапазона UInt8", field)
	}
	return uint8(v), nil
}

// unavailable — отказ записи: временный (повтор с отсрочкой), класс
// DOWNSTREAM_UNAVAILABLE при исчерпании попыток.
func unavailable(err error) error {
	return apperr.Wrap(apperr.Unavailable, fmt.Errorf("ClickHouse: запись показания: %w", err))
}
