# Data Contracts — Kafka-схемы, модель данных и определение AQI

**Проект:** Alveola
**Версия документа:** 1.3
**Связанные документы:** SA (`docs/SA/`), `03-srs.md`, `13a-technology-stack.md`, `docs/diagrams/09-c4-container/09b-data-messaging-observability.puml`, `docs/diagrams/11-c4-code/00-cross-cutting/tenant-isolation.md`

---

## 1. Назначение

Документ фиксирует контракты данных трёх видов:

1. **Событийные схемы** — сообщения в топиках Kafka (регистрируются в Schema Registry, формат Avro)
2. **Реляционная модель** — ER-схема таблиц PostgreSQL по логическим схемам, плюс схема аналитического хранилища ClickHouse
3. **Определение производной метрики AQI** — формула, по которой платформа рассчитывает индекс качества воздуха

Все контракты подчиняются политике эволюции схем из раздела 6.

### 1.1 Словарь полей

Одно понятие — одно имя во всех трёх представлениях (REST, gRPC,
хранилище). Таблица — нормативный источник; расхождение в любом из трёх
мест является дефектом контракта, а не стилистическим разнообразием.

| Понятие | REST (OpenAPI) | gRPC (proto) | Хранилище |
|---|---|---|---|
| Идентификатор организации | `orgId` (в пути), `organizationId` (в теле) | `tenant_id` | `tenant_id` |
| Идентификатор площадки | `siteId` | `site_id` | `site_id` |
| Измеренное значение, вызвавшее тревогу | `Alert.value` | `Alert.value` | `ALERTS.value` |
| Порог правила, зафиксированный на момент тревоги | `Alert.threshold` | `Alert.threshold` | `ALERTS.threshold` |
| Метрика правила, зафиксированная на момент тревоги | `Alert.metric` | `Alert.metric` | `ALERTS.metric` |
| Номер напоминания | `Alert.repeatIndex` | `repeat_index` | `ALERTS.repeat_index` |
| Кто подтвердил тревогу | `Alert.acknowledgedByUserId` | `acknowledged_by_user_id` | `ALERTS.acknowledged_by_user_id` |
| Кто выполнил действие (любое: административное, пользовательское, автоматическое) | `Actor` (`actor.type` + `actor.id`) | `actor` (`actor_type` + `actor_id`) | `AUDIT_LOG.actor_type`, `AUDIT_LOG.actor_id` |
| Интервал передачи телеметрии, запрошенный | `Device.requestedTelemetryIntervalSec` | `requested_telemetry_interval_sec` | `DEVICES.requested_telemetry_interval_sec` |
| Интервал передачи телеметрии, подтверждённый устройством | `Device.reportedTelemetryIntervalSec` | `reported_telemetry_interval_sec` | `DEVICES.reported_telemetry_interval_sec` |
| Причина подавления уведомления | `NotificationDelivery.suppressionReason` | `suppression_reason` | `NOTIFICATION_DELIVERIES.suppression_reason` |
| Версия привязки устройства | `Device.bindingGeneration` | `binding_generation` | `DEVICES.binding_generation` |
| Срок хранения телеметрии | `retentionDays` | `retention_days` | `retention_days` |

Правило преобразования: REST — `camelCase`, gRPC и SQL — `snake_case`,
одна и та же основа слова. Исключение только одно и оно историческое:
параметр пути `orgId` короче `organizationId` и уже зафиксирован во всех
путях API.

---

## 2. Поток телеметрии: откуда берётся `tenant_id`

### 2.1 Проблема

Устройство получает операционный сертификат на этапе bootstrap (FR-13),
**до** привязки к организации (FR-14). Сертификат удостоверяет `device_id`
и ничего не знает об организации. Более того, принадлежность устройства
организации может измениться в любой момент — при отвязке (FR-17) или
принудительной перепривязке (FR-34). Kafka Connect (MQTT Source Connector)
— это транспортный мост, он не выполняет обогащение сообщений и не имеет
доступа к реестру устройств.

Следовательно, **`tenant_id` физически не может присутствовать в сообщении
на участке «устройство → MQTT → Kafka Connect → Kafka»**. Любая схема,
требующая его там, нереализуема.

### 2.2 Решение: двухступенчатый конвейер

```mermaid
flowchart LR
    D["Устройство<br/>(mTLS, device_id)"] -->|"MQTT: devices/{device_id}/telemetry"| M[EMQX]
    M --> KC["Kafka Connect<br/>(MQTT Source)"]
    KC -->|"key = device_id"| T1["telemetry.raw<br/>БЕЗ tenant_id"]
    T1 --> TI["Telemetry Ingestion"]
    TI -.->|"ValidateDevice<br/>(кэш в Redis)"| DI["Device Identity"]
    TI -->|"key = tenant_id+device_id"| T2["telemetry.validated<br/>tenant_id + site_id + AQI"]
    T2 --> MR["Monitoring & Rules"]
    T2 --> SNK["ClickHouse Sink<br/>(своя consumer group)"]
    SNK -->|"запись, затем commit offset"| CH[(ClickHouse)]
    T2 --> DR["Device Runtime<br/>(работа датчика)"]
    D -->|"MQTT: devices/{device_id}/heartbeat"| M
    KC -->|"key = device_id"| HB["device.heartbeat<br/>БЕЗ tenant_id"]
    HB --> DR
    TI -->|"дефект данных"| DLQ["telemetry.raw.dlq"]
```

**Признак живости идёт мимо конвейера приёма.** Он не содержит показаний,
не требует расчёта индекса и не нуждается в разрешении организации:
Device Runtime получает соответствие «устройство → организация и
площадка» из реестра устройств при запуске (тем же вызовом, которым
засевает индекс обхода) и поддерживает его по `device.binding.changed`.
Проводить поток частотой раз в 30 секунд на устройство через конвейер
приёма означало бы удвоить его нагрузку ради данных, которые конвейер
не обогащает.

Telemetry Ingestion — **единственная точка разрешения организации по устройству**. Он:

1. читает `telemetry.raw` (ключ — `device_id`);
2. вызывает `ValidateDevice(device_id, certificate_serial_hex)` у Device
   Identity, получая `tenant_id`, `site_id`, `retention_days`,
   `binding_generation`, признак привязки, статус организации и статус
   сертификата (результат кэшируется в Redis на 60 с; инвалидация — по
   событию `device.binding.changed`, см. раздел 3.6);
3. отклоняет сообщения, не прошедшие проверку, — с разделением по классу
   отказа: дефекты идут в `telemetry.raw.dlq`, штатные состояния
   (непривязанное устройство, приостановленная организация) отсекаются
   раньше, на брокере (раздел 3.8);
4. рассчитывает AQI (раздел 5) — ровно один раз на сообщение;
5. публикует `telemetry.validated` с ключом `tenant_id + device_id`.

Запись в ClickHouse выполняет **отдельный потребитель**
`telemetry.validated`, а не сам конвейер приёма: смещение обязано
фиксироваться после подтверждённой вставки, иначе падение пода теряет
буфер (раздел 4.4, «Восстановление и пересчёт»).

**Следствия, которые нужно назвать явно:**

- Monitoring & Rules подписан на `telemetry.validated`, а **не** на
  `telemetry.raw`. Тревогу больше невозможно вызвать непроверенными
  данными — это приводит фактический поток в соответствие с Context Map
  (`Device Identity → Telemetry Ingestion → Monitoring & Rules`).
- Telemetry Ingestion становится **последовательным звеном на пути
  тревоги**. Это осознанный компромисс: валидация принадлежности
  устройства важнее, чем экономия одного звена. Следствия учтены в
  Каталоге SLO (доступность Ingestion повышена до 99,95 %) и в Модели
  надёжности.
- `NFR-SCAL-1` выполняется начиная с `telemetry.validated`. Формулировка
  «партиционирование по `tenant_id`» при этом неточна и заменена:
  **ключ сообщения содержит `tenant_id`, порядок гарантирован в пределах
  устройства**. Устройства одной организации распределяются по разным
  партициям — именно это и требуется для параллельной обработки; данные
  одной организации в одной партиции создали бы горячую партицию.
- При перепривязке устройства (`ForceRebind`) смена `tenant_id`
  вступает в силу для всех последующих сообщений автоматически, потому
  что организация разрешается на лету, а не «зашита» в сертификат. Устранение
  окна кэша при этом обеспечивается `binding_generation`, а не
  истечением TTL: подробнее — раздел 3.6.

### 2.3 Ограничение интенсивности (noisy neighbor)

Так как в `telemetry.raw` пишет **единственный producer — Kafka
Connect**, квоты Kafka `per-client` не способны различить тенантов.
Ограничение «шумного соседа» применяется на **EMQX** (NFR-SEC-6):

| Уровень | Механизм EMQX | Значение |
|---|---|---|
| Устройство | `limiter.client.messages_rate` | 0,2 сообщения/с в среднем, всплеск до 5 |
| Устройство | `limiter.client.bytes_rate` | 2 КБ/с в среднем, всплеск до 32 КБ |
| Слушатель (узел) | `limiter.listener.messages_rate` | Защита узла в целом: 2000 сообщений/с |
| Слушатель (узел) | `limiter.listener.max_conn_rate` | 50 подключений/с — против флуда TLS-рукопожатий |

Три уточнения, без которых таблица вводит в заблуждение:

**Лимит задаётся на устройство, а не на организацию.** Группа лимитера по
`tenant_id` нереализуема: брокер `tenant_id` не знает — по замыслу
изоляции (раздел 2.1) он оперирует только `device_id` из Common Name
сертификата. Квота организации выражается через число устройств: квота
тарифа ограничивает их количество, а лимит на устройство — интенсивность
каждого.

**Частоту ограничивает limiter, а не ACL.** ACL брокера решает, разрешена
ли публикация в топик; интенсивность к его компетенции не относится.
Формулировки «EMQX ACL — частота публикации» исправлены здесь и в
`13a-technology-stack.md`, раздел 11.3.

**Значения выведены из расчётной нагрузки, а не взяты по умолчанию.**
Штатный интервал телеметрии — 30 с, то есть 0,033 сообщения/с на
устройство. Прежнее значение 2 сообщения/с давало шестидесятикратный
запас: организация со 100 устройствами могла легально выдать 200
сообщений/с — вчетверо больше расчётного пика всей платформы
(NFR-PERF-4). Принятое значение 0,2 сообщения/с оставляет шестикратный
запас, допускает минимальный настраиваемый интервал 10 с (FR-18) и
всплеск при выгрузке буфера устройства после потери связи.

Квоты Kafka при этом сохраняются, но с другой целью — защита от
аномального поведения самих сервисов-потребителей, а не организаций.

---

## 3. Топики Kafka и Avro-схемы

| Топик | Ключ партиционирования | Producer | Consumer(s) |
|---|---|---|---|
| `telemetry.raw.v1` | `device_id` | Kafka Connect (MQTT Source) | Telemetry Ingestion |
| `telemetry.validated.v1` | `tenant_id` + `device_id` | Telemetry Ingestion | Monitoring & Rules; ClickHouse Sink; Device Runtime (признак живости) |
| `device.presence.v1` | `device_id` | EMQX (webhook подключения и отключения) | Device Runtime |
| `device.heartbeat.v1` | `device_id` | Kafka Connect (MQTT Source, топик `devices/+/heartbeat`) | Device Runtime |
| `device.status.changed.v1` | `tenant_id` + `device_id` | Device Runtime | Monitoring & Rules |
| `device.binding.changed.v1` | `device_id` | Device Identity | Telemetry Ingestion (инвалидация кэша), Device Runtime, Monitoring & Rules |
| `tenant.status.changed.v1` | `tenant_id` | Tenant Management | Device Identity (денормализация статуса), Notifications |
| `alerts.events.v1` | `alert_id` | Monitoring & Rules | Notifications |
| `rules.changed.v1` | `tenant_id` | Monitoring & Rules | Monitoring & Rules (рассылка инвалидации кэша), Tenant Management (счётчик правил площадки для FR-59) |
| `site.lifecycle.changed.v1` | `tenant_id` | Tenant Management | Device Identity (запрет закрепления за площадкой в архиве), Monitoring & Rules (удаление правил удалённой площадки), Gateway (инвалидация кэша решений) |
| `tenant.member.changed.v1` | `tenant_id` | Tenant Management | Notifications (удаление контактных каналов и настроек исключённого участника), Gateway (инвалидация кэша решений) |
| `notifications.requested.v1` | `tenant_id` | Tenant Management, Identity & Access | Notifications |

Соглашение об именовании: `<домен>.<сущность>.<событие>.v<N>`. Номер
версии в имени топика меняется только при несовместимой смене схемы,
когда переход через Schema Registry невозможен (раздел 6); совместимые
изменения версии топика не меняют.

Восемь решений в этой таблице требуют пояснения.

**`device.status.changed` не потребляется Notifications напрямую.**
Тревога о потере связи (FR-23) формируется Monitoring & Rules, как и
любая другая тревога, — иначе она не имела бы идентификатора, состояния,
дедупликации и возможности подтверждения.

**События тревоги — один топик, а не два.** Прежнее разделение
(`alerts.triggered` и `alerts.lifecycle`) не давало порядка между
срабатыванием, напоминанием и подтверждением: Kafka упорядочивает
сообщения внутри партиции одного топика, а между топиками порядка нет.
Практическое следствие — напоминание (`repeat_index > 0`) могло прийти
после `ACKNOWLEDGED` и уйти пользователю, что нарушает FR-29. Один топик
`alerts.events` со union-схемой (раздел 3.4) и ключом `alert_id`
упорядочивает все события одной тревоги строго.

