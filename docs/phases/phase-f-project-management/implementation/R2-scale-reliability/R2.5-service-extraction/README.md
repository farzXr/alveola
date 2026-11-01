# R2.5 — Выделение модулей в сервисы

**Релиз:** [R2 — масштабирование и надёжность](../README.md)  
**Оглавление:** [../../README.md](../../README.md)

Порядок — от модулей, которые только потребляют события, к модулям, от
которых зависят все: потребителя можно выделить, не трогая никого, а
Tenant и Identity нужны всем остальным и выделяются, когда gRPC-клиенты
уже обкатаны.

## Задачи этапа

Выполняются сверху вниз; столбец «Зависит от» перечисляет задачи, которые обязаны быть завершены раньше.

| ID | Задача | Результат | Зависит от | Трассировка |
|---|---|---|---|---|
| [R2.5.1](R2.5.1-extraction-template.md) | Шаблон выделения: `cmd/<service>`, gRPC-клиент как реализация чужого `port`, Helm-чарт сервиса, независимое версионирование | Шаблон описан и применён на первом сервисе | [R2.2.2](../R2.2-event-bus/R2.2.2-msgbus-kafka-adapter.md) | NFR-MAINT-1 |
| [R2.5.2](R2.5.2-extract-notifications.md) | Выделение Notifications | `buf breaking` проходит без изменений контрактов | [R2.5.1](R2.5.1-extraction-template.md), [R2.4.1](../R2.4-notification-queue/R2.4.1-rabbitmq-queues.md) | NFR-MAINT-1 |
| [R2.5.3](R2.5.3-extract-telemetry.md) | Выделение Telemetry Ingestion и Telemetry Aggregation | То же | [R2.5.2](R2.5.2-extract-notifications.md), [R2.2.5](../R2.2-event-bus/R2.2.5-mqtt-kafka-bridge.md) | NFR-MAINT-1 |
| [R2.5.4](R2.5.4-extract-monitoring-runtime.md) | Выделение Monitoring & Rules и Device Runtime | То же | [R2.5.3](R2.5.3-extract-telemetry.md) | NFR-MAINT-1 |
| [R2.5.5](R2.5.5-extract-devices.md) | Выделение Device Provisioning и Device Identity (общая схема `devices` — Shared Kernel) | То же | [R2.5.4](R2.5.4-extract-monitoring-runtime.md) | NFR-MAINT-1, Р-10 |
| [R2.5.6](R2.5.6-extract-core.md) | Выделение Tenant, Identity, Admin, Scheduler; Gateway остаётся BFF | Монолит больше не развёртывается | [R2.5.5](R2.5.5-extract-devices.md) | NFR-MAINT-1 |
| [R2.5.7](R2.5.7-rollout-strategies.md) | Стратегии выката по `11-cicd`, раздел 3.2: canary по burn rate для обслуживающих запросы, blue-green для потребителей | Автооткат проверен на учебной регрессии | [R2.0.5](../R2.0-decisions/R2.0.5-canary-tool.md), [R2.5.6](R2.5.6-extract-core.md) | `11-cicd`, раздел 3.2 |
