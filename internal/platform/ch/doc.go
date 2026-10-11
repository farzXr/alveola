// Package ch — клиент ClickHouse (clickhouse-go/v2) для записи и чтения
// телеметрии (13a-technology-stack.md, раздел 2.2; 06-data-contracts.md,
// раздел 4.4).
//
// Пакет отдаёт соединение драйвера (driver.Conn): запросы строят адаптеры
// модулей — приёмник аналитического хранилища конвейера приёма
// (telemetry/ingestion/adapter/chsink, R0.3.4) и чтение истории
// (telemetry/aggregation, R0.6.6). Изоляции на уровне строк в ClickHouse
// нет: каждый запрос чтения обязан содержать условие по tenant_id,
// которое ставит адаптер, а не вызывающий (R0.6.6).
package ch
