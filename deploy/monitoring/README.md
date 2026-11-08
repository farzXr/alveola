# deploy/monitoring

Правила Prometheus платформы и их модульные тесты (R0.6.4), дашборды
Grafana (R1.7.1). На R0–R1 Prometheus, Alertmanager и Grafana
предоставлял кластерный стек наблюдаемости (пространство имён
`observability`, `12-deployment-plan.md`), которому передавались файлы
правил, дашборды и задания опроса ниже. С R2.6.1 стек разворачивает
`deploy/observability/install.sh`: правила этого каталога — ConfigMap
`alveola-prometheus-rules`, маршруты `alertmanager/alveola.yaml` —
значение Alertmanager, `loki/retention.yaml` — значения Loki, дашборды —
ConfigMap `alveola-dashboards`; задания опроса — в
`deploy/observability/values/prometheus.yaml`. Для стенда dev — профиль
`observability` в `deploy/compose` (`make observability-up`, раздел
«Стенд dev»).

| Файл | Назначение |
|---|---|
| `prometheus/ingestion.rules.yaml` | Записи и оповещение сохранности показаний `AL-INGEST-LOSS` (NFR-REL-1, US-403) |
| `prometheus/ingestion.rules.test.yaml` | Модульные тесты правил (`promtool test rules`) |
| `prometheus/backup.rules.yaml` | Возраст последней резервной копии PostgreSQL и ClickHouse, оповещение `AL-BACKUP-AGE` (T-75, M-74; R0.10.4) |
| `prometheus/backup.rules.test.yaml` | Модульные тесты правил резервного копирования |
| `prometheus/scheduler.rules.yaml` | Пропуск периодического задания планировщика `AL-SCHED-MISS` по времени последнего успешного прогона (10k/09; R1.5.1); просрочка заявки на выгрузку или удаление данных `AL-SCHED-FR47` (10k/08; R1.5.2) |
| `prometheus/scheduler.rules.test.yaml` | Модульные тесты правил планировщика |
| `prometheus/modules.rules.yaml` | **Порождён** `scripts/gen-module-rules.py` из путей OpenAPI (`make gen-monitoring`): запросы, доля ответов 5xx и задержка P95/P99 HTTP по модулям ядра (`alveola:http_*{module}`) и по клиентскому API (`alveola:api_*`) — R1.7.1 |
| `prometheus/modules.rules.test.yaml` | Модульные тесты записей по модулям |
| `prometheus/bus.rules.yaml` | Доставки событий шины и доля неуспешных по модулям (`alveola:bus_*{module}`) — R1.7.1 |
| `prometheus/bus.rules.test.yaml` | Модульные тесты записей шины |
| `prometheus/releases.rules.yaml` | Отметки выпусков: новая версия приложения в `target_info` (`alveola:release_started:5m`) — R1.7.1 |
| `prometheus/releases.rules.test.yaml` | Модульные тесты отметок выпусков |
| `prometheus/gateway.rules.yaml` | Клиентский API: `AL-GW-LAT` — R1.7.3 (`AL-GW-AVAIL` — с R2.6.2 в `slo.rules.yaml`) |
| `prometheus/identity.rules.yaml` | Вход: `AL-AUTH-FAIL` по метрикам Keycloak — R1.7.3 (`AL-KC-AVAIL` — с R2.6.2 в `slo.rules.yaml`) |
| `slo/catalog.yaml` | Каталог SLO в правилах (R2.6.2, US-802): показатели `07-slo-catalog.md`, раздел 2.4 — источник, цель, вид (события либо время) и оповещение критического уровня; сверяется с таблицей 07 (`scripts/check-alerts.py`) |
| `prometheus/slo.rules.yaml` | **Порождён** `scripts/gen-slo-rules.py` из `slo/catalog.yaml` (`make gen-monitoring`): доля нарушений и скорость расходования бюджета ошибок за 5 мин — 3 сут (`alveola:slo_errors:ratio_rate<W>{slo}`, `alveola:slo_burn_rate:<W>{slo}`), по ревизии пода за 15 мин (`alveola:slo_burn_rate_by_revision:15m`); оповещения `AL-GW-AVAIL`, `AL-KC-AVAIL`, `AL-AUTHZ-AVAIL`, `AL-PG-AVAIL` (вызов) и `AL-SLO-BUDGET` (задача) — R2.6.2 |
| `prometheus/devices.rules.yaml` | PKI и связь устройств: `AL-CRL-STALE`, `AL-CA-EXPIRY`, `AL-CERT-EXPIRY`, `AL-OFFLINE-DETECT`, `AL-DEVICE-DUP` — R1.7.3 |
| `prometheus/storage.rules.yaml` | Хранилища: `AL-PG-FAILOVER`, `AL-PG-REPLAG` (CloudNativePG), `AL-REDIS-DOWN` — R1.7.3; прогноз заполнения тома PostgreSQL `AL-PG-DISK` — R2.6.2 |
| `prometheus/admin.rules.yaml` | Журнал аудита: `AL-AUDIT-FAIL` — R1.7.3 |
| `prometheus/*.rules.test.yaml` | Модульные тесты каждого файла правил (`promtool test rules`) |
| `alertmanager/alveola.yaml` | Конфигурация Alertmanager: оповещения с меткой `status_page` → вебхук приложения `POST /alertmanager/webhook` (R1.7.2); критические — вызов дежурного в часы реакции R2 и мессенджер, предупреждения — задачи, подавление `AL-SLO-BUDGET` при критическом по тому же `slo` (R2.6.2) |
| `loki/retention.yaml` | Срок хранения журналов пространств имён платформы в кластерном Loki — 90 суток (журналы безопасности и входа, R1.8.4 П-6; R1.8.6) |
| `grafana/alveola-modules.json` | Дашборд «Alveola — модули ядра»: задержка и доля ошибок по каждому модулю ядра, конвейер показаний и тревог, шина и исходящие таблицы, движок авторизации и планировщик, отметки выпусков (US-801, FR-36; R1.7.1) |
| `grafana/alveola-slo.json` | Дашборд «Alveola — бюджет ошибок»: скорость расходования бюджета по показателям Каталога SLO за 1 ч, 6 ч, 1 сут, 3 сут, доля месячного бюджета за 3 сут и скорость по ревизии пода (R2.6.2) |
| `grafana/alveola-requests.json` | Дашборд «Alveola — запросы и трассы»: задержка P95/P99, ответы 5xx и медленные запросы клиентского API по сырой гистограмме с exemplar — переход к трассе в Tempo и журналу в Loki (13a, раздел 7; R2.6.1) |