**`site.lifecycle.changed` — каскад по событию вместо внешнего ключа.**
Площадка принадлежит схеме `tenants`, устройства — схеме `devices`,
правила — схеме `rules`; внешнего ключа между схемами нет (раздел 4.1.1),
поэтому каскадное удаление СУБД недоступно. Удаление площадки выполняется
в два шага: пометка «в архиве» (после неё закрепление новых устройств
отклоняется) и, когда закреплённых устройств не осталось, само удаление.
Оба перехода публикуются этим топиком. Односторонность существенна: до
этой редакции Tenant Management опрашивал реестр устройств и владельца
правил **синхронными вызовами**, а те, в свою очередь, обращались к нему
за пределами тарифа — то есть образовывался цикл вызовов, при котором
отказ любой из сторон делал недоступной другую. Событие заменяет
синхронный опрос: Tenant Management ведёт счётчик устройств на площадку
как проекцию потока `device.binding.changed`, а последствия удаления
выполняют владельцы соответствующих данных.

**`tenant.member.changed` — событие исключения участника.** Персональные
данные участника хранятся в двух схемах: почта и имя — в `tenants`,
телефон и токены уведомлений — в `notifications`. Исключение участника
обязано прекратить обработку и там и там, но удалять строки чужой схемы
Tenant Management не может. Без этого события контактные каналы
оставались, и исключённый участник продолжал получать оповещения об
организации, из которой его исключили, — то есть данные площадки
продолжали покидать контур после прекращения доступа. Событие
публикуется из исходящей таблицы в той же транзакции, что и
анонимизация.

**`rules.changed` — топик, у которого производитель и потребитель — один
сервис.** Это выглядит избыточным и требует обоснования. Изменение
правила должно сбросить кэш эффективных наборов на **всех** репликах
Monitoring & Rules, а не только на той, которая обслужила запрос: на
остальных удалённое или отключённое правило продолжало бы порождать
тревоги. Прямой вызов между репликами требовал бы их обнаружения и
поимённой адресации, механизм публикации Redis не даёт гарантии доставки
(реплика, потерявшая соединение, об инвалидации не узнает), а оповещение
средствами PostgreSQL (`LISTEN`/`NOTIFY`) теряется при переподключении и
не сохраняется. Топик даёт то, что нужно: каждая реплика читает его
**своей** группой потребителей, то есть получает все сообщения, и
восстанавливает пропущенное после обрыва по сохранённому смещению. Время
жизни записи кэша (30 с) остаётся страховкой на случай отказа рассылки, а
не основным механизмом.

**Ключ — `alert_id`, а не `tenant_id`.** Ключ `tenant_id` отправлял бы все
тревоги крупной организации в одну партицию, создавая горячую партицию и
блокируя обработку остальных организаций за медленной. `alert_id`
распределяет нагрузку и сохраняет ровно ту гарантию порядка, которая
нужна: события **одной** тревоги идут последовательно.

**Присутствие устройства — отдельный топик.** Прежде источник события
подключения и отключения не был определён вовсе: Device Runtime ничего не
потреблял, а признак живости брался только из телеметрии. Транспорт —
webhook EMQX (`$SYS`-события подключения и отключения клиента) в Kafka
через тот же коннектор; `tenant_id` в нём отсутствует по той же причине,
что и в `telemetry.raw`, и разрешается Device Runtime вызовом
`GetDeviceMetadata`.

**Статус организации — событие, а не межсхемный запрос.** Конвейер приёма
обязан отклонять телеметрию приостановленной организации, но
межсхемный `JOIN devices × tenants` после разделения сервисов невозможен.
Статус денормализован в `devices.DEVICES.tenant_status` и обновляется
потребителем `tenant.status.changed` (`tenant-isolation.md`, строка И-4).

### 3.0 Конверт сообщения: обязательные заголовки Kafka

Тело сообщения описывается схемой Avro, **метаданные — заголовками
Kafka**. Заголовки обязательны для всех топиков без исключения; продюсер,
не заполнивший хотя бы один, считается некорректным, и это проверяется
интеграционным тестом `TC-NFR-REL2-03`.

| Заголовок | Тип значения | Назначение |
|---|---|---|
| `event_id` | UUIDv7 в текстовом виде | Идемпотентность. При at-least-once и переигрывании DLQ одно и то же сообщение доставляется повторно; потребитель, для которого повтор небезопасен, отсекает его по `event_id`. UUIDv7 выбран из-за монотонности: он же служит естественным порядком при разборе инцидента |
| `event_type` | строка, например `alveola.alert.v1.AlertTriggered` | Разбор union-схемы (`alerts.events`) без предварительной десериализации |
| `traceparent` | W3C Trace Context | Сквозной трейс через асинхронную границу (`13a-technology-stack.md`, раздел 7) |
| `tracestate` | W3C Trace Context | То же, необязателен |
| `tenant_id` | UUID в текстовом виде | Маршрутизация и фильтрация без десериализации тела. **Отсутствует** в `telemetry.raw` и `device.presence` — там он неизвестен по построению |
| `schema_id` | int32 | Идентификатор схемы в реестре. Дублирует префикс Confluent wire format в теле; вынесен в заголовок, чтобы инструменты разбора инцидентов не декодировали тело |
| `producer` | строка | Имя и версия сервиса-продюсера. Нужен при разборе: «кто прислал сообщение, которое не разбирается» |

Идемпотентность записи в ClickHouse обеспечивается не заголовком, а
`insert_deduplication_token`, равным `event_id` (раздел 4.4).

**Поля `schema_version` внутри тела сообщения удалены.** Прежде они
присутствовали в большинстве схем одновременно с заголовком `schema_id`.
Это не просто дублирование: поле версии внутри сообщения бесполезно по
построению — чтобы его прочитать, сообщение нужно сначала разобрать, то
есть уже знать версию схемы. Версию определяет `schema_id` из заголовка,
и он единственный источник истины. Второе следствие удаления:
совместимость схем перестаёт зависеть от ручного увеличения числа в поле,
которое легко забыть.

Отвергнутая альтернатива: CloudEvents в режиме binary content mode для
Kafka. Даёт те же поля под стандартными именами (`ce_id`, `ce_type`,
`ce_source`), но добавляет обязательные `ce_specversion` и `ce_source` без
практического применения внутри одной системы и требует библиотеки на
каждом языке. Перечень выше — подмножество CloudEvents по смыслу, поэтому
переход на него при необходимости остаётся механическим.

### 3.1 `telemetry.raw` — TelemetryRaw.avsc

```json
{
  "type": "record",
  "name": "TelemetryRaw",
  "namespace": "alveola.telemetry.v1",
  "doc": "Сырое показание, как оно пришло с устройства. tenant_id отсутствует намеренно — см. раздел 2.1.",
  "fields": [
    { "name": "device_id", "type": "string", "doc": "CN операционного сертификата, проставляется EMQX" },
    { "name": "mqtt_client_id", "type": "string" },
    { "name": "received_at", "type": { "type": "long", "logicalType": "timestamp-millis" }, "doc": "Время приёма брокером — доверенное" },
    { "name": "measured_at", "type": { "type": "long", "logicalType": "timestamp-millis" }, "doc": "Время по часам устройства — недоверенное, может расходиться" },
    { "name": "co2_ppm", "type": "float" },
    { "name": "temperature_c", "type": "float" },
    { "name": "humidity_pct", "type": "float" },
    { "name": "firmware_version", "type": ["null", "string"], "default": null },
    { "name": "certificate_serial_hex", "type": ["null", "string"], "default": null, "doc": "Серийный номер клиентского сертификата, проставляется EMQX как user property. Нужен ValidateDevice для проверки, что предъявлен действующий сертификат, а не отозванный ранее. null допустим только в R0, где mTLS ещё не включён" },
    { "name": "buffered", "type": "boolean", "default": false, "doc": "true — показание выгружено из буфера устройства после потери связи (BR-22); используется, чтобы не порождать тревогу по устаревшему значению" }
  ]
}
```

Поле `certificate_serial_hex` появилось здесь потому, что
`ValidateDeviceRequest` его требует, а заполнить его иначе нечем: реестр
устройств не знает, какой именно сертификат предъявлен в текущей сессии.
Проставляет его брокер из свойств TLS-соединения.

### 3.2 `telemetry.validated` — TelemetryValidated.avsc

```json
{
  "type": "record",
  "name": "TelemetryValidated",
  "namespace": "alveola.telemetry.v1",
  "doc": "Показание, для которого подтверждена принадлежность организации и рассчитан AQI.",
  "fields": [
    { "name": "tenant_id", "type": "string" },
    { "name": "device_id", "type": "string" },
    { "name": "site_id", "type": ["null", "string"], "default": null, "doc": "Площадка устройства на момент приёма; null — устройство нераспределено (FR-54)" },
    { "name": "room", "type": ["null", "string"], "default": null, "doc": "Свободная подпись помещения внутри площадки — деталь отображения, не единица разграничения доступа" },
    { "name": "observed_at", "type": { "type": "long", "logicalType": "timestamp-millis" }, "doc": "Опорное время: = received_at исходного сообщения. По нему ведутся правила, группировка и TTL" },
    { "name": "measured_at", "type": ["null", { "type": "long", "logicalType": "timestamp-millis" }], "default": null, "doc": "Время по часам устройства, если оно его передало. Сохраняется для восстановления хода накопленных показаний и для оценки расхождения часов; в правилах, группировке и TTL НЕ участвует — недоверенные часы иначе управляли бы сроком хранения" },
    { "name": "co2_ppm", "type": "float" },
    { "name": "temperature_c", "type": "float" },
    { "name": "humidity_pct", "type": "float" },
    { "name": "aqi", "type": "int", "doc": "Сводный индекс 0..500, см. раздел 5" },
    { "name": "aqi_dominant_metric", "type": { "type": "enum", "name": "Metric", "symbols": ["UNKNOWN", "CO2_PPM", "TEMPERATURE_C", "HUMIDITY_PCT"], "default": "UNKNOWN" } },
    { "name": "aqi_formula_version", "type": "int", "default": 1, "doc": "Версия методики расчёта — см. 5.4" },
    { "name": "retention_days", "type": "int", "doc": "Срок хранения по тарифу организации на момент приёма. Передаётся именно здесь: TTL ClickHouse вычисляется по колонке строки (решение Р-7), и без этого поля в колонку попал бы 0, то есть вся телеметрия удалялась бы при первом же слиянии" },
    { "name": "buffered", "type": "boolean", "default": false }
  ]
}
```

`retention_days` и `site_id` приходят в конвейер приёма из того же
ответа `ValidateDevice`, что и `tenant_id`: иного источника тарифного
срока в конвейере нет.

**Два времени, а не одно.** `observed_at` — опорное время приёма
брокером; по нему вычисляются выдержка правил, группировка в
агрегатах и срок хранения. `measured_at` — время по часам устройства,
необязательное. Прежняя редакция время устройства отбрасывала, и это
давало наблюдаемый дефект: устройство, потерявшее связь на час,
выгружает накопленные показания пачкой, все они получают практически
одинаковое `observed_at`, и час измерений превращается в точку на
графике без возможности восстановить порядок. Поэтому время устройства
сохраняется — но только как справочное: недоверенные часы, влияющие на
срок хранения, означали бы либо мгновенное удаление показаний, либо их
хранение неограниченно долго. Признак `buffered` при этом остаётся: он
отвечает на вопрос «это показание пришло с задержкой», тогда как
`measured_at` отвечает на вопрос «когда именно оно измерено».

### 3.3 `device.presence` — DevicePresence.avsc

Событие подключения и отключения клиента MQTT. Источник — webhook EMQX;
`tenant_id` отсутствует по тем же причинам, что в `telemetry.raw`.

```json
{
  "type": "record",
  "name": "DevicePresence",
  "namespace": "alveola.device.v1",
  "fields": [
    { "name": "device_id", "type": "string", "doc": "clientid сессии = CN сертификата" },
    { "name": "event", "type": { "type": "enum", "name": "PresenceEvent", "symbols": ["UNKNOWN", "CONNECTED", "DISCONNECTED_CLEAN", "DISCONNECTED_ABNORMAL"], "default": "UNKNOWN" } },
    { "name": "occurred_at", "type": { "type": "long", "logicalType": "timestamp-millis" } },
    { "name": "node", "type": ["null", "string"], "default": null, "doc": "Узел кластера брокера — для разбора инцидентов" }
  ]
}
```

### 3.3a `device.heartbeat` — DeviceHeartbeat.avsc

```json
{
  "type": "record",
  "name": "DeviceHeartbeat",
  "namespace": "alveola.device.v1",
  "doc": "Отдельный признак живости с постоянным периодом 30 секунд (FR-18a). tenant_id отсутствует по той же причине, что в telemetry.raw: сертификат выдаётся до привязки.",
  "fields": [
    { "name": "device_id", "type": "string", "doc": "CN операционного сертификата, проставляется EMQX" },
    { "name": "sent_at", "type": { "type": "long", "logicalType": "timestamp-millis" }, "doc": "Время по часам устройства — справочно" },
    { "name": "received_at", "type": { "type": "long", "logicalType": "timestamp-millis" }, "doc": "Опорное время: именно по нему вычисляется срок, после которого устройство считается потерявшим связь" },
    { "name": "firmware_version", "type": ["null", "string"], "default": null },
    { "name": "uptime_sec", "type": ["null", "long"], "default": null },
    { "name": "rssi_dbm", "type": ["null", "int"], "default": null }
  ]
}
```

**Зачем отдельный поток, а не приход показаний.** Интервал передачи
показаний настраивается от 10 до 3600 секунд (FR-18). Если признаком
живости служит показание, то при интервале больше порога обнаружения
устройство обязательно становится «молчащим» между двумя передачами и
возвращается при следующей: при интервале 300 секунд оно «мерцает»
каждые пять минут, и каждый цикл порождает тревогу о потере связи и её
закрытие. Отдельный поток с постоянным периодом снимает зависимость
порога от пользовательской настройки, и обязательство NFR-PERF-3
(обнаружение ≤ 90 с) становится выполнимым при любом интервале.

**Откуда Device Runtime берёт `tenant_id`.** Ни в этом потоке, ни в
`device.presence` организации нет — брокер знает только идентификатор
клиента. Device Runtime получает её при запуске из реестра устройств
(перечень привязанных устройств своих шардов, он же засевает индекс
обхода) и поддерживает актуальной по `device.binding.changed`.
Обращаться за организацией на каждое сообщение нельзя: при парке в
десятки тысяч устройств это вызов каждые 30 секунд на каждое.

