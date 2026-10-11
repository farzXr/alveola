# Level 4 — Tenant Management

**Контейнер уровня 3:** [`../../10-c4-component/10e-tenant-management.puml`](../../10-c4-component/10e-tenant-management.puml)
**Пакет:** `internal/tenant/`

Владелец площадок и ролей на них — **источник истины для графа прав**
(BR-28). Движок авторизации владеет решением о доступе, но не правилами.

| # | Файл | Компонент на Level 3 | Пакет |
|---|---|---|---|
| 01 | [01-grpc-api.puml](01-grpc-api.puml) | gRPC API | `adapter/grpcin` |
| 02 | [02-site-manager.puml](02-site-manager.puml) | Site Manager | `app/sites` |
| 03 | [03-site-role-manager.puml](03-site-role-manager.puml) | Site Role Manager | `app/siteroles` |
| 04 | [04-effective-scope-resolver.puml](04-effective-scope-resolver.puml) | Effective Scope Resolver | `domain/scope` |
| 05 | [05-outbox-writer.puml](05-outbox-writer.puml) | Outbox Writer | `platform/outbox` |
| 06 | [06-outbox-publisher.puml](06-outbox-publisher.puml) | Outbox Publisher | `platform/outbox` |
| 07 | [07-quota-service.puml](07-quota-service.puml) | Quota Service | `app/quota` |
| 08 | [08-membership-manager.puml](08-membership-manager.puml) | Membership Manager | `app/members` |
| 09 | [09-subscription-manager.puml](09-subscription-manager.puml) | Subscription Manager | `app/billing` |
| 10 | [10-nonpayment-suspender.puml](10-nonpayment-suspender.puml) | Non-Payment Suspender | `app/billing` |
| 11 | [11-data-request-manager.puml](11-data-request-manager.puml) | Data Request Manager | `app/datareq` |
| 12 | [12-repository.puml](12-repository.puml) | Repository | `adapter/repo` |

## Сквозные артефакты

- [`../00-cross-cutting/transactional-outbox.puml`](../00-cross-cutting/transactional-outbox.puml) — последовательность работы 05 и 06
- [`../00-cross-cutting/authorization-model.md`](../00-cross-cutting/authorization-model.md) — схема отношений, которую наполняет 06
- [`../00-cross-cutting/tenant-isolation.md`](../00-cross-cutting/tenant-isolation.md) — применяется в 12

## Главное правило контейнера

Изменение прав и доменное изменение пишутся **в одной транзакции** через
Outbox Writer (05). Прямой вызов движка авторизации из прикладного кода
запрещён и закрыт сетевой политикой namespace `identity`: единственный
источник записи — Outbox Publisher (06).
