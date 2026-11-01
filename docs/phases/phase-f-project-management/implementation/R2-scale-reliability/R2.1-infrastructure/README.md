# R2.1 — Целевая инфраструктура

**Релиз:** [R2 — масштабирование и надёжность](../README.md)  
**Оглавление:** [../../README.md](../../README.md)

## Задачи этапа

Выполняются сверху вниз; столбец «Зависит от» перечисляет задачи, которые обязаны быть завершены раньше.

| ID | Задача | Результат | Зависит от | Трассировка |
|---|---|---|---|---|
| [R2.1.1](R2.1.1-kubernetes-zones.md) | Kubernetes в трёх зонах; пространства имён по `12-deployment-plan.md`, раздел 1.1; `staging` с тем же составом пространств имён | Топология соответствует плану | [R2.0.1](../R2.0-decisions/R2.0.1-cloud-provider.md) | `12-deployment-plan.md` |
| [R2.1.2](R2.1.2-postgres-cnpg.md) | PostgreSQL на CloudNativePG, PITR в объектное хранилище | Отказ узла переживается | [R2.0.4](../R2.0-decisions/R2.0.4-managed-vs-self-hosted-db.md) | `12-deployment-plan.md`, раздел 4 |
| [R2.1.3](R2.1.3-clickhouse-replicas.md) | ClickHouse с репликами, RPO ≤ 15 мин | Подтверждено по `12-deployment-plan.md`, раздел 4.1 | [R2.0.4](../R2.0-decisions/R2.0.4-managed-vs-self-hosted-db.md) | `04-sla.md`, раздел 5 |
| [R2.1.4](R2.1.4-redis-openbao-mesh.md) | Redis Sentinel, OpenBao, mesh | Секреты из OpenBao; mTLS между сервисами | [R2.0.2](../R2.0-decisions/R2.0.2-service-mesh.md) | `13a`, разделы 11.4, 11.5 |