Проверка — `make lint-alerts` (входит в `make lint`, шаг 1 CI):
`promtool check rules`, `promtool test rules` и `scripts/check-alerts.py`
— каждое оповещение есть в реестре (`07-slo-catalog.md`, раздел 2.3), ему
сопоставлен плейбук (`13-runbook.md`, раздел 3.1), и аннотация `runbook`
называет его номер; перечень `slo/catalog.yaml` совпадает с таблицей
`07-slo-catalog.md`, раздел 2.4. С R2.6.2 — и `amtool check-config` с
`amtool config routes test` маршрутов `alertmanager/alveola.yaml`.
promtool — `make tool-promtool`, amtool — `make tool-amtool`.

Дашборды проверяет `make lint-dashboards` (входит в `make lint`):
`scripts/check-dashboards.py` сверяет устройство дашборда (переменная
источника `datasource`, сетка, уникальные панели, аннотация выпусков),
синтаксис каждого запроса (`promtool check rules`) и то, что каждый ряд
запроса существует — как инструмент OpenTelemetry в коде Go, ряд otelhttp,
`target_info` или запись правил — и несёт метки, по которым отбирается.
С R1.7.3 так же проверяются выражения всех правил: оповещение на
несуществующем ряде молчит всегда.

## Дашборды Grafana

