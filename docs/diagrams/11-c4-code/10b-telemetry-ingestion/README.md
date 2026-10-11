# Level 4 — Telemetry Ingestion

**Контейнер уровня 3:** [`../../10-c4-component/10b-telemetry-ingestion.puml`](../../10-c4-component/10b-telemetry-ingestion.puml)
**Пакет:** `internal/telemetry/ingestion/`

Порядок файлов повторяет путь сообщения по конвейеру.

| # | Файл | Компонент на Level 3 | Пакет |
|---|---|---|---|
| 01 | [01-raw-consumer.puml](01-raw-consumer.puml) | Raw Consumer | `adapter/bus` |
| 02 | [02-avro-decoder.puml](02-avro-decoder.puml) | Avro Decoder | `adapter/avro` |
| 03 | [03-device-validator.puml](03-device-validator.puml) | Device Validator | `app/validate` |
| 04 | [04-validation-cache.puml](04-validation-cache.puml) | Validation Cache | `adapter/cache` |
| 05 | [05-binding-change-consumer.puml](05-binding-change-consumer.puml) | Binding Change Consumer | `adapter/bus` |
| 06 | [06-aqi-calculator.puml](06-aqi-calculator.puml) | AQI Calculator | `domain/aqi` |
| 07 | [07-enricher.puml](07-enricher.puml) | Enricher | `app/enrich` |
| 08 | [08-validated-producer.puml](08-validated-producer.puml) | Validated Producer | `adapter/bus` |
| 09 | [09-clickhouse-writer.puml](09-clickhouse-writer.puml) | ClickHouse Sink (отдельный потребитель со своей группой) | `adapter/chsink` |
| 10 | [10-failure-classifier.puml](10-failure-classifier.puml) | Failure Classifier | `domain/failure` |
| 11 | [11-dlq-producer.puml](11-dlq-producer.puml) | Dead Letter Producer | `adapter/bus` |

## Конвейер

```
telemetry.raw
  └─ Raw Consumer (01) → Avro Decoder (02) → Device Validator (03)
                                                 ↕ Validation Cache (04)
                                                 ↑ Binding Change Consumer (05)
       └─ AQI Calculator (06) → Enricher (07)
            └─ Validated Producer (08) → telemetry.validated.v1

  отказ на любом шаге → Failure Classifier (10) → Dead Letter Producer (11)

telemetry.validated.v1 (группа clickhouse-sink)
  └─ ClickHouse Sink (09) → вставка → фиксация смещения
```

Существенно: валидация (03) стоит **до** обогащения и записи. Тревога по
данным непривязанного устройства исключена архитектурно, а не проверкой
(FR-22).

Второе существенное: приёмник аналитического хранилища (09) — **не шаг
конвейера**, а отдельный потребитель проверенного топика со своей
группой и своим смещением. Шагом конвейера он был в прежней редакции, и
это давало молчаливую потерю: строки складывались в буфер, смещение
входного сообщения фиксировалось сразу, а отказ пода между сбросами
терял содержимое буфера — без очереди неразобранных, без отставания
группы и без оповещения.

## Сквозные артефакты

- [`../00-cross-cutting/tenant-isolation.md`](../00-cross-cutting/tenant-isolation.md) — обращения к PostgreSQL в конвейере отсутствуют (кроме таблицы неразобранных сообщений в R0–R1), но `tenant_id` из валидации попадает в ключ партиции

## Сквозные решения, затрагивающие этот контейнер

| Решение | Как применено |
|---|---|
| Р-4 (где считается индекс) | Индекс качества воздуха рассчитывается ЗДЕСЬ и нигде больше (06); потребители не пересчитывают (FR-20) |
| Р-7 (срок хранения) | `retention_days` приходит в сообщении и попадает в колонку таблицы показаний: срок хранения вычисляется по строке, а не по разделу |

## Две меры против межорганизационной утечки

Показание, записанное не той организации, — самый серьёзный дефект этого
контейнера (NFR-SEC-2). Против него действуют два независимых механизма:

1. **версия привязки** в кэше разрешения устройства (04) — работает при
   любом порядке и любой задержке событий;
2. **синхронный отзыв сертификата и разрыв сессии** при принудительной
   перепривязке (10f/12) — закрывает само подключение, а не только кэш.

Точечная инвалидация по событию и время жизни записи — третья и
четвёртая меры; полагаться на них как на основные нельзя, потому что
утверждение «устаревшая запись безвредна» неверно для перепривязки (04).