### 3.4 `device.status.changed` — DeviceStatusChanged.avsc

```json
{
  "type": "record",
  "name": "DeviceStatusChanged",
  "namespace": "alveola.device.v1",
  "fields": [
    { "name": "tenant_id", "type": "string" },
    { "name": "device_id", "type": "string" },
    { "name": "site_id", "type": ["null", "string"], "default": null, "doc": "Площадка устройства на момент смены статуса. Без неё тревога о потере связи создаётся без площадки, и Operator площадки её не получает (FR-58)" },
    { "name": "status", "type": { "type": "enum", "name": "DeviceStatus", "symbols": ["UNKNOWN", "ONLINE", "OFFLINE", "SENSOR_SILENT"], "default": "UNKNOWN" }, "doc": "UNKNOWN — сведений нет (устройство привязано, признаков живости ещё не приходило); SENSOR_SILENT — связь есть, показания не приходят дольше трёх интервалов передачи" },
    { "name": "reason", "type": { "type": "enum", "name": "StatusReason", "symbols": ["UNKNOWN", "HEARTBEAT_TIMEOUT", "CLEAN_DISCONNECT", "NOT_RETURNED_AFTER_MAINTENANCE", "RECONNECT", "CERTIFICATE_REVOKED", "DEVICE_UNBOUND", "TENANT_SUSPENDED", "SENSOR_TIMEOUT"], "default": "UNKNOWN" }, "doc": "NOT_RETURNED_AFTER_MAINTENANCE — устройство отключилось штатно и не вернулось к ожидаемому сроку: без этой причины штатно отключённое и отказавшее устройство не порождало тревоги никогда" },
    { "name": "last_seen_at", "type": { "type": "long", "logicalType": "timestamp-millis" } },
    { "name": "changed_at", "type": { "type": "long", "logicalType": "timestamp-millis" } }
  ]
}
```

Поле `reason` существенно: тревога о потере связи (FR-23) выпускается
только при `HEARTBEAT_TIMEOUT`. При `CLEAN_DISCONNECT` тревога не
создаётся, а при `CERTIFICATE_REVOKED`, `DEVICE_UNBOUND` и
`TENANT_SUSPENDED` активные тревоги устройства **закрываются** (переход в
`RESOLVED`): иначе они остались бы в состоянии `FIRING` навсегда, потому
что устройство уже не вернётся в сеть под этой организацией.

### 3.5 `alerts.events` — AlertEvent.avsc

Один топик со union-схемой: порядок событий одной тревоги гарантирован
партицией по `alert_id` (раздел 3). Разбор варианта — по заголовку
`event_type` без предварительной десериализации.

```json
{
  "type": "record",
  "name": "AlertEvent",
  "namespace": "alveola.alert.v1",
  "doc": "alert_id присваивается Monitoring & Rules и далее не переприсваивается (FR-22c).",
  "fields": [
    { "name": "alert_id", "type": "string" },
    { "name": "tenant_id", "type": "string" },
    { "name": "seq", "type": "long", "doc": "Монотонный номер события внутри тревоги. Потребитель отбрасывает сообщение с seq меньше уже обработанного — защита от переупорядочивания при переигрывании DLQ" },
    { "name": "occurred_at", "type": { "type": "long", "logicalType": "timestamp-millis" } },
    { "name": "payload", "type": [
        {
          "type": "record",
          "name": "AlertTriggered",
          "fields": [
            { "name": "device_id", "type": "string" },
            { "name": "site_id", "type": ["null", "string"], "default": null, "doc": "Площадка устройства на момент срабатывания — снимок (FR-57). Отбор получателей выполняется по ТЕКУЩЕЙ площадке устройства, см. authorization-model.md, раздел 1.1" },
            { "name": "rule_id", "type": ["null", "string"], "default": null, "doc": "null для системных тревог (потеря связи), у которых нет пользовательского правила" },
            { "name": "kind", "type": { "type": "enum", "name": "AlertKind", "symbols": ["UNKNOWN", "THRESHOLD_BREACH", "DEVICE_OFFLINE"], "default": "UNKNOWN" } },
            { "name": "severity", "type": { "type": "enum", "name": "AlertSeverity", "symbols": ["UNKNOWN", "INFO", "WARNING", "CRITICAL"], "default": "UNKNOWN" } },
            { "name": "metric", "type": ["null", { "type": "enum", "name": "AlertMetric", "symbols": ["UNKNOWN", "CO2_PPM", "TEMPERATURE_C", "HUMIDITY_PCT", "AQI"], "default": "UNKNOWN" }], "default": null },
            { "name": "value", "type": ["null", "double"], "default": null },
            { "name": "threshold", "type": ["null", "double"], "default": null, "doc": "Порог правила на момент срабатывания — снимок: правило может быть изменено или удалено позже" },
            { "name": "dedup_key", "type": "string", "doc": "tenant_id:device_id:rule_id:kind — ключ подавления ПОВТОРНОЙ ТРЕВОГИ внутри Monitoring & Rules. Ключом идемпотентности Notifications НЕ является: он одинаков у всех напоминаний одной тревоги и у нового инцидента после RESOLVED" },
            { "name": "repeat_index", "type": "int", "default": 0, "doc": "0 — первичное оповещение, >0 — напоминание по неподтверждённой тревоге" }
          ]
        },
        {
          "type": "record",
          "name": "AlertStateChanged",
          "fields": [
            { "name": "state", "type": { "type": "enum", "name": "AlertState", "symbols": ["UNKNOWN", "FIRING", "ACKNOWLEDGED", "RESOLVED"], "default": "UNKNOWN" } },
            { "name": "resolution", "type": ["null", { "type": "enum", "name": "AlertResolution", "symbols": ["UNKNOWN", "RECOVERY_CONFIRMED", "MANUAL", "DEVICE_ONLINE", "DEVICE_UNBOUND", "RULE_DELETED"], "default": "UNKNOWN" }], "default": null, "doc": "Заполняется при переходе в RESOLVED" },
            { "name": "actor_type", "type": { "type": "enum", "name": "ActorType", "symbols": ["UNKNOWN", "PLATFORM_OPERATOR", "USER", "SYSTEM"], "default": "UNKNOWN" }, "doc": "Кто выполнил переход. Пара actor_type + actor_id — то же описание актора, что в журнале аудита и в контрактах gRPC: одно понятие под одним именем" },
            { "name": "actor_id", "type": ["null", "string"], "default": null, "doc": "Не заполняется при actor_type = SYSTEM: переход выполнен автоматикой, и идентификатора пользователя за ним нет" }
          ]
        }
      ]
    }
  ]
}
```

**Ключ идемпотентности Notifications — пара `(alert_id, repeat_index)`, а
не `dedup_key`.** Прежняя формулировка приводила к двум дефектам:
напоминания подавлялись как повторы (у них тот же `dedup_key`), и новый
инцидент по тому же правилу после `RESOLVED` тоже подавлялся. `dedup_key`
остаётся ключом подавления **внутри** Monitoring & Rules — он отвечает на
вопрос «есть ли уже открытая тревога по этому правилу», а не «отправляли
ли мы уже это оповещение».

### 3.6 `device.binding.changed` — DeviceBindingChanged.avsc

```json
{
  "type": "record",
  "name": "DeviceBindingChanged",
  "namespace": "alveola.device.v1",
  "fields": [
    { "name": "device_id", "type": "string" },
    { "name": "change_kind", "type": { "type": "enum", "name": "BindingChangeKind", "symbols": ["UNKNOWN", "BOUND", "UNBOUND", "FORCE_REBOUND", "SITE_ASSIGNED", "SITE_DETACHED", "SITE_CHANGED"], "default": "UNKNOWN" }, "doc": "Потребители реагируют по-разному: смена площадки не требует инвалидации привязки, но требует инвалидации кэша области действия" },
    { "name": "previous_tenant_id", "type": ["null", "string"], "default": null },
    { "name": "current_tenant_id", "type": ["null", "string"], "default": null, "doc": "null = устройство отвязано" },
    { "name": "previous_site_id", "type": ["null", "string"], "default": null },
    { "name": "current_site_id", "type": ["null", "string"], "default": null },
    { "name": "binding_generation", "type": "long", "doc": "Монотонный счётчик привязок устройства. Кэш валидации принимает запись только с generation больше текущей — без этого потерянное или задержанное событие оставляет в кэше чужую организацию, см. 10b/04" },
    { "name": "certificate_revoked", "type": "boolean", "default": false },
    { "name": "changed_at", "type": { "type": "long", "logicalType": "timestamp-millis" } }
  ]
}
```

### 3.7 `notifications.requested` — NotificationRequested.avsc

Путь для уведомлений, не связанных с тревогой: письмо-приглашение (FR-7),
сообщение Owner о неудачном списании (FR-43), код подтверждения канала
связи (FR-28). Без этого топика вход Notifications ограничен `alerts.*`, и
перечисленные требования нереализуемы.

```json
{
  "type": "record",
  "name": "NotificationRequested",
  "namespace": "alveola.notification.v1",
  "fields": [
    { "name": "request_id", "type": "string", "doc": "Ключ идемпотентности доставки" },
    { "name": "tenant_id", "type": "string" },
    { "name": "template", "type": { "type": "enum", "name": "SystemTemplate", "symbols": ["UNKNOWN", "INVITATION", "PAYMENT_FAILED", "SUBSCRIPTION_SUSPENDED", "CHANNEL_VERIFICATION", "DATA_EXPORT_READY", "RETENTION_DOWNGRADE_WARNING"], "default": "UNKNOWN" } },
    { "name": "recipient", "type": [
        { "type": "record", "name": "RecipientUser", "fields": [ { "name": "user_id", "type": "string" } ] },
        { "type": "record", "name": "RecipientAddress", "fields": [
            { "name": "channel", "type": { "type": "enum", "name": "ChannelKind", "symbols": ["UNKNOWN", "EMAIL", "SMS", "PUSH"], "default": "UNKNOWN" } },
            { "name": "address", "type": "string", "doc": "Адрес в открытом виде — для приглашения, у которого получателя ещё нет в системе" }
          ] }
      ]
    },
    { "name": "params", "type": { "type": "map", "values": "string" }, "doc": "Подстановки шаблона. Персональные данные сверх адреса сюда не помещаются" },
    { "name": "requested_at", "type": { "type": "long", "logicalType": "timestamp-millis" } }
  ]
}
```

Системные уведомления обходят настройки «Не беспокоить» и предпочтения
каналов: адресат и канал заданы в самом событии. Правило подавления по
DND применяется только к оповещениям о тревогах.

### 3.8 Dead Letter Queue

**DLQ есть у каждого топика, который потребляется**, то есть у семи из
восьми (`device.presence` потребляется Device Runtime, у него DLQ тоже
есть; DLQ нет у самих DLQ-топиков):

| Топик | DLQ | Кто производит в DLQ |
|---|---|---|
| `telemetry.raw.v1` | `telemetry.raw.dlq.v1` | Telemetry Ingestion |
| `telemetry.validated.v1` | `telemetry.validated.dlq.v1` | Monitoring & Rules, ClickHouse Sink |
| `device.presence.v1` | `device.presence.dlq.v1` | Device Runtime |
| `device.heartbeat.v1` | — | Device Runtime: потеря отдельного признака живости безвредна — следующий придёт через 30 с; очередь неразобранных для потока такой частоты сама стала бы нагрузкой |
| `device.status.changed.v1` | `device.status.changed.dlq.v1` | Monitoring & Rules |
| `device.binding.changed.v1` | `device.binding.changed.dlq.v1` | Telemetry Ingestion, Device Runtime, Monitoring & Rules |
| `tenant.status.changed.v1` | `tenant.status.changed.dlq.v1` | Device Identity, Notifications |
| `alerts.events.v1` | `alerts.events.dlq.v1` | Notifications |
| `rules.changed.v1` | `rules.changed.dlq.v1` | Tenant Management. Для Monitoring & Rules очередь не нужна — потеря сообщения инвалидации ограничена временем жизни записи кэша; для Tenant Management она означает расхождение счётчика правил площадки, то есть ложный отказ либо ложное разрешение удаления площадки (FR-59), и требует разбора |
| `site.lifecycle.changed.v1` | `site.lifecycle.changed.dlq.v1` | Device Identity, Monitoring & Rules |
| `tenant.member.changed.v1` | `tenant.member.changed.dlq.v1` | Notifications |
| `notifications.requested.v1` | `notifications.requested.dlq.v1` | Notifications |

Прежний перечень («каждый топик имеет DLQ», но названы четыре из шести) и
использование несуществующего `alerts.dlq` в диаграммах уровня 3
исправлены. Топика `alerts.triggered.dlq` больше нет: события тревог
слиты в один топик.

**DLQ — путь для дефектов, а не для штатных состояний.** Ранее в DLQ
уходили сообщения непривязанных устройств и приостановленных
организаций, то есть штатный поток каждые 30 секунд на каждое такое
устройство. Это исправлено разделением:

| Класс | Куда идёт | Почему |
|---|---|---|
| `SCHEMA_INVALID`, `OTHER` | DLQ | Данные испорчены, повтор не поможет, нужен разбор человеком |
| `DEVICE_UNKNOWN` | DLQ, но с подавлением повторов по `device_id` (одно сообщение в час) | Признак ошибки провижининга или попытки подключения постороннего устройства — сведения нужны, но не 120 раз в час на устройство |
| `DEVICE_UNBOUND`, `DEVICE_BLOCKED`, `TENANT_SUSPENDED`, `TENANT_BLOCKED` | **Отсекается ACL и авторизационным hook брокера**, до Kafka не доходит | Штатное состояние, а не отказ: у устройства без привязки нет права публиковать. Счётчик отказов — метрика брокера |
| `CERT_REVOKED`, `CERT_EXPIRED` | Отсекается брокером при TLS-рукопожатии | То же |
| `DOWNSTREAM_UNAVAILABLE`, `RULE_SET_UNAVAILABLE` | **Не DLQ:** пауза партиции с экспоненциальным отступом (`PauseFetchPartitions`) | Отправка всего потока в DLQ при недоступности зависимости приводит к тому, что переигранные показания приходят вне порядка и ломают `for_duration` и гистерезис оценки порогов |