Файлы `grafana/*.json` — модель дашборда Grafana 12 (`schemaVersion` 41)
без `id`: их не правят в интерфейсе, а меняют в репозитории. Источник
данных выбирается переменной `datasource` (тип Prometheus). Запросы
построены на записях правил этого каталога и на рядах, которые
приложение отдаёт на `/metrics` служебного слушателя, — поэтому правила
`prometheus/*.rules.yaml` должны быть загружены в тот же Prometheus.

Модуль операции HTTP определяется по шаблону маршрута (`http_route`) из
путей контракта: `scripts/gen-module-rules.py` относит каждый путь к
модулю и отказывает, если путь не подошёл ни под одно правило. Новая
операция контракта требует только `make gen` (входит `gen-monitoring`).

Передача в кластерную Grafana (`observability`): через загрузчик
дашбордов из ConfigMap (метка `grafana_dashboard: "1"`, принятая в
kube-prometheus-stack) —

```sh
kubectl -n observability create configmap alveola-dashboards \
  --from-file=deploy/monitoring/grafana/ --dry-run=client -o yaml \
  | kubectl label --local -f - grafana_dashboard=1 -o yaml \
  | kubectl apply -f -
```

либо импортом файла в интерфейсе Grafana (Dashboards → New → Import).

**Отметки выпусков** (`11-cicd-and-environments.md`, раздел 6) — аннотация
«Выпуски» дашборда по записи `alveola:release_started:5m`: новая версия
приложения (`service_version` ряда `target_info`) в окружении отмечается в
момент появления. Отметку не публикует конвейер: Grafana недоступна
раннерам GitHub, а учётная запись `ci-deployer` ограничена пространством
имён `alveola` (`prometheus/releases.rules.yaml`).

## Срок хранения журналов

Журналы приложения собирает кластерный Loki (`observability`). Срок
хранения журналов пространства имён `alveola` — 90 суток (2160 ч):
перечень процессов обработки ПДн относит их к журналам безопасности и
входа (R1.8.4, раздел 4.2, П-6). Фрагмент `loki/retention.yaml`
администратор стека сливает с конфигурацией Loki 3.x (ключи `compactor` и
`limits_config`; в чарте `grafana/loki` — `loki.compactor` и
`loki.limits_config`). Удаляет записи compactor: без
`retention_enabled: true` срок в `limits_config` не действует.

Проверка фрагмента (R1.8.6) — тем же Loki, слитым с минимальной
конфигурацией: `loki -config.file=<слитый файл> -verify-config` —
`config is valid`; без `delete_request_store` Loki 3 отказывает
(`compactor.delete-request-store should be configured when retention is
enabled`). Журналы входа и администраторов в базе Keycloak хранятся тот же
срок (`deploy/keycloak/README.md`, «Тема входа и сроки журналов»).

## Страница состояния платформы

Оповещение, которое клиент должен увидеть на странице состояния
(`GET /api/v1/status`, US-803; R1.7.2), несёт метку `status_page`:
`outage` — платформа недоступна (засчитывается в простой и даёт состояние
`majorOutage`), `degraded` — работает с деградацией; уровень инцидента —
`incident_severity` (`sev1`…`sev3`, по умолчанию Sev-1 для `outage` и Sev-2
для `degraded`), текст для клиентов — аннотация `public_summary` (без
технических подробностей). Метки и аннотацию проверяет
`scripts/check-alerts.py`. Сейчас их несут `AL-GW-AVAIL` и
`AL-AUTHZ-AVAIL` (`outage`), `AL-KC-AVAIL` (`degraded`, Sev-2),
`AL-GW-LAT` (`degraded`, Sev-3),
`AL-INGEST-LOSS` (`degraded`, Sev-1), `AL-ALERT-E2E` и `AL-NOTIF-E2E`
(`degraded`).

Alertmanager доставляет такие оповещения вебхуком на служебный слушатель
приложения (`alertmanager/alveola.yaml`): срабатывание открывает инцидент,
завершение закрывает. Ключ вебхука — `ALVEOLA_STATUS__WEBHOOK_TOKEN`
Secret `alveola-app` (создаёт `deploy/staging/install.sh`); администратор
стека кладёт его в Secret пространства имён `observability` и монтирует в
Alertmanager:

