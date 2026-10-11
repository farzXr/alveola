# Level 4 — Monitoring & Rules (Core)

**Контейнер уровня 3:** [`../../10-c4-component/10c-monitoring-rules.puml`](../../10-c4-component/10c-monitoring-rules.puml)
**Пакет:** `internal/monitoring/`

## Артефакты уровня контейнера (`00-*`)

Относятся не к одному компоненту, а к нескольким сразу:

| Файл | Что описывает | Каких компонентов касается |
|---|---|---|
| [00-domain-model.puml](00-domain-model.puml) | Агрегаты, значения, инварианты | 02, 03, 07, 08, 09, 10 |
| [00-alert-lifecycle.puml](00-alert-lifecycle.puml) | Состояния тревоги и переходы | 09, 10, 11 |

Два артефакта `00-*` описывают **один и тот же автомат** с двух сторон:
доменная модель — в терминах фаз оценки правила (`NORMAL`, `PENDING`,
`FIRING`, `RECOVERING`), жизненный цикл — в терминах состояний тревоги
(`FIRING`, `ACKNOWLEDGED`, `RESOLVED`). Соответствие приведено в обоих
файлах и обязано совпадать; расхождение между ними — дефект
документации, а не два разных взгляда. Логика переходов задана один
раз — в [07-threshold-evaluator.puml](07-threshold-evaluator.puml).

## Компоненты

| # | Файл | Компонент на Level 3 | Пакет |
|---|---|---|---|
| 01 | [01-grpc-api.puml](01-grpc-api.puml) | gRPC API | `adapter/grpcin` |
| 02 | [02-rule-manager.puml](02-rule-manager.puml) | Rule Manager | `app/rules` |
| 03 | [03-effective-rule-resolver.puml](03-effective-rule-resolver.puml) | Effective Rule Resolver | `domain/rules` |
| 04 | [04-rule-set-cache.puml](04-rule-set-cache.puml) | Rule Set Cache | `adapter/cache` |
| 05 | [05-reading-consumer.puml](05-reading-consumer.puml) | Validated Reading Consumer | `adapter/bus` |
| 06 | [06-status-consumer.puml](06-status-consumer.puml) | Device Status Consumer | `adapter/bus` |
| 07 | [07-threshold-evaluator.puml](07-threshold-evaluator.puml) | Threshold Evaluator | `domain/eval` |
| 08 | [08-rule-state-store.puml](08-rule-state-store.puml) | Rule State Store | `adapter/repo` |
| 09 | [09-alert-lifecycle-manager.puml](09-alert-lifecycle-manager.puml) | Alert Lifecycle Manager | `app/alerts` |
| 10 | [10-deduplicator.puml](10-deduplicator.puml) | Deduplicator (чистая функция решения) | `domain/alerts` |
| 11 | [11-repeat-scheduler.puml](11-repeat-scheduler.puml) | Repeat Scheduler | `app/repeat` |
| 12 | [12-alert-repository.puml](12-alert-repository.puml) | Alert Repository | `adapter/repo` |
| 13 | [13-alert-producer.puml](13-alert-producer.puml) | Alert Event Producer: запись в исходящую таблицу и отдельный процесс публикации | `adapter/outbox`, `cmd/monitoring-outbox-publisher` |
| 14 | [14-dlq-producer.puml](14-dlq-producer.puml) | Dead Letter Producer | `adapter/bus` |

## Путь показания

```
telemetry.validated → Reading Consumer (05)
   └─ Effective Rule Resolver (03) ←→ Rule Set Cache (04)
        └─ Threshold Evaluator (07) ←→ Rule State Store (08)
             └─ Alert Lifecycle Manager (09) ←→ Deduplicator (10)
                  ├─ Repeat Scheduler (11)
                  ├─ Alert Repository (12)
                  └─ Alert Outbox Writer (13) → rules.OUTBOX
                       └─ monitoring-outbox-publisher (13) → alerts.events.v1

device.status.changed → Status Consumer (06) → Alert Lifecycle Manager (09)
device.binding.changed → Status Consumer (06) → 04 (сброс кэша)
                                              → 09 (площадка открытых тревог)
отказ на любом шаге → Dead Letter Producer (14) → <входной топик>.dlq.v1
```

Шаги 01–12 выполняются **в одной транзакции**; публикация в брокер идёт
из исходящей таблицы отдельным процессом. Прямая публикация после
коммита — двойная запись: отказ между коммитом и публикацией даёт
тревогу без оповещения.

## Сквозные артефакты

- [`../00-cross-cutting/tenant-isolation.md`](../00-cross-cutting/tenant-isolation.md) — применяется в 08 и 12
- [`../00-cross-cutting/authorization-model.md`](../00-cross-cutting/authorization-model.md) — область действия приходит от Gateway в 01
- [`../00-cross-cutting/transactional-outbox.puml`](../00-cross-cutting/transactional-outbox.puml) — шаблон, по которому построены 13 и публикатор

## Сквозные решения, затрагивающие этот контейнер

| Решение | Как применено |
|---|---|
| Р-3 (владелец напоминаний) | Расписание напоминаний — в этом контексте (09, 11), служба доставки только исполняет |
| Р-4 (подтверждение и подавление дубликатов) | Ключ подавления, частичный индекс уникальности и решение о создании — здесь (10, 12) |
| Р-11 (квота правил) | Занятое считает этот сервис, лимит приходит из контекста организаций (02) |
| Р-12 (две очереди оповещений) | Не применяется: приоритет задаётся в событии, разделение очередей — на стороне доставки |
