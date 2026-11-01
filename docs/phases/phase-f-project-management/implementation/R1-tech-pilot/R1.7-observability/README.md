# R1.7 — Наблюдаемость (EPIC-8, R1-часть)

**Релиз:** [R1 — завершение технического пилота](../README.md)  
**Оглавление:** [../../README.md](../../README.md)

## Задачи этапа

Выполняются сверху вниз; столбец «Зависит от» перечисляет задачи, которые обязаны быть завершены раньше.

| ID | Задача | Результат | Зависит от | Трассировка |
|---|---|---|---|---|
| [R1.7.1](R1.7.1-grafana-dashboard.md) | Дашборд Grafana: задержка и доля ошибок по каждому модулю ядра | US-801 принят | [R0.2.2](../../R0-mvp/R0.2-platform/R0.2.2-otel-httpx.md) | US-801, FR-36 |
| [R1.7.2](R1.7.2-status-page.md) | Страница состояния: доступность за 30 дней, открытые инциденты | US-803 принят | [R1.7.1](R1.7.1-grafana-dashboard.md) | US-803, FR-36 |
| [R1.7.3](R1.7.3-alert-registry-playbooks.md) | Реестр оповещений и плейбуки для всех метрик, у которых есть оповещение (включая R0.6.4 и R1.3.4) | Каждое оповещение ссылается на плейбук `13-runbook.md` | [R1.7.1](R1.7.1-grafana-dashboard.md) | roadmap, раздел 4.1 |

## Контрольная точка и примечания

- **Выкат.** Порядок: `deploy/staging/install.sh` (ключ вебхука
  Alertmanager `ALVEOLA_STATUS__WEBHOOK_TOKEN`, R1.7.2) и `kubectl apply -k
  deploy/staging` (метрики Keycloak, доступ Prometheus к его порту 9000,
  R1.7.3) — до образа. Администратор стека наблюдаемости (`observability`)
  загружает все файлы `deploy/monitoring/prometheus`, дашборд
  `deploy/monitoring/grafana/alveola-modules.json`, задания опроса
  `emqx-stats` и `keycloak`, маршрут Alertmanager
  `deploy/monitoring/alertmanager/alveola.yaml` и Secret с ключом вебхука
  (`deploy/monitoring/README.md`).
- **Документы комплекта.** Правки `13-runbook.md` (варианты плейбуков
  R0–R1, таблица 3.1), `07-slo-catalog.md` (обратная полнота реестра,
  источник `AL-CRL-STALE`), `06-data-contracts.md` (таблицы инцидентов) и
  контракта `alveola-api.yaml` 1.3.34 — в разделах «Реализация» задач; в
  рабочий комплект их переносит пользователь тем же текстом.
- **Отложено.** Оповещения Kafka, Kafka Connect, RabbitMQ, OpenBao — с
  компонентами на R2 (перечень `TARGET_ONLY` в `scripts/check-alerts.py`).
- **Порядок в истории эталона:** этап выполнен параллельно с R1.6 и
  перенесён поверх R1.6.6; контракт страницы состояния — версия 1.3.37
  (1.3.34–1.3.36 — R1.6.1, R1.6.2, R1.6.4); `AL-NOTIF-CHANNEL` сделан в
  R1.7.3 по исходам попыток доставки модуля оповещений R1.6.
- **Стенд dev:** `make observability-up` — Prometheus :9091 и Grafana :3000.