```sh
kubectl -n observability create secret generic alveola-status-webhook \
  --from-literal=token="$(kubectl -n gateway get secret alveola-app \
    -o jsonpath='{.data.ALVEOLA_STATUS__WEBHOOK_TOKEN}' | base64 -d)"
```

Инцидент без оповещения (подозрение на нарушение изоляции, отказ внешнего
провайдера) и окно планового обслуживания объявляет дежурный подкомандой
`alveola status` (`kubectl -n gateway exec svc/alveola -c alveola -- /alveola status …`).

## Стенд dev

```sh
make up && make migrate
make run                 # приложение на хосте: служебный слушатель :9090
make observability-up    # Prometheus :9091 и Grafana :3000 (профиль observability)
```

Grafana (`http://localhost:3000`, вход без пароля на чтение) открывает
дашборд «Alveola — модули ядра»; Prometheus (`http://localhost:9091`)
загружает все правила этого каталога и опрашивает приложение и брокер
(`deploy/compose/observability/prometheus.yml`). `make down` останавливает и
их.

## Задания опроса

С R2.6.1 задания опроса кластерного Prometheus —
`deploy/observability/values/prometheus.yaml` (`extraScrapeConfigs`):
приложение опрашивается ролью `pod` (serve обоих слотов и публикаторы
отношений), ряды несут метки `namespace`, `pod` и
`rollouts_pod_template_hash` (хэш шаблона пода Argo Rollouts, R2.5.7);
добавлены kube-state-metrics, kubelet (`kubelet_volume_stats_*`) и OTel
Collector. Ниже — задания R0–R1 в исходном виде.

Сверку «метрика правила → задание опроса → разрешение в сетевой политике» выполняет
`scripts/check-scrape.py` (`make lint-scrape`): новому источнику метрик нужны строка в
`SOURCES` и запись в `TARGETS`. Цели заданий — обнаружением подов, а не адресом Service.
Она не проверяет, отдаёт ли экспортёр метрику на деле: это видно только на стенде.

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
        namespaces: {names: [gateway]}
    relabel_configs:
      - source_labels: [__meta_kubernetes_service_name, __meta_kubernetes_endpoint_port_name]
        regex: alveola(-preview)?;ops
        action: keep
  # Брокер: счётчик правила telemetry_received (deploy/emqx/emqx.conf). С
  # кластером (R2.3.1) опрашивается каждый узел, а не Service: счётчики у
  # каждого узла свои, правила их суммируют, а через Service опрос попадал бы
  # на случайный узел.
  - job_name: emqx
    metrics_path: /api/v5/prometheus/data_integration
    kubernetes_sd_configs:
      - role: pod
        namespaces: {names: [devices]}
    relabel_configs:
      - source_labels: [__meta_kubernetes_pod_label_app_kubernetes_io_name, __meta_kubernetes_pod_container_port_name]
        regex: emqx;dashboard
        action: keep
  # PostgreSQL: менеджер экземпляра CloudNativePG, порт metrics (9187) —
  # в том числе время последней копии Barman Cloud Plugin (AL-BACKUP-AGE).
  - job_name: cnpg
    kubernetes_sd_configs:
      - role: pod
        namespaces: {names: [data]}
    relabel_configs:
      - source_labels: [__meta_kubernetes_pod_label_cnpg_io_cluster, __meta_kubernetes_pod_container_port_name]
        regex: alveola-pg;metrics
        action: keep