```json
{
  "type": "record",
  "name": "DeadLetterEnvelope",
  "namespace": "alveola.dlq.v1",
  "fields": [
    { "name": "original_topic", "type": "string" },
    { "name": "original_partition", "type": "int" },
    { "name": "original_offset", "type": "long" },
    { "name": "original_key", "type": ["null", "bytes"], "default": null, "doc": "Ключ как есть, в байтах: он не обязан быть валидной строкой UTF-8" },
    { "name": "original_payload", "type": "bytes" },
    { "name": "original_headers", "type": { "type": "map", "values": "bytes" }, "doc": "Конверт исходного сообщения целиком (раздел 3.0), включая event_id и traceparent: без него переигранное сообщение теряет идемпотентность и трассировку" },
    { "name": "failure_class", "type": { "type": "enum", "name": "FailureClass", "symbols": [
        "UNKNOWN", "SCHEMA_INVALID", "DEVICE_UNKNOWN", "DEVICE_UNBOUND", "DEVICE_BLOCKED",
        "CERT_REVOKED", "CERT_EXPIRED", "TENANT_BLOCKED", "TENANT_SUSPENDED",
        "RULE_SET_UNAVAILABLE", "DOWNSTREAM_UNAVAILABLE", "PERSIST_FAILED", "OTHER"
      ], "default": "UNKNOWN" } },
    { "name": "failure_message", "type": "string", "doc": "Текст для человека. Персональные данные и значения телеметрии сюда не помещаются" },
    { "name": "replayable", "type": "boolean", "doc": "Выводится из failure_class, но сохраняется явно: оператор при разборе видит решение, а не воспроизводит классификацию" },
    { "name": "consumer_group", "type": "string", "doc": "Кто именно не смог обработать: у одного топика несколько потребителей" },
    { "name": "failed_at", "type": { "type": "long", "logicalType": "timestamp-millis" } },
    { "name": "retry_count", "type": "int", "default": 0 }
  ]
}
```

Перечень `FailureClass` — **единый** для всех сервисов; частные наборы в
`device-identity.proto` и в диаграммах уровня 4 приведены к нему.

`failure_class` разделяет два принципиально разных случая: ошибку данных
(переигрывать бессмысленно) и временную недоступность зависимости
(сообщение подлежит повторной обработке — плейбук в `13-runbook.md`).
Значение `UNKNOWN` первым символом каждого перечисления обязательно: без
него добавление нового символа ломает потребителей, собранных со старой
схемой (раздел 6).

---

## 4. Модель данных

### 4.1 ER-модель PostgreSQL

Логическое разделение по схемам (единый HA-кластер, см. `docs/SA/04-component-deployment.md`).

**Условные обозначения на диаграмме.** Пометка `FK` стоит только у
**внутрисхемных** внешних ключей. Связи, пересекающие границу схемы,
подписаны `ref` и внешним ключом **не** реализованы: правило «в схему
пишет только её владелец» (раздел 4.2) делает межсхемный ключ
антипаттерном, а после выделения сервисов на R2 — ещё и нереализуемым.
Целостность таких ссылок обеспечивается поведением (раздел 4.1.1).
Прежняя редакция диаграммы проставляла `FK` в том числе межсхемным
ссылкам, противореча собственному же обоснованию.

```mermaid
erDiagram
    TENANTS ||--o{ USERS : "имеет"
    TENANTS ||--o{ INVITATIONS : "рассылает"
    TENANTS ||--o{ SUBSCRIPTIONS : "оплачивает"
    TENANTS ||--o{ DATA_REQUESTS : "запрашивает"
    TENANTS ||--o{ SITES : "делит на площадки"
    SITES ||--o{ USER_SITE_ROLES : "область действия"
    USERS ||--o{ USER_SITE_ROLES : "имеет роль на площадке"
    TENANTS ||..o{ DEVICES : "ref: владеет"
    SITES ||..o{ DEVICES : "ref: объединяет"
    TENANTS ||..o{ RULES : "ref: настраивает"
    SITES ||..o{ RULES : "ref: правило площадки"
    DEVICES ||--|| DEVICE_CLAIMS : "подтверждается"
    DEVICES ||--o{ DEVICE_CERTIFICATES : "использует"
    DEVICES ||..o{ RULES : "ref: для устройства"
    RULES ||..o{ ALERTS : "ref: порождает"
    DEVICES ||..o{ ALERTS : "ref: по устройству"
    ALERTS ||..o{ NOTIFICATION_DELIVERIES : "ref: доставляется"
    USERS ||..o{ CONTACT_CHANNELS : "ref: владеет"
    USERS ||..|| NOTIFICATION_PREFERENCES : "ref: настраивает"
    CONTACT_CHANNELS ||--o{ NOTIFICATION_DELIVERIES : "адресат"

    TENANTS {
        uuid tenant_id PK
        string name
        string plan
        string status
        jsonb custom_limit_override
        timestamp trial_ends_at
        timestamp created_at
        timestamp deletion_scheduled_at
    }
    USERS {
        uuid user_id PK
        uuid tenant_id FK
        string idp_subject_id UK
        string email
        string display_name
        string org_role
        string status
        timestamp joined_at
    }
    SITES {
        uuid site_id PK
        uuid tenant_id FK
        string name
        string description
        timestamp created_at
        timestamp archived_at
    }
    USER_SITE_ROLES {
        uuid grant_id PK
        uuid tenant_id FK
        uuid user_id FK
        uuid site_id FK
        string role
        uuid granted_by_user_id
        timestamp granted_at
    }
    INVITATIONS {
        uuid invitation_id PK
        uuid tenant_id FK
        string email
        string role
        string token_hash
        uuid invited_by_user_id
        string status
        timestamp expires_at
        timestamp accepted_at
    }
    SUBSCRIPTIONS {
        uuid subscription_id PK
        uuid tenant_id FK
        string plan
        string provider
        string provider_subscription_id
        string status
        int billed_device_count
        timestamp period_start
        timestamp period_end
        timestamp grace_period_ends_at
    }
    DATA_REQUESTS {
        uuid request_id PK
        uuid tenant_id FK
        string kind
        string status
        uuid requested_by_user_id
        string export_uri
        timestamp requested_at
        timestamp due_at
        timestamp completed_at
    }
    DEVICES {
        uuid device_id PK
        uuid tenant_id
        uuid site_id
        string serial_number UK
        string room
        string status
        string tenant_status
        int requested_telemetry_interval_sec
        int reported_telemetry_interval_sec
        bigint binding_generation
        int retention_days
        timestamp provisioned_at
        timestamp bound_at
        timestamp unbound_at
    }
    DEVICE_CLAIMS {
        uuid device_id PK
        string claim_code_hmac
        int failed_attempts
        timestamp locked_until
        timestamp rotated_at
    }
    DEVICE_CERTIFICATES {
        uuid certificate_id PK
        uuid device_id FK
        string serial_hex UK
        string fingerprint_sha256
        string status
        string revocation_reason
        timestamp issued_at
        timestamp expires_at
        timestamp revoked_at
    }
    RULES {
        uuid rule_id PK
        uuid tenant_id
        uuid device_id
        uuid site_id
        string scope
        string metric
        string operator
        double value
        double hysteresis_value
        int for_duration_sec
        int repeat_interval_sec
        string severity
        boolean enabled
        timestamp created_at
        timestamp updated_at
        timestamp deleted_at
    }
    ALERTS {
        uuid alert_id PK
        uuid tenant_id
        uuid device_id
        uuid site_id
        uuid rule_id
        string kind
        string state
        string resolution
        string dedup_key
        string severity
        string metric
        double value
        double threshold
        bigint seq
        int repeat_index
        timestamp triggered_at
        timestamp acknowledged_at
        uuid acknowledged_by_user_id
        timestamp resolved_at
    }
    CONTACT_CHANNELS {
        uuid channel_id PK
        uuid user_id
        uuid tenant_id
        string channel
        string push_provider
        bytes address_ciphertext
        bytes address_hmac
        string address_masked
        string verification_status
        string consent_version
        timestamp consent_at
        timestamp verified_at
        timestamp revoked_at
    }
    NOTIFICATION_PREFERENCES {
        uuid user_id PK
        uuid tenant_id
        jsonb enabled_channels
        time dnd_from
        time dnd_to
        string dnd_timezone
        string critical_channel_during_dnd
    }
    NOTIFICATION_DELIVERIES {
        uuid delivery_id PK
        uuid tenant_id
        uuid site_id
        uuid alert_id
        uuid user_id
        uuid channel_id FK
        string channel
        string status
        string suppression_reason
        string address_masked
        string provider_message_id
        string failure_reason
        int attempt
        int repeat_index
        timestamp sent_at
        timestamp delivered_at
    }
    AUDIT_LOG {
        uuid audit_id PK
        uuid tenant_id
        bytes tenant_name_ciphertext
        string actor_type
        string actor_id
        string action
        string target_type
        string target_id
        string reason_code
        jsonb before_state_ciphertext
        jsonb after_state_ciphertext
        string phase
        uuid correlation_id
        string outcome
        timestamp occurred_at
    }
```

**AUDIT_LOG не имеет внешнего ключа на TENANTS.** Организация удаляется
через 30 дней после отмены подписки (BR-20), а журнал аудита обязан
пережить это удаление и остаться неизменяемым (NFR-AUD-1). Поэтому
`tenant_id` хранится как обычное значение. Каскадное удаление к журналу
неприменимо в принципе — запись в журнале не является «данными
организации», она является свидетельством действия
(`08-threat-model-and-data-protection.md`, раздел 2.4).

Три решения в этой таблице вытекают из противоречия «журнал неизменяем,
но записи обязаны быть обезличены после удаления организации» (FR-47).
Обезличить запись **после** её создания невозможно: `UPDATE` отозван
правами и запрещён триггером — в этом и состоит неизменяемость.

1. **Персональные данные в журнале шифруются ключом организации**
   (`tenant_name_ciphertext`, `before_state_ciphertext`,
   `after_state_ciphertext`). Ключ хранится в OpenBao; при удалении данных
   организации уничтожается **ключ**, а не записи. Записи остаются
   неизменяемыми и при этом нечитаемыми — обезличивание достигается
   криптографически (crypto-shredding).
2. **Свободный текст заменён кодом.** Поле `reason` было произвольной
   строкой, куда оператор мог внести что угодно, включая персональные
   данные, не подпадающие под шифрование. Вместо него `reason_code` из
   закрытого перечня; уточнение — в шифруемом `after_state_ciphertext`.
3. **Актор описан парой полей.** `support_operator_id` предполагал, что
   любое действие совершает сотрудник платформы; при этом в журнал пишут
   действия Owner (FR-55) и автоматики (Scheduler, Alertmanager). Пара
   `actor_type` (`PLATFORM_OPERATOR | USER | SYSTEM`) и `actor_id`
   выражает все три случая. Разделение журналов — в разделе 4.2.

Поля `phase`, `correlation_id` и `outcome` поддерживают двухфазную запись
«начало операции → результат»: без них длительная административная
операция либо не попадает в журнал до завершения, либо попадает дважды без
связи между записями.

### 4.1.1 Площадки и область действия роли

Сущности `SITES` и `USER_SITE_ROLES` реализуют BR-28 — разграничение
доступа по объектам внутри организации (FR-53…FR-60,
`docs/SA/10-role-policy.md`).

**Ограничения целостности, обязательные к реализации в миграции:**

