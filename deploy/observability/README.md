# deploy/observability

Стек наблюдаемости пространства имён `observability` (R2.6.1;
`12-deployment-plan.md`, раздел 1.1; `13a-technology-stack.md`, раздел 7).
Правила, маршруты Alertmanager, срок хранения журналов и дашборды —
`deploy/monitoring`; этот каталог их разворачивает.

| Файл | Назначение |
|---|---|
| `install.sh` | Установка и обновление стека администратором: секреты, ConfigMap правил и дашбордов, выпуски чартов закреплённых версий |
| `networkpolicy.yaml` | Запрет входящих и исходящих по умолчанию и явные разрешения каждого компонента |
| `values/otel-collector.yaml` | OTel Collector (contrib): приём OTLP, метаданные Kubernetes, вырезание ПДн, tail sampling, экспорт в Tempo и Loki |
| `values/tempo.yaml` | Tempo, монолитный режим, блоки трасс в S3, срок 14 суток |
| `values/loki.yaml` | Loki, монолитный режим, TSDB в S3, индексная метка `namespace` журнала OTLP |
| `values/prometheus.yaml` | Prometheus (exemplar-storage, срок 35 суток, задания опроса платформы), Alertmanager, kube-state-metrics |
| `values/grafana.yaml` | Grafana: источники данных с переходами exemplar → трасса → журнал, дашборды из ConfigMap |

## Поток данных

```
alveola (gateway) ──OTLP/gRPC 4317──► otel-collector ──OTLP──► tempo ──► S3 (alveola-traces-*)
        │                                   └────OTLP HTTP──► loki  ──► S3 (alveola-logs-*)
        └── /metrics (OpenMetrics, exemplar) ◄── prometheus ──► alertmanager ──► вебхук сводки состояния,
                                                    ▲                           вызов дежурного, мессенджер, задачи
                        grafana ── prometheus / tempo / loki / alertmanager
```

- **Трассы.** SDK приложения отправляет все спаны (`ParentBased`,
  `sample_ratio` 1.0); Collector решает по трассе целиком (tail
  sampling): все трассы с ошибкой, все длиннее 500 мс (P99 клиентского API,
  `07-slo-catalog.md`, раздел 3), 1 % остальных (13a, раздел 7, правило 2).
  Collector — одна реплика: трасса должна прийти в один экземпляр.
- **Журнал.** `slog` → мост otelslog → OTLP; запись несёт `trace_id` и
  `span_id`, Loki хранит их структурными метаданными. Индексные метки —
  `service_name` и `namespace` (селектор срока хранения
  `deploy/monitoring/loki/retention.yaml`). Журнал аудита сюда не попадает.
- **ПДн** (13a, раздел 7, правило 3): Collector удаляет атрибуты с адресом
  почты, телефоном, push-токеном и значением телеметрии по шаблону имени,
  маскирует похожие на адрес и телефон значения в остальных атрибутах и в
  теле записи.
- **Метрики** приложения в Collector не идут: Prometheus опрашивает
  служебный порт (OpenMetrics с exemplar `trace_id`/`span_id`).

## Корреляция в Grafana

- точка гистограммы задержки (панели с exemplar, дашборд «Alveola — запросы
  и трассы») — ссылки «Трасса в Tempo» и «Журнал трассы в Loki» (Explore с
  запросом `{service_name=~".+"} | trace_id="<id>"`): от метрики к журналу
  в один шаг;
- трасса или спан в Tempo — «Logs for this span» (tracesToLogsV2);
- запись журнала в Loki — ссылка «Трасса в Tempo» по полю `trace_id`
  (структурные метаданные OTLP либо поле JSON журнала stdout).

## Установка

Бакеты и регион — выход `observability` OpenTofu окружения
(`deploy/tofu/envs/<окружение>`); ключ сервисного пользователя с доступом к
обоим бакетам создаёт администратор в панели. Пространство имён
`observability` — из `deploy/staging/namespaces.yaml` (R2.1.1).

```sh
KUBECONFIG=~/.kube/alveola-prod.yaml \
OBS_S3_ENDPOINT=s3.ru-6.storage.selcloud.ru OBS_S3_REGION=ru-6 \
OBS_S3_LOGS_BUCKET=alveola-logs-prod OBS_S3_TRACES_BUCKET=alveola-traces-prod \
OBS_S3_ACCESS_KEY_ID=<…> OBS_S3_SECRET_ACCESS_KEY=<…> \
OBS_ONCALL_CALL_URL=<вебхук телефонии> OBS_ONCALL_CHAT_URL=<вебхук мессенджера> \
OBS_TICKETS_URL=<вебхук трекера задач> \
  deploy/observability/install.sh
```

Адреса `OBS_ONCALL_*` и `OBS_TICKETS_URL` — получатели оповещений
дежурных (R2.6.2, `deploy/monitoring/alertmanager/alveola.yaml`):
критический уровень — голосовой вызов в часы реакции R2 и мессенджер,
предупреждение — задача; они кладутся в Secret `alveola-oncall`.

Повторный запуск обновляет правила, дашборды и выпуски; секреты
(`observability-s3`, `grafana-admin`, `alveola-status-webhook`,
`alveola-oncall`) не перезаписываются. Ключ вебхука сводки состояния копируется из Secret
`alveola-app` пространства имён `gateway` — запускать после
`deploy/staging/install.sh` (или повторить).

Интерфейс: `kubectl -n observability port-forward svc/grafana 3000:80`,
вход `admin` с паролем из Secret `grafana-admin`.

Приложение отправляет OTLP на `http://otel-collector.observability.svc:4317`
(`config.otel.endpoint` чарта `deploy/helm/alveola`), исходящие к Collector
открыты `networkPolicy.dependencies` чарта.

## Проверка

`make test-observability` — учебный кластер k3d с тем же `install.sh`
(значения стенда — `test/observability/values`, S3 — RustFS) и
источником запросов `test/observability/emitter`: exemplar → трасса в
Tempo → журнал в Loki, tail sampling, вырезание ПДн, источники данных и
дашборды Grafana, сетевые политики; с R2.6.2 — US-802: доля ответов 5xx
выше порога 5 минут — оповещение `AL-GW-AVAIL` в Alertmanager и
уведомления его получателей.
