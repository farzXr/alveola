# R2.2 — Шина событий (EPIC-4, EPIC-5)

**Релиз:** [R2 — масштабирование и надёжность](../README.md)  
**Оглавление:** [../../README.md](../../README.md)

## Задачи этапа

Выполняются сверху вниз; столбец «Зависит от» перечисляет задачи, которые обязаны быть завершены раньше.

| ID | Задача | Результат | Зависит от | Трассировка |
|---|---|---|---|---|
| [R2.2.1](R2.2.1-kafka-strimzi.md) | Kafka на Strimzi в режиме KRaft, RF=3; топики ресурсами Kubernetes; права сервисных принципалов только на свои топики | Чтение топика показаний принципалом Notifications отклоняется (шаг 6 набора изоляции) | [R2.1.1](../R2.1-infrastructure/R2.1.1-kubernetes-zones.md) | NFR-REL-1, NFR-SEC-2 |
| [R2.2.2](R2.2.2-msgbus-kafka-adapter.md) | Адаптер `platform/msgbus` на franz-go вместо внутренней очереди | Объявления портов в `app` не изменились | [R2.2.1](R2.2.1-kafka-strimzi.md) | NFR-MAINT-1 |
| [R2.2.3](R2.2.3-schema-registry.md) | Apicurio Registry; шаг 5 конвейера в режиме FULL_TRANSITIVE | Несовместимая схема не сливается | [R2.2.1](R2.2.1-kafka-strimzi.md) | `06-data-contracts.md`, раздел 6.1 |
| [R2.2.4](R2.2.4-dlq-topics.md) | DLQ на топиках `*.dlq`; `TC-NFR-REL2-01` проходит без изменений | US-402 подтверждён на новой реализации | [R2.2.2](R2.2.2-msgbus-kafka-adapter.md) | US-402, NFR-REL-2 |
| [R2.2.5](R2.2.5-mqtt-kafka-bridge.md) | Мост MQTT → Kafka (Kafka Connect, не менее двух экземпляров); метрика US-403 считает реальное смещение | US-403 подтверждён | [R2.2.2](R2.2.2-msgbus-kafka-adapter.md), [R2.3.1](../R2.3-mqtt-cluster/R2.3.1-emqx-cluster.md) | US-403, NFR-REL-1 |