| Ограничение | Причина |
|---|---|
| `SITES.tenant_id` + частичный `UNIQUE (tenant_id, name) WHERE archived_at IS NULL` | Имя площадки уникально внутри организации, но не глобально. Индекс **частичный**: полный не позволил бы создать площадку с именем ранее архивированной, то есть архивация навсегда занимала бы имя |
| `USER_SITE_ROLES`: `UNIQUE (tenant_id, user_id, site_id)`, `CHECK role IN ('ADMIN','OPERATOR','VIEWER')` | Одна роль на пользователя и площадку. Перечисление вместо `CHECK role <> 'OWNER'`: последнее пропускало любую опечатку, лишь бы она не была словом `OWNER` |
| `USERS`: `UNIQUE (tenant_id, user_id)`; `SITES`: `UNIQUE (tenant_id, site_id)` | Технически избыточно при первичных ключах `user_id` и `site_id`, но **обязательно**: композитный внешний ключ `USER_SITE_ROLES (tenant_id, user_id)` требует уникального индекса именно по этой паре колонок в родительской таблице |
| `USER_SITE_ROLES` — композитные `FK (tenant_id, user_id)` и `(tenant_id, site_id)` | Пользователь и площадка обязаны принадлежать одной организации. Обе таблицы в схеме `tenants`, ключи внутрисхемные |
| `DEVICES.site_id` — nullable, **без внешнего ключа** (см. ниже) | Устройство закрепляется не более чем за одной площадкой (FR-54) |
| `RULES.site_id` — nullable, **без внешнего ключа** (см. ниже) | Правило площадки (FR-21c) |
| `RULES`: `CHECK (scope = 'DEVICE' AND device_id IS NOT NULL AND site_id IS NULL) OR (scope = 'SITE' AND site_id IS NOT NULL AND device_id IS NULL)` | Правило относится либо к устройству, либо к площадке, но не к обоим (FR-21c) |
| `RULES.deleted_at` — мягкое удаление | Жёсткое удаление правила либо роняет ссылку `ALERTS.rule_id`, либо (при каскаде) стирает журнал тревог, что нарушает FR-31. Правило помечается удалённым, из набора оценки исключается, активные тревоги закрываются с `resolution = RULE_DELETED` |
| `ALERTS`: частичный `UNIQUE (tenant_id, dedup_key) WHERE state IN ('FIRING','ACKNOWLEDGED')` | Глобальный `UNIQUE` по `dedup_key` **запрещал бы повторную тревогу**: после `RESOLVED` новое нарушение того же правила не смогло бы создать запись, и FR-22/FR-23 срабатывали бы ровно один раз за всё время жизни правила. Частичный индекс подавляет дубликат только среди **открытых** тревог — ровно то, что требуется |
| `ALERTS.metric`, `ALERTS.threshold` | Снимок метрики и порога на момент срабатывания. Без них журнал тревог становится нечитаемым после изменения или удаления правила, а поля `Alert.metric` и `Alert.threshold` контракта REST заполнять нечем |
| `ALERTS.site_id`, `NOTIFICATION_DELIVERIES.site_id` | Снимок площадки. Без них фильтрация по площадке (FR-57, FR-58) невыполнима, и Operator площадки видит либо тревоги всей организации, либо ничего |
| `ALERTS.seq` | Монотонный номер события внутри тревоги, публикуемый в `alerts.events`; источник — последовательность на организацию |
| `NOTIFICATION_DELIVERIES.user_id` | Адресат. `channel_id` его не заменяет: канал может быть отозван и переиспользован, а журнал доставки обязан сохранять, **кому** ушло оповещение |
| `INVITATIONS`: `UNIQUE (token_hash)`, частичный `UNIQUE (tenant_id, lower(email)) WHERE status = 'PENDING'` | Поиск приглашения идёт по хешу токена (уникальность обязательна); второй индекс исключает два действующих приглашения на один адрес, но не мешает пригласить повторно после отклонения |
| `DEVICE_CLAIMS.claim_code_hmac` вместо `claim_code_hash` | Шестизначный код имеет 10⁶ значений: простой хеш обращается полным перебором за доли секунды при утечке дампа. Требуется HMAC с ключом (pepper в OpenBao) либо Argon2id |
| `DEVICE_CLAIMS.locked_until` вместо `locked boolean` | Блокировка обязана сниматься по времени: булев флаг делает устройство навсегда непривязываемым после пяти неверных попыток, чем может воспользоваться любой, кто знает серийный номер |
| `DEVICES.binding_generation` | Монотонный счётчик привязок. Публикуется в `device.binding.changed` и используется кэшем валидации для отсечения устаревших записей (раздел 3.6) |
| `DEVICES.tenant_status` | Денормализованный статус организации. Нужен, чтобы конвейер приёма отклонял телеметрию приостановленной организации без межсхемного запроса (`tenant-isolation.md`, строка И-4) |
| `DEVICES.retention_days` | Денормализованный срок хранения по тарифу. Источник значения для колонки `retention_days` в ClickHouse (решение Р-7) |
| `DEVICES.requested_/reported_telemetry_interval_sec` | Интервал телеметрии меняется **асинхронной командой** (FR-19): устройство может быть офлайн. Одно поле выражало бы желаемое и фактическое состояние одним значением, и интерфейс показывал бы изменение как уже применённое |

**Индексы, обязательные к созданию** (перечислены здесь, потому что без
них перечисленные в SRS операции не укладываются в бюджет ответа):

| Индекс | Для какого запроса |
|---|---|
| `rules.alerts (tenant_id, state, triggered_at DESC)` | Список активных тревог организации — основной экран |
| `rules.alerts (tenant_id, site_id, triggered_at DESC) WHERE state IN ('FIRING','ACKNOWLEDGED')` | То же с фильтром по площадке (FR-58) |
| `rules.alerts (tenant_id, device_id, triggered_at DESC)` | Журнал тревог устройства (FR-31) |
| `rules.rules (tenant_id, device_id) WHERE deleted_at IS NULL`, `rules.rules (tenant_id, site_id) WHERE deleted_at IS NULL` | Загрузка эффективного набора правил |
| `devices.devices (tenant_id, site_id)` | Список устройств площадки |
| `devices.devices (tenant_id) WHERE site_id IS NULL` | Нераспределённые устройства (FR-54) |
| `devices.devices (serial_number)` UNIQUE | Диагностический поиск поддержкой (FR-34) |
| `devices.device_certificates (fingerprint_sha256)` | Проверка по deny-list при повторном bootstrap |
| `notifications.notification_deliveries (tenant_id, alert_id, repeat_index)` | Идемпотентность доставки; она же — проверка «оповещение по тревоге отправлено» |
| `tenants.outbox (priority DESC, relation_key, seq) WHERE published_at IS NULL` | Опрос публикатором. Ведущей колонкой **не** может быть `published_at`: в частичном индексе она всегда `NULL` и никакой селективности не даёт |

**Почему `DEVICES.site_id` и `RULES.site_id` не имеют внешнего ключа.**
`SITES` относится к организационной структуре и принадлежит схеме
`tenants` (владелец — Tenant Management), тогда как `DEVICES` лежит в
схеме `devices` (Device Identity), а `RULES` — в схеме `rules`
(Monitoring & Rules). Внешний ключ между ними пересёк бы границу
владения данными и восстановил бы антипаттерн shared-database, который
раздел 4.2 закрывает нормативно; кроме того, после выделения модулей в
отдельные сервисы на R2 такой ключ стал бы нереализуем.

Применяется тот же приём, что уже использован для `AUDIT_LOG.tenant_id`
(раздел 4.1): `site_id` хранится значением, а целостность
обеспечивается на уровне поведения:

1. **Проверка при записи.** Закрепление устройства за площадкой (FR-54)
   и создание правила площадки (FR-21c) валидируют существование и
   принадлежность площадки вызовом Tenant Management (`GetSite` с
   `x-tenant-id`). Ссылка на площадку чужой организации отклоняется —
   это и есть защита, которую в одной схеме дал бы композитный ключ.
2. **Запрет удаления непустой площадки (FR-59).** Площадка сначала
   переводится в состояние `archived_at IS NOT NULL` (новые ссылки на неё
   запрещены), затем опрашиваются Device Identity и Monitoring & Rules на
   наличие ссылок, и только при их отсутствии выполняется удаление вместе
   с кортежами отношений. Порядок существен: опрос **до** архивации —
   гонка «проверил и изменил», в которой устройство успевает быть
   закреплённым за площадкой между проверкой и удалением. Каскадное
   удаление недоступно в принципе. Ограничение FR-59 распространяется на
   ссылки **обоих** видов — устройства и правила площадки (прежняя
   формулировка FR-59 упоминала только устройства, тогда как API отклонял
   удаление и при наличии правил).
3. **Согласование при расхождении.** Если ссылка на несуществующую
   площадку всё же возникнет (сбой между сервисами), устройство
   трактуется как **нераспределённое** — то есть доступное только
   ролям уровня организации. Умолчание выбрано в безопасную сторону:
   потеря ссылки сужает доступ, а не расширяет его (NFR-SEC-7).

**Поле `USERS.org_role` (а не `role`).** С появлением ролей уровня
площадки одно и то же слово обозначало бы две разные вещи. Это имя в схеме
БД; в OpenAPI поле остаётся `role` внутри объекта, описывающего область
действия.

`org_role` — **источник истины** роли уровня организации; в движке
авторизации то же значение существует как отношение
`organization:T#role@user:U`, записанное через outbox. Два представления
одной величины допустимы только при явном указании направления
синхронизации: PostgreSQL → outbox → движок, и никогда обратно.
Реконсилятор (`transactional-outbox.puml`) делает расхождение наблюдаемым.

**Пользователь принадлежит ровно одной организации.** Это следствие
`USERS.idp_subject_id UNIQUE` и единственного claim `tenant_id` в токене,
и оно зафиксировано как решение, а не подразумевается: один человек,
работающий в двух организациях-клиентах, регистрирует две учётные записи с
разными адресами. Альтернатива (членство `(user_id, tenant_id)` с выбором
активной организации) отвергнута: она требует переключателя организации в
интерфейсе, второго источника `tenant_id` помимо токена и пересмотра
модели изоляции — при том что для целевых сегментов (школа, поликлиника,
предприятие) совмещение ролей в двух организациях-клиентах не является
характерным случаем.

**Поле `room` сохраняется** как свободная подпись помещения внутри
площадки (кабинет 312, палата 4). Площадка — единица управления
доступом, `room` — деталь отображения. Замена `room` на `site_id`
была бы ломающим изменением контракта телеметрии и при этом потеряла
бы информацию: в одном здании десятки помещений.

**Разрешение правил при наличии обоих уровней (FR-21c).** Для
устройства применяется правило площадки, если для этого же устройства и
той же метрики нет правила уровня `DEVICE`. Разрешение выполняется в
Monitoring & Rules при загрузке набора правил, а не запросом на каждое
показание. Лимит тарифа по числу правил на устройство (FR-24)
считается по эффективному набору — иначе правило площадки позволяло бы
обойти квоту.

Считает эффективный набор **Monitoring & Rules**, а не Tenant Management
(решение Р-11): правила лежат в схеме `rules`, и «эффективный набор
правил устройства» вне владельца схемы не вычислим. Tenant Management
отдаёт числовой лимит тарифа (`GetPlanLimits`), M&R проверяет его **в той
же транзакции**, что и вставку правила, под консультативной блокировкой по
`device_id`: раздельные проверка и запись допускают одновременное
создание двух правил, каждое из которых по отдельности укладывается в
квоту. Та же блокировка закрывает обход квоты через закрепление
устройства за площадкой, у которой уже есть правила: при закреплении
эффективный набор пересчитывается, и при превышении лимита операция
отклоняется с указанием, какие правила его превышают.

### 4.1.2 Служебные таблицы

В ER-диаграмму раздела 4.1 не включены, поскольку не являются частью
предметной модели, но существуют в схемах и подлежат миграциям.

**`tenants.OUTBOX`, `devices.OUTBOX`, `rules.OUTBOX`** — очереди
исходящих изменений. Таблица есть у **каждой** схемы, чей владелец
публикует события или отношения: одна таблица в схеме `tenants` не
подходит, потому что запись в чужую схему запрещена правилом раздела 4.2,
а именно Device Identity и Monitoring & Rules публикуют события привязки и
тревог.

| Поле | Назначение |
|---|---|
| `id` | Первичный ключ |
| `tenant_id` | Организация; в `devices.OUTBOX` допускает `NULL` для событий непривязанного устройства |
| `relation_key` | `(entity_type, entity_id, relation, subject)` для отношений либо ключ агрегата для доменных событий. Задаёт область упорядочивания |
| `seq` | Монотонный номер внутри `relation_key`. **Без него** повторная публикация выдачи права после уже применённого отзыва восстанавливает отозванное право |
| `kind`, `op` | Вид записи (отношение, доменное событие) и операция (`WRITE`, `DELETE`) |
| `priority` | Отзыв прав публикуется раньше выдачи — **между разными** `relation_key`; внутри одного ключа приоритет не действует, порядок задаёт `seq` |
| `payload jsonb` | Отношение или тело события |
| `created_at`, `published_at` | — |
| `locked_until`, `attempts`, `last_error` | Аренда записи публикатором и учёт неудачных попыток: `FOR UPDATE` снимается на `COMMIT`, поэтому «взять и потом отметить» двумя автокоммитными запросами не исключает, что две реплики возьмут одну запись |

Индекс: `(priority DESC, relation_key, seq) WHERE published_at IS NULL`.

Запись выполняется **в той же транзакции**, что доменное изменение;
публикация — отдельным процессом. Механизм целиком, включая порядок
применения и реконсиляцию, —
`docs/diagrams/11-c4-code/00-cross-cutting/transactional-outbox.puml`.

**`platform.FAILED_MESSAGES`** (R0–R1, где DLQ реализован таблицей, а не
топиком) — та же структура, что `DeadLetterEnvelope` (раздел 3.8).
Единственная таблица комплекта **без** RLS: в ней хранятся сообщения, для
которых `tenant_id` определить не удалось, и это как раз причина отказа.
Компенсирующие меры — в `tenant-isolation.md`, строка И-7.

**`scheduler.*`** — таблицы очереди заданий river. Владелец — Scheduler.
Сторонние сервисы в них **не пишут**: задание планируется самим
Scheduler'ом по событию из outbox владельца
(`13a-technology-stack.md`, раздел 5). Прямая запись задания в чужую
схему была бы тем самым антипаттерном shared database, который закрывает
раздел 4.2.

**`rules.*` (river)** — второй, независимый экземпляр очереди заданий, в
схеме Monitoring & Rules: напоминания по неподтверждённым тревогам
(решение Р-3) требуют планирования в одной транзакции с изменением
тревоги, и владелец схемы здесь совпадает.

**`rules.RULE_EVAL_STATE`** — состояние оценки порогового правила на
паре «правило × устройство».

| Поле | Назначение |
|---|---|
| `tenant_id`, `rule_id`, `device_id` | Составной первичный ключ |
| `side` | Текущая сторона относительно порога и гистерезиса |
| `since_at` | Момент начала непрерывного нарушения либо возврата |
| `updated_at` | — |

Таблица обязательна: `for_duration` и гистерезис (FR-21a, FR-22b)
невычислимы из одного показания, а хранение состояния в памяти
консьюмера означало бы сброс отсчёта при каждом перезапуске пода и при
перебалансировке партиций Kafka. При частых выкатах правило с
`for_duration` в 10 минут не срабатывало бы никогда. Удаление правила
удаляет и его состояние в той же транзакции. Рост — как
«число правил × число устройств», не как поток показаний.

Обе таблицы защищены RLS наравне с предметными.

**`CONTACT_CHANNELS.push_provider`** — тип провайдера доставки для
канала `PUSH`: `APNS | FCM | RUSTORE | HMS | WEBPUSH` (FR-27a). Для
каналов `EMAIL` и `SMS` поле не заполняется. Без него схема не выражает
мультипровайдерность, а выбор канала доставки пришлось бы выводить из
формата токена — неявно и ненадёжно.

**Хранение адреса в `CONTACT_CHANNELS` — три поля вместо одного.** Адрес
электронной почты, номер телефона и push-токен являются персональными
данными, и требование «хранится зашифрованным»
(`08-threat-model-and-data-protection.md`) должно быть выражено схемой:

