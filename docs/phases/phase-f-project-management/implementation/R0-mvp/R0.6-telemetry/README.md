# R0.6 — Телеметрия (EPIC-4, Telemetry Aggregation)

**Релиз:** [R0 — MVP / Walking Skeleton](../README.md)  
**Оглавление:** [../../README.md](../../README.md)

## Задачи этапа

Выполняются сверху вниз; столбец «Зависит от» перечисляет задачи, которые обязаны быть завершены раньше.

| ID | Задача | Результат | Зависит от | Трассировка |
|---|---|---|---|---|
| [R0.6.1](R0.6.1-schema-validation-dlq.md) | Валидация схемы сообщения; дефектные сообщения — в `failed_messages`, штатные отказы (устройство не привязано) — отсекаются на брокере | US-402 принят | [R0.2.10](../R0.2-platform/R0.2.10-failed-messages-dlq.md) | US-402, NFR-REL-2 |
| [R0.6.2](R0.6.2-aqi.md) | Полный расчёт AQI по `06-data-contracts.md`, раздел 5; fuzz-тесты монотонности под-индексов и границ шкалы 0..500 | Fuzz-тесты в CI | [R0.3.4](../R0.3-walking-skeleton/R0.3.4-ingestion-minimal.md) | FR-20 |
| [R0.6.3](R0.6.3-ingestion-full.md) | Приём телеметрии в полном объёме (интервал 10–3600 с, запись в пределах целевой задержки) | US-401 принят | [R0.6.1](R0.6.1-schema-validation-dlq.md), [R0.6.2](R0.6.2-aqi.md) | US-401, FR-18 |
| [R0.6.4](R0.6.4-delivery-integrity-metric.md) | Метрика сохранности: принятые брокером сообщения против прироста позиции во внутренней шине, оповещение при расхождении > 0,01 % за 5 минут | US-403 принят | [R0.6.3](R0.6.3-ingestion-full.md) | US-403, NFR-REL-1 |
| [R0.6.5](R0.6.5-clickhouse-retention-aggregates.md) | ClickHouse: TTL по колонке `retention_days` (пробный период — 14 дней), агрегаты часовые и суточные со своим TTL | Устаревшие показания удаляются TTL | [R0.6.3](R0.6.3-ingestion-full.md) | Р-7, FR-42 |
| [R0.6.6](R0.6.6-history.md) | История показаний с выбором разрешения (сырые, часовые, суточные) | US-902 (серверная часть) принят | [R0.6.5](R0.6.5-clickhouse-retention-aggregates.md) | US-902, FR-25 |
| [R0.6.7](R0.6.7-latest-readings.md) | Текущие показания и индекс по всем устройствам организации одним запросом, с признаком устаревания | US-905 (серверная часть) принят | [R0.6.3](R0.6.3-ingestion-full.md), [R0.5.5](../R0.5-devices/R0.5.5-presence-heartbeat.md) | US-905, FR-25a |

## Контрольная точка и примечания

**КТ-R0.6:** показание тестового устройства проходит конвейер приёма в
полном объёме: строгая проверка схемы TelemetryRaw с очередью
неразобранных для дефектов и отсечением штатных отказов брокером по
авторизационному hook приложения (US-402, NFR-REL-2); индекс по
методике 06, раздел 5, с версиями и fuzz-тестами свойств в CI (FR-20);
разрешение устройства из кэша Redis с номером привязки и записью в
ClickHouse в пределах целевой задержки (US-401, FR-18); сверка
«принято брокером ↔ позиция в шине» с оповещением `AL-INGEST-LOSS`
(US-403, NFR-REL-1); TTL по сроку тарифа и агрегаты со своим TTL (Р-7,
FR-37); история с выбором разрешения без молчаливого понижения (US-902)
и текущие показания с признаком устаревания, числом тревог и состоянием
подключения (US-905).

### Как убедиться, что КТ-R0.6 достигнута: автоматически

Предусловия: выполнены R0.6.1–R0.6.7, Docker запущен, promtool
установлен (`make tool-promtool`). Из корня репозитория:

