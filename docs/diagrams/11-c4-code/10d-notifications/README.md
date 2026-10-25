# Level 4 — Notifications

**Контейнер уровня 3:** [`../../10-c4-component/10d-notifications.puml`](../../10-c4-component/10d-notifications.puml)
**Пакет:** `internal/notification/`

| # | Файл | Компонент на Level 3 | Пакет |
|---|---|---|---|
| 01 | [01-alert-consumer.puml](01-alert-consumer.puml) | Event Consumer (тревоги и системные уведомления) | `adapter/bus` |
| 02 | [02-recipient-selector.puml](02-recipient-selector.puml) | Recipient Selector | `app/recipients` |
| 03 | [03-preference-dnd-evaluator.puml](03-preference-dnd-evaluator.puml) | Preference & DND Evaluator | `domain/prefs`; чтение и изменение предпочтений — `app/preferences`, выбор каналов адресата — `app/recipients` (R1.6.4) |
| 04 | [04-channel-router.puml](04-channel-router.puml) | Channel Router | `app/routing` |
| 05 | [05-push-provider-selector.puml](05-push-provider-selector.puml) | Push Provider Selector | `domain/push`; один push-канал адресату — `app/recipients`, резерв при отказе провайдера — `app/delivery` (R2.7.3) |
| 06 | [06-priority-enqueuer.puml](06-priority-enqueuer.puml) | Task Enqueuer (две очереди по срочности) | `adapter/amqp` |
| 07 | [07-delivery-workers.puml](07-delivery-workers.puml) | Delivery Workers | `app/delivery` |
| 08 | [08-email-adapter.puml](08-email-adapter.puml) | Email Adapter | `adapter/email` |
| 09 | [09-sms-adapter.puml](09-sms-adapter.puml) | SMS Adapter | `adapter/sms` |
| 10 | [10-push-adapters.puml](10-push-adapters.puml) | Push Adapters | `adapter/push`: Web Push (R0.8.6), RuStore Push и FCM HTTP v1, `Dispatcher` по провайдеру (R2.7.3) |
| 11 | [11-retry-dlx-handler.puml](11-retry-dlx-handler.puml) | Retry Handler (лестница очередей 1/5/15 с) | `app/retry` |
| 12 | [12-delivery-log-writer.puml](12-delivery-log-writer.puml) | Delivery Log Writer | `adapter/repo` |
| 13 | [13-contact-channel-manager.puml](13-contact-channel-manager.puml) | Contact Channel Manager | `app/channels`; выключатель push организации — `app/channels/policy.go` (R2.7.3) |
| 14 | [14-grpc-api.puml](14-grpc-api.puml) | gRPC API | `adapter/grpcin` |

## Путь оповещения

```
alerts.events.v1 (ключ alert_id) ─┐
notifications.requested.v1 ───────┴→ Event Consumer (01)
  └─ Recipient Selector (02)   ← движок авторизации: LookupSubjects,
       │                         один вызов на тревогу
       └─ Preference & DND (03)
            └─ Channel Router (04) → Push Provider Selector (05)
                 │     ↑ тариф организации (набор каналов, квота SMS)
                 └─ Task Enqueuer (06) → notifications.critical
                                       → notifications.default
                                           └─ Delivery Workers (07)
                                                ├─ Email (08) / SMS (09) / Push (10)
                                                ├─ Retry Handler (11)
                                                │    → notifications.retry.1s/5s/15s
                                                │    → notifications.dlq
                                                └─ Delivery Log (12)
```

**Граница бюджетов проходит по очереди (06).** Полный путь тревоги
(Каталог SLO, раздел 15.2): приём и расчёт индекса ≤ 1 с, оценка правил
≤ 2 с, отбор адресатов ≤ 2 с, ожидание в очереди критических ≤ 2 с,
доставка во внешний канал ≤ 16 с. Сумма стадий — 23 с при внутреннем
показателе 25 с и внешнем обещании 30 с (NFR-PERF-2).

Прежде для одного бюджета в документах приводились три несовпадающих
числа (21 с с «запасом 9 с», отдельно «≤ 20 с» и фактическая сумма
25 с); здесь и в каталоге SLO — один набор.

## Что в этом контейнере устроено неочевидно

| Место | Решение и причина |
|---|---|
| Один топик тревог, не два (01) | Между двумя топиками порядка нет ни при каком ключе: отмена могла прийти раньше оповещения, которое она отменяет |
| Ключ идемпотентности ≠ ключ подавления (01) | Ключ подавления не содержит номера повтора, поэтому второе напоминание считалось бы дубликатом и FR-29 не выполнялся бы |
| Две очереди, не приоритеты (06, 07) | Кворумная очередь не поддерживает приоритеты, а приоритет применяется лишь в момент выдачи и не действует, если задания уже розданы (решение Р-12) |
| Лестница очередей повтора (11) | Срок жизни очереди фиксирован, а срок жизни отдельного сообщения задерживает всё, что стоит за ним в очереди |
| Резервный канал — в задании (04, 11) | Обработчик неразобранных заданий не знает получателя, а «следующий настроенный канал» уже обслуживается отдельным заданием |
| Пробный тариф в таблице каналов (04) | Неполный перебор по тарифу давал пустой перечень каналов: в пробный период не уходило ни одно оповещение |
| Код аутентичности вместо хеша (13) | Множество телефонных номеров перебирается за часы, поэтому простой хеш номера номер не скрывает |
| Критическое без доступного выбранного канала — гарантированным каналом (03, 02; FR-30a, R1.6.4) | Выбранный канал критических в окне тишины без подтверждённого контакта (подписку отозвали после настройки) или все каналы выключены — критическое уходит на адрес учётной записи (`channelOverrideRule`): молча не доставить нельзя. Некритическое без каналов не доставляется и записи не получает — пользователь выключил каналы сам; подавленное окном — запись `SUPPRESSED` с причиной `DND_WINDOW` |
| Предпочтения — ключ `(tenant_id, user_id)` и консультативная блокировка изменения (R1.6.4) | Строка под RLS в организации участника; изменение сверяет `If-Match` и пишет под `pg_advisory_xact_lock` пользователя: `FOR UPDATE` не заблокировал бы ещё не созданную строку |
| Последний канал критических оповещений не удаляется (13; FR-28b, R1.6.3) | Удаление решается над всеми действующими каналами пользователя под блокировкой строк (`LockActiveOfUser`, порядок — по идентификатору): проверка одного канала пропустила бы два одновременных удаления двух последних каналов — каждое видело бы второй ещё действующим |

## Сквозные артефакты

- [`../00-cross-cutting/authorization-model.md`](../00-cross-cutting/authorization-model.md) — применяется в 02
- [`../00-cross-cutting/tenant-isolation.md`](../00-cross-cutting/tenant-isolation.md) — применяется в 12 и 13

## Сквозные решения, затрагивающие этот контейнер

| Решение | Как применено |
|---|---|
| Р-3 (владелец напоминаний) | Напоминания планирует Monitoring & Rules; здесь только доставка и отмена заданий, уже стоящих в очереди |
| Р-6 (канал SMS) | Pro и Enterprise, квота 100 в месяц; при исчерпании квоты канал заменяется гарантированным, оповещение не отменяется |
| Р-12 (две очереди) | Очереди `notifications.critical` и `notifications.default` с раздельными пулами обработчиков |