| Поле | Назначение |
|---|---|
| `address_ciphertext bytea` | Адрес, зашифрованный ключом организации из OpenBao. Расшифровывается только адаптером канала доставки в момент отправки |
| `address_hmac bytea` | HMAC-SHA256 адреса с ключом-pepper. Нужен для поиска «есть ли уже такой канал у пользователя» и для идемпотентности. **Именно HMAC, а не простой хеш:** пространство телефонных номеров РФ — порядка 10¹⁰ значений, то есть простой хеш обращается перебором за минуты |
| `address_masked text` | Маска для отображения и журнала доставки (`+7 *** *** 12 34`, `i***@example.com`). Хранится отдельно, чтобы журнал не требовал расшифровки |

Прежняя схема содержала одно поле `address` в открытом виде, что
противоречило заявленной мере защиты.

**`NOTIFICATION_PREFERENCES.critical_channel_during_dnd` вместо
`dnd_overridden_by_critical`.** Булев флаг позволял пользователю
**отключить** доставку критических оповещений в период «Не беспокоить», что
прямо противоречит FR-30a (режим не должен подавлять критические). Взамен
пользователь выбирает не «доставлять или нет», а **каким каналом**
доставлять критическое оповещение ночью: `EMAIL | SMS | PUSH`. Значение
обязательно, умолчание — `EMAIL`. Дополнительная причина: в proto3
логическое поле по умолчанию `false`, поэтому обещанное «по умолчанию
`true`» невыразимо в контракте вовсе.

### 4.2 Схемы БД → сервисы-владельцы

| Схема | Таблицы | Сервис-владелец (единственный, кто пишет) |
|---|---|---|
| `profiles` | PROFILES (`idp_subject_id`, отображаемое имя, признак подтверждения адреса) | Identity & Access |
| `tenants` | TENANTS, USERS, INVITATIONS, SUBSCRIPTIONS, DATA_REQUESTS, SITES, USER_SITE_ROLES, OUTBOX | Tenant Management |
| `devices` | DEVICES, DEVICE_CLAIMS, DEVICE_CERTIFICATES, **OUTBOX** | Device Identity (модуль Provisioning пишет только DEVICE_CLAIMS и DEVICE_CERTIFICATES) |
| `rules` | RULES, ALERTS, RULE_EVAL_STATE, **OUTBOX**, таблицы river | Monitoring & Rules |
| `notifications` | CONTACT_CHANNELS, NOTIFICATION_PREFERENCES, NOTIFICATION_DELIVERIES | Notifications |
| `audit` | AUDIT_LOG (административный, append-only, NFR-AUD-1), ACTIVITY_LOG (действия пользователей и автоматики) | Platform Admin & Audit |
| `scheduler` | Таблицы river, SCHEDULER_RUNS | Scheduler |
| `platform` | FAILED_MESSAGES (R0–R1) | Сервис, обнаруживший отказ |

**Владелец таблицы ALERTS — Monitoring & Rules**, а не Notifications:
владельцем жизненного цикла тревоги должен быть тот, кто её создаёт и кто
обязан знать её состояние для дедупликации (FR-22a, FR-22c). У
Notifications остаётся то, что действительно принадлежит доставке: каналы,
предпочтения и журнал отправок.

**Журналов в схеме `audit` два, а не один.** Прежняя единственная таблица
`AUDIT_LOG` предполагала, что любое записываемое действие совершает
сотрудник платформы (поле `support_operator_id`), — и при этом в неё же
требовалось писать действия Owner по выдаче прав (FR-55), задания
Scheduler'а и оповещения Alertmanager. Совместить это в одной таблице с
неизменяемостью и обезличиванием не удаётся, поэтому:

| Таблица | Что фиксирует | Кто пишет | Срок хранения |
|---|---|---|---|
| `AUDIT_LOG` | Действия сотрудников платформы: принудительная перепривязка, блокировка организации, переопределение лимитов, чтение клиентских данных (FR-35) | Gateway консоли поддержки, напрямую | 5 лет, неизменяемо |
| `ACTIVITY_LOG` | Действия пользователей организации (выдача и отзыв прав — FR-55, изменение правил, подтверждение тревог) и автоматики (Scheduler, Alertmanager) | Владелец данных **через свой outbox**; Platform Admin потребляет и записывает | По сроку тарифа, обезличивается вместе с данными организации |

**Обе таблицы журнала находятся под RLS.** Это не очевидно и требует
оговорки: журнал административных действий читается **поперёк**
организаций, и первое решение, которое приходит в голову, — снять с него
политику. Оно неверно. Отключение политики открывает таблицу *всем* ролям,
имеющим к ней доступ, включая рабочую роль приложения; открыть чтение
поперёк организаций нужно **одной** роли и **одной** таблице. Поэтому
политика остаётся, а для роли `alveola_audit_reader` добавляется отдельная
политика `USING (true)` — строка И-9 реестра служебных доступов. Таким
образом утверждение «единственная таблица комплекта без RLS —
`platform.FAILED_MESSAGES`» остаётся верным без исключений.

Записи о действиях уровня платформы, не относящихся ни к одной
организации, имеют незаполненный `tenant_id`: под обычной политикой такая
строка не видна никому, и это нужное поведение — читать её должен только
оператор.

**Операция поддержки над организацией попадает в оба журнала**: в
`AUDIT_LOG` целиком, в `ACTIVITY_LOG` — обезличенно («выполнено службой
поддержки»), без идентификатора сотрудника. Сведения о сотруднике
платформы являются его персональными данными, и раскрывать их клиенту не
требует ни одно требование; что клиент обязан видеть — это **факт**
доступа поддержки к его данным, время и основание (FR-35).

Запись через outbox владельца решает две задачи сразу: сетевая политика
не должна открывать вход в Platform Admin каждому сервису, и запись в
журнал не требует распределённой транзакции с доменным изменением
(требование «аудит в той же транзакции» для межсхемной записи
невыполнимо).

Правило: **читать таблицу может несколько сервисов, писать — только
сервис-владелец.** Это нормативно закрывает антипаттерн shared-database.

### 4.3 Изоляция на уровне PostgreSQL

Правила ниже нормативны; шаблон кода, политика целиком и разбор дефектов —
`docs/diagrams/11-c4-code/00-cross-cutting/tenant-isolation.md`.

- Все таблицы, содержащие `tenant_id`, защищены политикой Row Level
  Security; приложение устанавливает `app.tenant_id` **транзакционно** —
  вызовом `SELECT set_config('app.tenant_id', $1, true)`, — а политика
  сравнивает его со значением строки. Команда `SET LOCAL` здесь
  неприменима: она не принимает связанных параметров, а склейка
  значения в текст запроса означала бы внедрение SQL в команду,
  управляющую изоляцией
- Политика создаётся с `ENABLE` **и** `FORCE ROW LEVEL SECURITY`: без
  `FORCE` владелец таблицы политике не подчиняется, и при совпадении
  рабочей роли с владельцем схемы изоляция оказывается выключенной при
  формально существующей политике
- Политика содержит и `USING`, и `WITH CHECK`: первое ограничивает
  чтение, второе — запись. Без `WITH CHECK` сервис способен вставить
  строку с чужим `tenant_id`, не имея возможности её прочитать
- Предикат политики — `tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid`.
  Обёртка `NULLIF` **обязательна**: `set_config` с `is_local = true` по
  завершении транзакции возвращает настройку к прежнему значению, а для
  настройки, установленной первой в жизни соединения, прежним значением
  является пустая строка, а не `NULL`. Без `NULLIF` следующая транзакция
  без контекста получает `''::uuid` и падает с ошибкой разбора вместо
  задуманной пустой выборки — причём только на тех соединениях пула, где
  контекст уже устанавливался, то есть воспроизводимо через раз
- **Ни одна роль в базе не имеет атрибута `BYPASSRLS`**, включая роль
  Platform Admin. Каждой служебной операции нужен собственный узкий
  предикат, а не снятие изоляции целиком; отсутствие `BYPASSRLS`
  проверяется запросом к `pg_roles` в наборе изоляционных тестов

> **Транзакционная установка — обязательное условие, а не стилистика.**
> Настройка, установленная без ограничения транзакцией
> (`set_config(..., false)` либо `SET` без `LOCAL`), действует до конца
> жизни соединения. При работе через пул соединение возвращается в пул
> и достаётся обработчику запроса другой организации **вместе с
> установленным `app.tenant_id`** — политика RLS начинает пропускать
> чужие строки, формально оставаясь включённой. Отсюда два нормативных
> следствия:
> (1) любое обращение к данным выполняется внутри явной транзакции,
> открытой с установкой `set_config('app.tenant_id', $1, true)`; (2) в набор
> обязательных тестов изоляции входит проверка запроса **в обход**
> транзакционной обёртки по соединению, уже использованному другой
> организацией (`10-test-strategy.md`, раздел 5). Дефект этого класса не
> обнаруживается ни ревью SQL-запроса, ни последовательным тестом.

- **Область действия (BR-28) на уровне RLS не выражается.** Политики
  RLS оперируют `tenant_id` — одним значением на транзакцию. Проверка
  доступности площадки выполняется движком авторизации до обращения к
  БД, а в запрос попадает уже как обычный предикат по перечню
  доступных `site_id` (`docs/SA/10-role-policy.md`, раздел
  «Реализация»). RLS остаётся страховкой ровно от одного класса
  ошибок — межорганизационной утечки, и эту роль не расширяет
- Схема `audit`: роли выданы только `INSERT` и `SELECT`, `UPDATE`/`DELETE`
  отозваны на уровне прав, плюс триггер-запрет (двойная защита)

#### Реестр служебных доступов

Формулировка прежней редакции — «закрытый перечень трёх исключений» —
была неполной: под общей политикой физически невыполнимы **семь**
операций, а не три. Привязка устройства, публикация outbox, фоновые
задания по всем организациям и приём приглашения не имеют
tenant-контекста по построению; смена `tenant_id` не проходит `WITH
CHECK` ни под каким контекстом. Публикация outbox — самый существенный
случай: под общей политикой публикатор видит нуль строк, то есть права в
движке авторизации не публикуются **никогда**, и вся модель «роль на
площадке» (BR-28) не работает.

Полный реестр из девяти строк — роль, политика, обоснование и обязательный
тест для каждой — приведён в
`docs/diagrams/11-c4-code/00-cross-cutting/tenant-isolation.md`, раздел 5.
Здесь фиксируются только правила, которым он подчиняется:

1. служебная роль получает права **только** на перечисленные таблицы,
   операции и (где возможно) колонки;
2. колоночные `GRANT` **не обходят** RLS — роли, которой нужно читать
   строки поперёк организаций, требуется собственная политика
   `USING (true)` на конкретной таблице;
3. ни одна служебная роль не имеет `BYPASSRLS`;
4. служебная роль не обслуживает пользовательские запросы: она доступна
   отдельному процессу или явному вызову нетенантного API пакета `pg`,
   и все такие вызовы перечислимы поиском по коду;
5. каждая строка реестра имеет тест, проверяющий **и** что разрешённая
   операция выполняется, **и** что любая операция за пределами политики
   отклоняется.

Статус организации в конвейере приёма проверяется по денормализованной
колонке `devices.DEVICES.tenant_status`, а не межсхемным соединением
`devices × tenants`: после разделения сервисов на R2 такой запрос
невозможен.

### 4.4 Схема ClickHouse

ClickHouse — основное хранилище телеметрии. Схема состоит из трёх
уровней разрешения (сырые показания, часовые и суточные агрегаты),
распределённых таблиц над каждым и двух материализованных представлений,
связывающих уровни.