| История / результат | Тест | Пакет |
|---|---|---|
| US-402, TC-NFR-REL2-01 | `TestIngestion_TC_NFR_REL2_01_InvalidMessageToDeadLetters`, `TestIngestion_Rejections`, `TestServe_BrokerRejectsSuspendedTenantDevice` | `./internal/telemetry/ingestion/adapter/bus/`, `./cmd/alveola/` |
| FR-20, TC-FR20-01 | `TestCalculate_TC_FR20_01_*`, `Fuzz*` | `./internal/telemetry/ingestion/domain/aqi/` |
| US-401, FR-18 | `TestIngestion_US401_RecordedWithinTargetLatency`, `TestIngestion_FR18_LongIntervalRereadsRegistry`, `TestIngestion_BindingChangeInvalidatesCache` | `./internal/telemetry/ingestion/adapter/bus/` |
| US-403, NFR-REL-1 | `TestIngestion_US403_BrokerAcceptedEqualsBusPosition`; модульные тесты правил | `./internal/telemetry/ingestion/adapter/bus/`; `make lint-alerts` |
| Р-7, TC-FR37-01…03 | `TestTTL_TC_FR37_01_03_*`, `TestUpdateRetention_TC_FR37_02_*` | `./internal/telemetry/aggregation/adapter/chquery/` |
| US-902, TC-FR25-01…03 | `TestHistory_TC_FR25_*`, `TestServe_US902_TelemetryHistory` | `./internal/telemetry/aggregation/adapter/chquery/`, `./cmd/alveola/` |
| US-905, TC-FR25a-01 | `TestIsStale_TC_FR25a_01`, `TestLatest`, `TestGetLatestReadings_OK`, `TestServe_TelemetryToClickHouseAndAlert` | `./internal/telemetry/aggregation/...`, `./internal/gateway/adapter/httpin/`, `./cmd/alveola/` |

```sh
go test -race -count=1 -tags=integration ./internal/telemetry/... ./internal/monitoring/app/alertquery/ \
  ./internal/scheduler/... ./migrations/clickhouse/
go test -race -count=1 -p 6 -tags=integration \
  -run 'TestServe_(BrokerRejects|US902|TelemetryToClickHouseAndAlert)' ./cmd/alveola/
make fuzz FUZZTIME=30s       # монотонность, непрерывность, границы 0..500
make lint-alerts             # AL-INGEST-LOSS: promtool check/test rules, реестр и плейбук
make test-contract           # в том числе getTelemetryHistory и getLatestReadings
```

Ожидается `ok` у каждого пакета и `SUCCESS` у promtool. Тесты с
testcontainers при перегруженном Docker иногда падают на старте
контейнера («context deadline exceeded») — повторить пакет отдельно.

### Сквозной сценарий вручную (локальное окружение)

Окружение и приложение — как в КТ-R0.5 (`cp .env.example .env`,
`make up && make migrate`, `make run`); привязанное устройство `$DEV` с
токеном `token.txt` — шаги 2 и 4 КТ-R0.5; переменные `api`, `A`, `ORG`
— владелец организации из КТ-R0.4. `make migrate` применяет миграцию
ClickHouse `0060501` (TTL и агрегаты).

1. **US-401 — приём и кэш.**

   ```sh
   go run ./test/devicesim --token-file token.txt --interval 10s &
   redis-cli HGETALL ingestion:resolve:$DEV        # g — номер привязки, valid 1
   curl -s localhost:9090/metrics | grep -E 'alveola_ingestion_(resolve_cache_total|store_latency_seconds_bucket\{le="3"\})'
   ```

2. **US-402 — дефект и штатный отказ.**

   ```sh
   TOKEN=$(awk -F= '/password/{print $2}' token.txt)
   mosquitto_pub -h localhost -p 1883 -V mqttv5 -q 1 -i $DEV -u $DEV -P $TOKEN \
     -t devices/$DEV/telemetry -m '{"co2_ppm":-5,"temperature_c":22,"humidity_pct":45}'
   docker compose -f deploy/compose/docker-compose.yml exec postgres psql -U postgres -d alveola \
     -c "SELECT failure_class, failure_message FROM platform.failed_messages ORDER BY failed_at DESC LIMIT 1"
   # SCHEMA_INVALID, co2_ppm: вне диапазона [0, 40000]
   ```

   Отвязать устройство (`api -X DELETE $A/organizations/$ORG/devices/$DEV`)
   — следующая публикация симулятора получает от брокера `Not
   authorized` (0x87), в очередь неразобранных ничего не добавляется.
   Привязать снова кодом из ответа отвязки — публикации принимаются.

3. **US-403 — сверка с брокером.**

   ```sh
   curl -s localhost:18083/api/v5/prometheus/data_integration | grep 'emqx_rule_matched{id="telemetry_received"}'
   curl -s localhost:9090/metrics | grep alveola_ingestion_bus_position_total
   # значения совпадают (с точностью до сообщений в обработке)
   ```

4. **US-905 — текущие показания.**

   ```sh
   api $A/organizations/$ORG/telemetry/latest | jq '.items[] | {aqi, aqiCategory, stale, activeAlertCount, connectivity}'
   kill %1; sleep 95
   api $A/organizations/$ORG/telemetry/latest | jq '.items[0] | {stale, connectivity}'
   # stale true: интервал устройства в реестре — запрошенный 30 с (симулятор применённый
   # интервал не подтверждает), три интервала — 90 с; connectivity offline, heartbeatTimeout
   ```

