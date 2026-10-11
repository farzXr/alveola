# deploy/monitoring

Правила Prometheus платформы и их модульные тесты (R0.6.4). Сам
Prometheus и Alertmanager в этом репозитории не разворачиваются: на
R0–R1 их предоставляет кластерный стек наблюдаемости (пространство имён
`observability`, `12-deployment-plan.md`), которому передаются файлы
правил и задания опроса ниже.

| Файл | Назначение |
|---|---|
| `prometheus/ingestion.rules.yaml` | Записи и оповещение сохранности показаний `AL-INGEST-LOSS` (NFR-REL-1, US-403) |
| `prometheus/ingestion.rules.test.yaml` | Модульные тесты правил (`promtool test rules`) |
| `prometheus/backup.rules.yaml` | Возраст последней резервной копии PostgreSQL и ClickHouse, оповещение `AL-BACKUP-AGE` (T-75, M-74; R0.10.4) |
| `prometheus/backup.rules.test.yaml` | Модульные тесты правил резервного копирования |
| `prometheus/scheduler.rules.yaml` | Пропуск периодического задания планировщика `AL-SCHED-MISS` по времени последнего успешного прогона (10k/09; R1.5.1); просрочка заявки на выгрузку или удаление данных `AL-SCHED-FR47` (10k/08; R1.5.2) |
| `prometheus/scheduler.rules.test.yaml` | Модульные тесты правил планировщика |

Проверка — `make lint-alerts` (входит в `make lint`, шаг 1 CI):
`promtool check rules`, `promtool test rules` и `scripts/check-alerts.py`
— каждое оповещение есть в реестре (`07-slo-catalog.md`, раздел 2.3), ему
сопоставлен плейбук (`13-runbook.md`, раздел 3.1), и аннотация `runbook`
называет его номер. promtool — `make tool-promtool`.

## Задания опроса

Оповещению нужны оба источника: брокер (принятые показания) и
приложение (позиция в шине).

```yaml
scrape_configs:
  # Приложение: служебный слушатель (сервис alveola, порт ops). В prod
  # (синее-зелёное развёртывание, R0.10.5) сервис alveola указывает на
  # активный слот, alveola-preview — на неактивный: он тоже потребляет
  # сообщения, и его метрики нужны правилам.
  - job_name: alveola
    kubernetes_sd_configs:
      - role: endpoints
        namespaces: {names: [alveola]}
    relabel_configs:
      - source_labels: [__meta_kubernetes_service_name, __meta_kubernetes_endpoint_port_name]
        regex: alveola(-preview)?;ops
        action: keep
  # Брокер: счётчик правила telemetry_received (deploy/emqx/emqx.conf).
  - job_name: emqx
    metrics_path: /api/v5/prometheus/data_integration
    static_configs:
      - targets: ["emqx.alveola.svc:18083"]
  # PostgreSQL: менеджер экземпляра CloudNativePG, порт metrics (9187) —
  # в том числе время последней копии Barman Cloud Plugin (AL-BACKUP-AGE).
  - job_name: cnpg
    kubernetes_sd_configs:
      - role: pod
        namespaces: {names: [alveola]}
    relabel_configs:
      - source_labels: [__meta_kubernetes_pod_label_cnpg_io_cluster, __meta_kubernetes_pod_container_port_name]
        regex: alveola-pg;metrics
        action: keep
```

Время последней суточной копии ClickHouse — состояние CronJob
`clickhouse-backup` из kube-state-metrics (метрика
`kube_cronjob_status_last_successful_time`), который входит в кластерный
стек наблюдаемости.

Сетевой доступ: Prometheus → служебный порт приложения —
`networkPolicy.metricsFrom` чарта; Prometheus → порт 18083 брокера —
`deploy/staging/networkpolicy.yaml` (`allow-emqx`); Prometheus → порт 9187
PostgreSQL — там же (`allow-alveola-to-postgres`).

Локально (`deploy/compose`, приложение — `make run`) оба источника
читаются напрямую:

```sh
curl -s localhost:18083/api/v5/prometheus/data_integration | grep 'emqx_rule_matched{id="telemetry_received"}'
curl -s localhost:9090/metrics | grep alveola_ingestion_bus_position_total
```