```sql
-- ─────────────────────────────────────────────────────────────────
-- Уровень 1: валидированные показания
-- ─────────────────────────────────────────────────────────────────
CREATE TABLE telemetry.readings ON CLUSTER alveola
(
    tenant_id           UUID,
    device_id           UUID,
    site_id             Nullable(UUID),
    room                LowCardinality(Nullable(String)),
    observed_at         DateTime64(3, 'UTC') CODEC(DoubleDelta, ZSTD(1)),
    measured_at         Nullable(DateTime64(3, 'UTC')) CODEC(DoubleDelta, ZSTD(1)),
    co2_ppm             Float32              CODEC(Gorilla, ZSTD(1)),
    temperature_c       Float32              CODEC(Gorilla, ZSTD(1)),
    humidity_pct        Float32              CODEC(Gorilla, ZSTD(1)),
    aqi                 UInt16               CODEC(T64, ZSTD(1)),
    aqi_dominant_metric Enum8('UNKNOWN' = 0, 'CO2_PPM' = 1, 'TEMPERATURE_C' = 2, 'HUMIDITY_PCT' = 3),
    aqi_formula_version UInt8,
    retention_days      UInt16,   -- срок хранения по тарифу на момент записи (FR-37)
    buffered            UInt8 DEFAULT 0
)
ENGINE = ReplicatedReplacingMergeTree(
    '/clickhouse/tables/{shard}/telemetry_readings', '{replica}')
PARTITION BY toYYYYMM(observed_at)
ORDER BY (tenant_id, device_id, observed_at)
TTL observed_at + toIntervalDay(retention_days) DELETE
SETTINGS index_granularity = 8192;

-- Распределённая таблица: шардирование по tenant_id (NFR-SCAL-1)
CREATE TABLE telemetry.readings_dist ON CLUSTER alveola
AS telemetry.readings
ENGINE = Distributed(alveola, telemetry, readings, cityHash64(tenant_id));

-- ─────────────────────────────────────────────────────────────────
-- Уровень 2: часовые агрегаты (FR-25, FR-38)
-- ─────────────────────────────────────────────────────────────────
CREATE TABLE telemetry.readings_hourly ON CLUSTER alveola
(
    tenant_id           UUID,
    device_id           UUID,
    hour                DateTime('UTC') CODEC(DoubleDelta, ZSTD(1)),
    aqi_formula_version UInt8,
    site_id             SimpleAggregateFunction(anyLast, Nullable(UUID)),
    retention_days      SimpleAggregateFunction(max, UInt16),
    co2_avg             AggregateFunction(avg, Float32),
    co2_max             AggregateFunction(max, Float32),
    temperature_avg     AggregateFunction(avg, Float32),
    temperature_max     AggregateFunction(max, Float32),
    humidity_avg        AggregateFunction(avg, Float32),
    humidity_max        AggregateFunction(max, Float32),
    aqi_avg             AggregateFunction(avg, UInt16),
    aqi_max             AggregateFunction(max, UInt16),
    samples             AggregateFunction(count)
)
ENGINE = ReplicatedAggregatingMergeTree(
    '/clickhouse/tables/{shard}/telemetry_hourly', '{replica}')
PARTITION BY toYYYYMM(hour)
ORDER BY (tenant_id, device_id, aqi_formula_version, hour)
TTL hour + toIntervalDay(retention_days) DELETE;

CREATE TABLE telemetry.readings_hourly_dist ON CLUSTER alveola
AS telemetry.readings_hourly
ENGINE = Distributed(alveola, telemetry, readings_hourly, cityHash64(tenant_id));

CREATE MATERIALIZED VIEW telemetry.readings_hourly_mv ON CLUSTER alveola
TO telemetry.readings_hourly AS
SELECT
    tenant_id,
    device_id,
    toStartOfHour(observed_at)  AS hour,
    aqi_formula_version,
    anyLastSimpleState(site_id) AS site_id,
    maxSimpleState(retention_days) AS retention_days,
    avgState(co2_ppm)           AS co2_avg,
    maxState(co2_ppm)           AS co2_max,
    avgState(temperature_c)     AS temperature_avg,
    maxState(temperature_c)     AS temperature_max,
    avgState(humidity_pct)      AS humidity_avg,
    maxState(humidity_pct)      AS humidity_max,
    avgState(aqi)               AS aqi_avg,
    maxState(aqi)               AS aqi_max,
    countState()                AS samples
FROM telemetry.readings
GROUP BY tenant_id, device_id, hour, aqi_formula_version;

-- ─────────────────────────────────────────────────────────────────
-- Уровень 3: суточные агрегаты
-- ─────────────────────────────────────────────────────────────────
CREATE TABLE telemetry.readings_daily ON CLUSTER alveola
(
    tenant_id           UUID,
    device_id           UUID,
    day                 Date CODEC(DoubleDelta, ZSTD(1)),
    aqi_formula_version UInt8,
    site_id             SimpleAggregateFunction(anyLast, Nullable(UUID)),
    retention_days      SimpleAggregateFunction(max, UInt16),
    co2_avg             AggregateFunction(avg, Float32),
    co2_max             AggregateFunction(max, Float32),
    temperature_avg     AggregateFunction(avg, Float32),
    temperature_max     AggregateFunction(max, Float32),
    humidity_avg        AggregateFunction(avg, Float32),
    humidity_max        AggregateFunction(max, Float32),
    aqi_avg             AggregateFunction(avg, UInt16),
    aqi_max             AggregateFunction(max, UInt16),
    samples             AggregateFunction(count)
)
ENGINE = ReplicatedAggregatingMergeTree(
    '/clickhouse/tables/{shard}/telemetry_daily', '{replica}')
PARTITION BY toYYYY(day)
ORDER BY (tenant_id, device_id, aqi_formula_version, day)
TTL day + toIntervalDay(retention_days) DELETE;

CREATE TABLE telemetry.readings_daily_dist ON CLUSTER alveola
AS telemetry.readings_daily
ENGINE = Distributed(alveola, telemetry, readings_daily, cityHash64(tenant_id));

-- Суточные агрегаты строятся из ЧАСОВЫХ, а не из сырых показаний:
-- иначе одно показание обрабатывается двумя представлениями.
-- Состояния объединяются через -MergeState, а не пересчитываются.
CREATE MATERIALIZED VIEW telemetry.readings_daily_mv ON CLUSTER alveola
TO telemetry.readings_daily AS
SELECT
    tenant_id,
    device_id,
    toDate(hour) AS day,
    aqi_formula_version,
    anyLastSimpleState(site_id)        AS site_id,
    maxSimpleState(retention_days)     AS retention_days,
    avgMergeState(co2_avg)             AS co2_avg,
    maxMergeState(co2_max)             AS co2_max,
    avgMergeState(temperature_avg)     AS temperature_avg,
    maxMergeState(temperature_max)     AS temperature_max,
    avgMergeState(humidity_avg)        AS humidity_avg,
    maxMergeState(humidity_max)        AS humidity_max,
    avgMergeState(aqi_avg)             AS aqi_avg,
    maxMergeState(aqi_max)             AS aqi_max,
    countMergeState(samples)           AS samples
FROM telemetry.readings_hourly
GROUP BY tenant_id, device_id, day, aqi_formula_version;
```

#### Решения, определившие эту схему

**Алиасы колонок в материализованном представлении обязательны.**
Представление с `TO` сопоставляет результат `SELECT` с колонками целевой
таблицы **по имени**. Без алиасов колонки получают имена вида
`avgState(co2_ppm)`, которые ни с чем не совпадают, целевые колонки
заполняются значениями по умолчанию, и запрос истории с
`resolution=hour|day` возвращает пустоту. Дефект молчаливый: ни вставка,
ни запрос ошибки не дают.

**`countState()` имеет тип `AggregateFunction(count)` без параметра.**
Объявление колонки как `AggregateFunction(count, UInt64)` не совпадает с
типом состояния и отвергается при вставке.

**Партиционирование — только по месяцу, без `tenant_id`.** Составной ключ
`(tenant_id, toYYYYMM(...))` упирается в ограничение
`max_partitions_per_insert_block` (по умолчанию 100): пакет конвейера
приёма, содержащий данные более чем сотни организаций, отвергается целиком
с ошибкой «Too many partitions for single INSERT block». Кроме того число
партиций растёт как «организации × месяцы» — до 60 на организацию при
сроке хранения 5 лет, — а ClickHouse рассчитан на небольшое их число.

Плата за это решение: удаление данных организации (FR-47) перестаёт быть
`DROP PARTITION` и выполняется как
`DELETE FROM telemetry.readings WHERE tenant_id = ?` (lightweight delete).
Срок исполнения по FR-47 — 30 дней, поэтому асинхронная мутация в этот
бюджет укладывается с большим запасом. Выигрыш — работоспособность
конвейера приёма при любом числе организаций — несопоставимо важнее.

**Движок — `ReplacingMergeTree`, а не `MergeTree`.** Восстановление
аналитического хранилища переигрыванием потока из Kafka
(`13-runbook.md`) при обычном `MergeTree` создаёт дубликаты показаний, а
материализованные представления удваивают агрегаты. `ReplacingMergeTree`
с ключом сортировки `(tenant_id, device_id, observed_at)` устраняет
дубликаты при слиянии; на запись дополнительно передаётся
`insert_deduplication_token = event_id` (раздел 3.0), что отсекает повтор
ещё до вставки.

**TTL по колонке `retention_days` работает и является штатным
механизмом.** Утверждение «штатный TTL допускает только одно значение на
всю таблицу» неверно: выражение TTL вычисляется для каждой строки и может
ссылаться на её колонки. Отсюда решение Р-7: штатное удаление выполняет
TTL, а сервис-очистка нужна только для двух случаев, которые TTL
действительно не покрывает:

| Случай | Что делает Scheduler |
|---|---|
| Смена тарифа или переопределение срока | `ALTER TABLE telemetry.readings UPDATE retention_days = ? WHERE tenant_id = ?`, затем `ALTER TABLE … MATERIALIZE TTL IN PARTITION …`. Без этого при понижении тарифа старые строки хранятся дольше оплаченного, а при повышении — удаляются раньше, чем интерфейс их обещает |
| Удаление данных организации (FR-47) | `DELETE FROM … WHERE tenant_id = ?` по всем трём таблицам |

**У агрегатов есть собственный TTL.** Прежняя схема не удаляла часовые
агрегаты вовсе: они хранились бы вечно, сверх оплаченного срока и сверх
срока, допустимого 152-ФЗ. Срок берётся из
`SimpleAggregateFunction(max, UInt16)` по тем же строкам.

**`aqi_formula_version` входит в ключ группировки агрегатов.** Иначе
`maxState(aqi)` смешивает внутри часа значения, посчитанные по разным
версиям методики, и на графике за месяц или год граница смены методики
исчезает без следа. Ценой является удвоение числа строк в час смены
версии — это происходит один раз на версию.

**`site_id` присутствует во всех трёх таблицах.** Без него фильтрация
истории по площадке (FR-57) невыполнима, и Operator площадки видит либо
данные всей организации, либо ничего. В агрегатах это
`anyLast`-функция: площадка внутри часа меняется редко, и снимок
последнего значения достаточен для фильтрации. Правило видимости истории
при переносе устройства зафиксировано явно: **история следует за
устройством** — после переноса из A в B пользователи B видят её целиком,
включая период, когда устройство стояло на площадке A. Обратный вариант
(«история остаётся у прежней площадки») потребовал бы хранить
`site_id` неизменяемым снимком и разрешать доступ к строкам двух площадок
одному запросу, что не выражается предикатом `site_id = ANY(...)`.

**Кодеки сжатия заданы явно.** `DoubleDelta` для монотонного времени и
`Gorilla` для медленно меняющихся вещественных метрик — профильные
кодеки временных рядов; на телеметрии этого вида они дают в разы лучшее
сжатие, чем ZSTD по сырым байтам. Выбор существен для расчёта стоимости
хранения (`14-pricing-model.md`).

**`aqi_dominant_metric` — `Enum8`, а не `LowCardinality(String)`.**
Перечень значений закрыт и совпадает с Avro-перечислением, поэтому
`Enum8` даёт проверку на уровне схемы и один байт на строку.

#### Что читает каждый уровень

Запросы истории выполняются **только к распределённым таблицам**:
обращение к локальной `telemetry.readings` на шардированном кластере
возвращает данные одного шарда, то есть часть организаций.

| Разрешение запроса | Таблица | Как читаются значения |
|---|---|---|
| `raw` (окно до 24 ч) | `readings_dist` | Колонки напрямую, предикат `observed_at BETWEEN ? AND ?` |
| `hour` | `readings_hourly_dist` | `avgMerge(co2_avg)`, `maxMerge(co2_max)`, `countMerge(samples)` с `GROUP BY tenant_id, device_id, hour`; предикат по колонке `hour`, не `observed_at` |
| `day` | `readings_daily_dist` | То же с `GROUP BY … day`, предикат по колонке `day` |

Точка данных агрегированного разрешения содержит `{avg, max, samples}` и
версию методики, а не одно значение: схема точки для сырых и для
агрегированных данных **различается**, и это выражено в контракте API
отдельными схемами.

#### Восстановление и пересчёт

**Запись в ClickHouse выполняет отдельный потребитель
`telemetry.validated`**, а не сам конвейер приёма. Причина — фиксация
смещения: Ingestion фиксировал смещение `telemetry.raw` после помещения
строки в буфер, но **до** его выгрузки в ClickHouse, поэтому падение пода
теряло буфер безвозвратно (нарушение NFR-REL-1). Выделенный потребитель
со своей группой фиксирует смещение только после подтверждённой вставки,
а восстановление на момент снимка выполняется через
`OffsetsForTimes(T_snapshot)`. Дополнительное следствие: процедура RPO из
SLA и runbook («по смещениям группы Ingestion») становится выполнимой —
до этого группы, читающей `telemetry.validated`, не существовало вовсе.

**Пересчёт агрегатов выполняется заменой партиции.** Повторная вставка в
`AggregatingMergeTree` **складывается** с существующим состоянием:
`samples` удваивается, среднее смещается. Конструкции `ON CONFLICT` в
ClickHouse нет. Поэтому пересчёт идёт так: результат считается во
временную таблицу той же структуры, затем
`ALTER TABLE telemetry.readings_hourly REPLACE PARTITION '202609' FROM telemetry.readings_hourly_tmp`.

**Обоснование существования пересчёта ограничено удалениями.**
Утверждение «материализованные представления не видят данных,
доставленных задним числом» неверно: представление — триггер на `INSERT`,
и опоздавшая строка обрабатывается им наравне с остальными. Представления
не видят только **удалений** — срабатывания TTL, удаления данных
организации (FR-47) и понижения срока хранения. Именно эти три случая и
составляют весь объём работы пересчёта; правило «смотреть назад на N
часов» из прежней редакции опиралось на неверную посылку и отменено.

---

## 5. Определение AQI

### 5.1 Почему нельзя взять стандартный AQI

Общепринятый AQI (US EPA, а также индексы CAQI/AQHI) рассчитывается по
концентрациям PM2.5, PM10, O₃, NO₂, SO₂, CO. **Референсное устройство
Alveola на базе ESP32 не измеряет ни один из этих параметров** — оно
измеряет CO₂, температуру и влажность. Прямое применение стандартной
шкалы к CO₂ методологически некорректно и давало бы бессмысленные
значения.

Поэтому платформа определяет **собственный сводный индекс качества
воздуха в помещении**, использующий *метод* EPA (кусочно-линейная
интерполяция между точками перелома с приведением к общей шкале 0–500),
но собственные измеряемые параметры и собственные точки перелома.

### 5.2 Метод

Под-индекс каждой метрики вычисляется по её **отклонению от комфортного
значения**, что позволяет описать односторонние и двусторонние метрики
одной формулой. Для метрики задаётся направление:

| Метрика | Направление | Величина `x`, по которой ищется диапазон |
|---|---|---|
| CO₂ | односторонняя, «больше — хуже» | `x = C` |
| Температура | двусторонняя, комфорт 22 °C | `x = \|C − 22\|` |
| Влажность | двусторонняя, комфорт 50 % | `x = \|C − 50\|` |

Диапазоны задаются **полуоткрытыми** интервалами `[x_low, x_high)` —
это существенно: при записи «800 | 801» значение 800,5 ppm не попадает ни
в один диапазон, а при записи «20 – 24» и «18 – 20» значение 20
принадлежит двум сразу, и результат зависит от порядка перебора.
Полуоткрытые интервалы дают ровно один диапазон для любого значения.

