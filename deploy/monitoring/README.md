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
  # Приложение: служебный слушатель (сервис alveola, порт ops).
  - job_name: alveola
    kubernetes_sd_configs:
      - role: endpoints
        namespaces: {names: [alveola]}
    relabel_configs:
      - source_labels: [__meta_kubernetes_service_name, __meta_kubernetes_endpoint_port_name]
        regex: alveola;ops
        action: keep
  # Брокер: счётчик правила telemetry_received (deploy/emqx/emqx.conf).
  - job_name: emqx
    metrics_path: /api/v5/prometheus/data_integration
    static_configs:
      - targets: ["emqx.alveola.svc:18083"]
```

Сетевой доступ: Prometheus → служебный порт приложения —
`networkPolicy.metricsFrom` чарта; Prometheus → порт 18083 брокера —
`deploy/staging/networkpolicy.yaml` (`allow-emqx`).

Локально (`deploy/compose`, приложение — `make run`) оба источника
читаются напрямую:

```sh
curl -s localhost:18083/api/v5/prometheus/data_integration | grep 'emqx_rule_matched{id="telemetry_received"}'
curl -s localhost:9090/metrics | grep alveola_ingestion_bus_position_total
```