```

С R1.7.3 — ещё два задания: счётчики брокера (вытеснения сессий,
`AL-DEVICE-DUP`) и Keycloak (порт `management`, `KC_METRICS_ENABLED` и
`KC_EVENT_METRICS_USER_ENABLED` в `deploy/staging/keycloak.yaml`;
`AL-KC-AVAIL`, `AL-AUTH-FAIL`):

```yaml
  - job_name: emqx-stats
    metrics_path: /api/v5/prometheus/stats
    kubernetes_sd_configs:
      - role: pod
        namespaces: {names: [devices]}
    relabel_configs:
      - source_labels: [__meta_kubernetes_pod_label_app_kubernetes_io_name, __meta_kubernetes_pod_container_port_name]
        regex: emqx;dashboard
        action: keep
  - job_name: keycloak
    kubernetes_sd_configs:
      - role: pod
        namespaces: {names: [identity]}
    relabel_configs:
      - source_labels: [__meta_kubernetes_pod_label_app_kubernetes_io_name, __meta_kubernetes_pod_container_port_name]
        regex: keycloak;management
        action: keep
```

С R2.2.5 — ещё два задания: экспортёр кластера Kafka (прирост смещения
`telemetry.raw.v1` для `AL-INGEST-LOSS`, отставание группы для `AL-INGEST-LAG`)
и воркеры моста (`AL-CONNECT-STATE`):

```yaml
  - job_name: kafka-exporter
    kubernetes_sd_configs:
      - role: pod
        namespaces: {names: [telemetry]}
    relabel_configs:
      - source_labels: [__meta_kubernetes_pod_label_strimzi_io_name, __meta_kubernetes_pod_container_port_name]
        regex: alveola-kafka-exporter;tcp-prometheus
        action: keep
  - job_name: kafka-connect
    kubernetes_sd_configs:
      - role: pod
        namespaces: {names: [telemetry]}
    relabel_configs:
      - source_labels: [__meta_kubernetes_pod_label_strimzi_io_cluster, __meta_kubernetes_pod_label_strimzi_io_kind, __meta_kubernetes_pod_container_port_name]
        regex: mqtt-bridge;KafkaConnect;tcp-prometheus
        action: keep
```

С R2.4.1 — брокер очереди уведомлений RabbitMQ (порт `prometheus` 15692
узлов `alveola-rabbitmq`, показатели по каждой очереди —
`prometheus.return_per_object_metrics` в `deploy/staging/rabbitmq.yaml`;
глубина очередей в `AL-NOTIF-QUEUE`). `AL-RMQ-QUORUM` — по готовности
подов StatefulSet `alveola-rabbitmq-server` из kube-state-metrics. Задание
в `deploy/observability/values/prometheus.yaml`:

```yaml
  - job_name: rabbitmq
    kubernetes_sd_configs:
      - role: pod
        namespaces: {names: [notifications]}
    relabel_configs:
      - source_labels: [__meta_kubernetes_pod_label_app_kubernetes_io_name, __meta_kubernetes_pod_container_port_name]
        regex: alveola-rabbitmq;prometheus
        action: keep
```

Время последней суточной копии ClickHouse — состояние CronJob
`clickhouse-backup` из kube-state-metrics (метрика
`kube_cronjob_status_last_successful_time`), который входит в кластерный
стек наблюдаемости.

Сетевой доступ: Prometheus → служебный порт приложения —
`networkPolicy.metricsFrom` чарта; Prometheus → порт 18083 брокера —
`deploy/staging/networkpolicy.yaml` (`allow-emqx`); Prometheus → порт 9187
PostgreSQL — там же (`allow-alveola-to-postgres`); Prometheus → порт 9000
Keycloak — там же (`allow-keycloak`, R1.7.3); Prometheus → порт 9404
экспортёра Kafka — `deploy/staging/kafka.yaml` (`allow-kafka-exporter`) и воркеров
моста — политика чарта `deploy/helm/kafka-connect`; Prometheus → порт 15692
RabbitMQ — `deploy/staging/networkpolicy.yaml` (`allow-rabbitmq`, R2.4.1).

Локально (`deploy/compose`, приложение — `make run`) оба источника
читаются напрямую:

```sh
curl -s localhost:18083/api/v5/prometheus/data_integration | grep 'emqx_rule_matched{id="telemetry_received"}'
curl -s localhost:9090/metrics | grep alveola_ingestion_bus_position_total
```