5. **US-902 — история.**

   ```sh
   FROM=$(date -u -v-1H +%Y-%m-%dT%H:%M:%SZ); TO=$(date -u -v+1M +%Y-%m-%dT%H:%M:%SZ)   # GNU date: -d '-1 hour'
   api "$A/organizations/$ORG/devices/$DEV/telemetry/history?from=$FROM&to=$TO&resolution=raw" | jq '.points | length'
   api "$A/organizations/$ORG/devices/$DEV/telemetry/history?from=$FROM&to=$TO" | jq '.points[] | {timestamp, samples, co2Ppm}'
   api "$A/organizations/$ORG/devices/$DEV/telemetry/history?from=2026-01-01T00:00:00Z&to=$TO&resolution=raw" | jq
   # 400 bad-request: allowedResolution day или hour, maxWindowSeconds 86400
   ```

6. **Р-7 — срок хранения.**

   ```sh
   docker compose -f deploy/compose/docker-compose.yml exec clickhouse clickhouse-client -q \
     "SELECT name, engine FROM system.tables WHERE database = 'telemetry'"
   # readings, readings_hourly, readings_daily и два представления; SHOW CREATE TABLE readings — TTL
   ```

### Примечания для следующих этапов

- **Порт `aggregationport.TelemetryAggregation`:** `GetLatestReadings`
  (`SiteFilter`; в ответе `Stale`, `ActiveAlertCount`; перечень — из
  реестра), `GetHistory` (`Resolution` RAW/HOUR/DAY, `MaxPoints`;
  отказ по окну — `apperr.BadRequest` с `apperr.WindowOf`), `UpdateRetention`.
  Порт целиком — `aggregation/app.Service`. Порт
  `monitoringport.MonitoringRules`: `ListAlerts` (организация, устройство,
  состояния, страница keyset по `alert_id`).
- **R0.7 (правила и тревоги):** `ListAlerts` расширяется полями `range`,
  `site_filter`, `kinds` вместе с их обработкой и REST `listAlerts`;
  открытые тревоги считаются по нему в текущих показаниях. Оценка правил
  идёт по `TelemetryValidated` (06, раздел 3.2): значения — `float32` в
  событии, при переводе в `float64` хвост двоичного представления
  (`1200.5` → `1200.5`, но `22.4` → `22.399999618530273`) — сравнивать с
  порогом по `float32` либо округлять до 0,1, иначе граничные значения
  срабатывают не так, как показаны пользователю. `aqi_formula_version`
  в событии — 2 для новых показаний (R0.6.2); правило по метрике `AQI`
  сравнивает число, версия — справочно. Показания из буфера
  (`buffered`) не должны порождать тревогу (R1.2.4).
- **R0.9.3 (дашборд):** `getLatestReadings` — `aqiCategory` (те же
  границы, что `classifyAqi`), `stale` (показать «устарело», значение
  не выдавать за текущее), `activeAlertCount`, `connectivity.status`
  (`unknown` — «нет сведений», не «не в сети»); фильтр `siteIds` до R1.3
  без `includeUnassigned=true` даёт пустой список.
- **R0.9.4 (график истории):** `getTelemetryHistory` — разрешение по
  умолчанию `hour`; окна: raw ≤ 24 ч, hour ≤ 90 суток, точки ≤ `maxPoints`
  (5000); на 400 перезапросить с `allowedResolution` (поле тела
  `HistoryRangeProblem`, не `detail`); `points` — `RawPoint` для raw и
  `AggregatePoint` (`avg`, `max`, `samples`) для hour и day; несколько
  версий в `aqiFormulaVersions` / `comparable: false` — отметить границу
  смены методики; пустой ряд с `availableFrom` — «данные доступны с …»,
  а не «нет показаний»; точка интервала со сменой методики приходит
  дважды (по версии).
- **R1.1 (mTLS) и R1.2.4:** hook брокера остаётся (сертификат не
  отражает приостановку организации); `certificate_serial_hex`
  передаётся в `ResolveDevice`, отказ `CERT_REVOKED` не кэшируется
  (10b/04).
- **R3/R1.4 (смена тарифа, расширение срока):** вместе со сменой
  модуль Device Identity обязан обновить `devices.retention_days`
  привязанных устройств — новые показания иначе несут прежний срок;
  существующие строки пересчитывает Cleaner планировщика по
  `tenant.status.changed` (`scheduler.retention`).