Если `x ∈ [x_low, x_high)`, которому соответствует диапазон индекса
`[I_low, I_high]`, то:

```
I = I_low + (I_high − I_low) × (x − x_low) / (x_high − x_low)
```

Последний диапазон каждой метрики **открыт справа** (`x_high = +∞`) и
даёт постоянное значение `I_high`: иначе значение вне таблицы не
классифицируется вовсе.

Сводный индекс — **максимум** из под-индексов (принцип «по худшему
показателю», как в EPA):

```
AQI = round(clamp(max(I_co2, I_temp, I_humidity), 0, 500))
aqi_dominant_metric = argmax(...)
```

Три правила, без которых расчёт неоднозначен:

- **округление** — до ближайшего целого, половина вверх
  (`math.Round`), применяется **после** взятия максимума, а не к каждому
  под-индексу: иначе доминирующая метрика может смениться из-за
  округления;
- **разрешение равенства** при выборе доминирующей метрики — по
  фиксированному приоритету `CO2_PPM > TEMPERATURE_C > HUMIDITY_PCT`.
  CO₂ первым, потому что он является основным показателем качества
  воздуха и единственной односторонней метрикой;
- **выбор версии методики** — по `effectiveFrom` версии, сравниваемому с
  `observed_at` показания, а не со временем расчёта. Переигрывание
  задержанных сообщений даёт тот же результат, что и обработка в
  реальном времени.

Расчёт — **чистая функция** без состояния: таблица точек перелома
загружается при старте и не меняется в течение жизни процесса.
Единственный экземпляр объекта здесь не нужен и не подразумевается.

### 5.3 Точки перелома

Значения обоснованы нормативными документами, перечисленными в 5.5.
Границы записаны как полуоткрытые интервалы `[low, high)`.

**CO₂, ppm** — односторонняя метрика, `x = C`:

| `x`, ppm | Индекс | Категория |
|---|---|---|
| `[0, 800)` | 0 – 50 | Хорошее |
| `[800, 1000)` | 50 – 100 | Приемлемое |
| `[1000, 1400)` | 100 – 150 | Вредно для чувствительных групп |
| `[1400, 2000)` | 150 – 200 | Вредно |
| `[2000, 5000)` | 200 – 300 | Очень вредно |
| `[5000, ∞)` | 300 – 500, при `x ≥ 40000` — 500 | Опасно |

Нижняя граница первого диапазона — 0, а не 400 ppm: показание ниже
внешнего фона физически возможно (проветривание при холодной погоде,
погрешность датчика) и означает хорошее качество воздуха, а не отказ.

**Температура, °C** — двусторонняя, комфорт 22 °C, `x = |C − 22|`:

| `x`, °C | Соответствует, °C | Индекс |
|---|---|---|
| `[0, 2)` | 20 – 24 | 0 – 50 |
| `[2, 4)` | 18 – 20 и 24 – 26 | 50 – 100 |
| `[4, 6)` | 16 – 18 и 26 – 28 | 100 – 150 |
| `[6, 10)` | 12 – 16 и 28 – 32 | 150 – 200 |
| `[10, ∞)` | ниже 12 и выше 32 | 200 – 300 |

Отрицательная температура — **нормальное значение**, а не признак отказа
датчика: неотапливаемый склад зимой является законным объектом
мониторинга. Признак отказа — значение вне физического диапазона датчика
(ниже −40 или выше +85 °C для типового модуля) либо отсутствие изменения
показания дольше суток.

**Относительная влажность, %** — двусторонняя, комфорт 50 %, `x = |C − 50|`:

| `x`, п. п. | Соответствует, % | Индекс |
|---|---|---|
| `[0, 10)` | 40 – 60 | 0 – 50 |
| `[10, 20)` | 30 – 40 и 60 – 70 | 50 – 100 |
| `[20, 30)` | 20 – 30 и 70 – 80 | 100 – 150 |
| `[30, ∞)` | ниже 20 и выше 80 | 150 – 200 |

Диапазоны влажности симметричны относительно 50 %, в отличие от прежней
редакции (30 – 40 против 60 – 65): асимметрия в двусторонней метрике
означала бы, что одно и то же отклонение оценивается по-разному в
зависимости от знака, чего нормативные документы не предполагают.

**Проверка непротиворечивости при старте.** Сервис проверяет, что для
каждой метрики диапазоны упорядочены, смежны (конец предыдущего равен
началу следующего), первый начинается с нуля, последний открыт справа, а
диапазоны индекса не перекрываются. Нарушение — отказ запуска: молча
считать AQI по противоречивой таблице хуже, чем не считать вовсе.
Прежняя таблица CO₂ («800 | 801») эту проверку не прошла бы.

**Проверяемое свойство для фаззинга.** Монотонность проверяется по `x`,
а не по измеренному значению: для двусторонних метрик под-индекс по
измеренному значению **убывает** при росте от 16 к 20 °C, поэтому тест
«рост значения не уменьшает под-индекс» для них ложен. Формулировка
свойства: под-индекс монотонно не убывает при росте `x`, непрерывен на
границах диапазонов и лежит в `[0, 500]`.

### 5.4 Версионирование методики

Точки перелома — часть контракта данных, а не деталь реализации: по ним
клиенты настраивают правила (`metric = AQI`) и строят отчётность.
Поэтому:

- каждое записанное измерение несёт `aqi_formula_version`;
- версия входит в ключ группировки агрегатов (раздел 4.4), иначе
  агрегирование смешивает значения разных методик;
- изменение точек перелома = увеличение версии; исторические данные
  **не** пересчитываются, чтобы не менять задним числом картину, по
  которой клиент уже принимал решения;
- API возвращает `aqiFormulaVersions` — **массив** версий, встреченных в
  запрошенном окне, плюс версию на каждой точке данных. Скалярное поле
  выражало бы только однородное окно;
- графики истории, охватывающие смену версии, помечаются в интерфейсе.

### 5.5 Нормативная основа и ограничения

Методика — **авторская**: общепринятого индекса качества воздуха по
CO₂, температуре и влажности не существует, поэтому точки перелома
выведены из нормативных значений перечисленных ниже документов, а
способ приведения к шкале 0–500 взят по аналогии с методикой US EPA.

| Источник | Что из него взято |
|---|---|
| СанПиН 1.2.3685-21 «Гигиенические нормативы и требования к обеспечению безопасности и (или) безвредности для человека факторов среды обитания» | Нормируемые параметры микроклимата помещений; границы допустимых значений температуры и относительной влажности |
| ГОСТ 30494-2011 «Здания жилые и общественные. Параметры микроклимата в помещениях» | Оптимальные и допустимые параметры температуры и влажности для помещений с постоянным пребыванием людей — основа комфортных диапазонов 20–24 °C и 40–60 % |
| ГОСТ 30494-2011, приложение о качестве воздуха | Классификация помещений по концентрации CO₂ — основа границ 800 и 1400 ppm |
| EN 16798-1:2019 «Energy performance of buildings. Ventilation for buildings» | Категории качества воздуха по превышению CO₂ над наружным фоном (категории I–IV) — сверка границ 800/1000/1400 ppm |
| ASHRAE 62.1 «Ventilation and Acceptable Indoor Air Quality» | Практика использования CO₂ как индикатора достаточности воздухообмена |
| Методика US EPA расчёта AQI (Technical Assistance Document for the Reporting of Daily Air Quality) | **Только способ** приведения: кусочно-линейная интерполяция между точками перелома и выбор максимума под-индексов |

Полные библиографические реквизиты — в списке источников пояснительной
записки.

**Ограничения, подлежащие оговорке перед коммерческим запуском:**

1. Для образовательных и медицинских учреждений профильные нормативные
   значения отличаются от общих. Предусматривается профиль точек
   перелома на уровне организации — расширение после v1.
2. Индекс является **индикативным**: устройство не является средством
   измерений утверждённого типа, и значения индекса не могут
   использоваться для подтверждения соответствия санитарным требованиям
   (`01-vision-and-scope.md`, раздел 5; `15-tos-dpa-structure.md`,
   раздел «Назначение и ограничения»).
3. Точки перелома подлежат сверке с действующими редакциями
   перечисленных документов перед фиксацией версии 1 методики.

---

## 6. Политика эволюции схем

### 6.1 Avro и Schema Registry

- Изменения Avro-схем — только **совместимые в обе стороны**: добавление
  поля с `default`, добавление символа перечисления при наличии
  `default` у самого перечисления. Удаление поля, изменение типа и
  переименование запрещены; вместо переименования — добавление нового
  поля и вывод старого из употребления.
- Режим совместимости в реестре — **`FULL_TRANSITIVE`**, а не `BACKWARD`.
  Причины две, и обе относятся к этой системе, а не абстрактны:
  `BACKWARD` проверяет совместимость только с **последней**
  зарегистрированной версией, тогда как переигрывание DLQ поднимает
  сообщения, записанные несколькими версиями ранее; и `BACKWARD`
  **разрешает удаление поля**, что ломает потребителя, для которого это
  поле обязательно. У топиков этой системы по несколько потребителей
  (`telemetry.validated` читают три), поэтому требуется совместимость и
  вперёд, и назад, и транзитивно по всей истории версий.
- **У каждого перечисления Avro задан `default`**, и первым символом
  идёт `UNKNOWN`. Без `default` добавление нового символа ломает
  потребителей, собранных со старой схемой: они не могут разобрать
  неизвестное значение и падают на десериализации. Это касается всех
  перечислений комплекта: `Metric`, `AlertKind`, `AlertSeverity`,
  `AlertMetric`, `AlertState`, `AlertResolution`, `FailureClass`,
  `StatusReason`, `DeviceStatus`, `BindingChangeKind`, `PresenceEvent`,
  `SystemTemplate`, `ChannelKind`.
- Потребитель, встретивший `UNKNOWN`, обрабатывает сообщение как
  неизвестного вида: не отбрасывает молча, а публикует метрику
  `event_unknown_enum_total` и (если решение зависит от значения)
  отправляет сообщение в DLQ с классом `SCHEMA_INVALID`.
- Поле `schema_version` в каждой схеме — для явного логического
  версионирования на уровне бизнес-обработки (не путать с версией самой
  Avro-схемы и с `schema_id` в заголовке).
- Несовместимое изменение выполняется только через **новый топик** с
  увеличенным номером версии в имени (`…​.v2`) и период параллельной
  публикации в оба топика.
- Проверка совместимости выполняется в CI против реестра до сборки
  образа (`11-cicd-and-environments.md`, шаг 4) и блокирует merge.

### 6.2 gRPC и OpenAPI

- `buf lint` и `buf breaking` в CI; удалённые номера полей объявляются
  `reserved`, иначе номер переиспользуется и старый клиент читает чужое
  значение.
- OpenAPI: несовместимое изменение — только с увеличением версии пути;
  совместимость проверяется сборкой клиентов из спецификации.

### 6.3 Схемы баз данных

- Изменения проходят через миграции goose; для каждой миграции
  обязателен скрипт откáта.
- Применяется схема **expand / contract**: сначала добавляется новое
  (колонка, таблица, индекс), затем выкладывается код, использующий
  оба варианта, затем удаляется старое отдельной миграцией в следующем
  релизе. Одномоментное переименование колонки несовместимо с
  постепенным выкатом: в момент перехода работают обе версии кода.
- Деструктивные операции DDL (`DROP COLUMN`, `DROP TABLE`, сужение типа)
  помечаются в миграции явным маркером и требуют отдельного одобрения;
  их обнаружение в CI — задача линтера миграций (ОВ-4).
- Политики RLS мигрируются как обычный DDL и **обязаны** покрываться
  тестом изоляции: пересоздание таблицы без
  `ENABLE ROW LEVEL SECURITY` молча снимает защиту
  (`tenant-isolation.md`, раздел 6).
- Изменение методики расчёта AQI версионируется отдельно (раздел 5.4) и
  изменением схемы не считается.

---

## Лист регистрации изменений

| Версия | Содержание изменений |
|---|---|
| 1.0 | Первая редакция: Avro-схемы, ER-модель PostgreSQL |
| 1.1 | Поток телеметрии разделён на `telemetry.raw` (без `tenant_id`) и `telemetry.validated`; введены топики жизненного цикла тревоги; ER-модель дополнена приглашениями, контактными каналами, журналом доставки, кодами привязки, сертификатами, подписками и запросами на выгрузку; разорвана связь `AUDIT_LOG → TENANTS`; добавлены схема ClickHouse и определение AQI |
| 1.2 | Введены `SITES` и `USER_SITE_ROLES` (BR-28); `DEVICES` и `RULES` получили `site_id`; `CONTACT_CHANNELS.push_provider`; раздел служебных таблиц; требования к настройке RLS |
| 1.3 | Добавлен словарь полей (1.1) и конверт сообщения (3.0). События тревог слиты в топик `alerts.events` с ключом `alert_id`; добавлены топики `device.presence`, `tenant.status.changed`, `notifications.requested`; DLQ перечислены полностью, штатные состояния выведены из DLQ. У всех перечислений задан `default`. Режим совместимости — `FULL_TRANSITIVE`. Схема ClickHouse: алиасы колонок в материализованных представлениях, партиционирование по месяцу, `ReplacingMergeTree`, `readings_daily` и распределённые таблицы над агрегатами, TTL агрегатов, версия методики в ключе группировки, `site_id` во всех таблицах, кодеки. Добавлены `devices.OUTBOX` и `rules.OUTBOX`, реестр служебных доступов (вынесен в `tenant-isolation.md`), частичный `UNIQUE` по `dedup_key`, `site_id` в `ALERTS` и `NOTIFICATION_DELIVERIES`, перечень индексов, шифрование адресов и журнала аудита, разделение журналов `AUDIT_LOG` и `ACTIVITY_LOG`. Точки перелома AQI переведены на полуоткрытые интервалы и отклонение от комфорта; добавлена нормативная основа |
