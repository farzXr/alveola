# R0.3 — Сквозной скелет

**Релиз:** [R0 — MVP / Walking Skeleton](../README.md)  
**Оглавление:** [../../README.md](../../README.md)

Тончайшая сквозная реализация: по одному сценарию на каждый контекст
пути, без полноты историй. Цель — проверить все межмодульные порты и
контракты событий, пока их правка дешева.

## Задачи этапа

Выполняются сверху вниз; столбец «Зависит от» перечисляет задачи, которые обязаны быть завершены раньше.

| ID | Задача | Результат | Зависит от | Трассировка |
|---|---|---|---|---|
| [R0.3.1](R0.3.1-tenant-minimal.md) | Tenant: создание организации служебной командой (без регистрации), чтение `GetPlanLimits` | Организация существует в схеме `tenants` под RLS | — | — |
| [R0.3.2](R0.3.2-device-registry-minimal.md) | Device Identity: запись устройства, разрешение `device_id → tenant_id` | Порт разрешения вызывается из Ingestion | [R0.3.1](R0.3.1-tenant-minimal.md) | — |
| [R0.3.3](R0.3.3-emqx-token-auth.md) | EMQX: аутентификация устройства по токену в тестовом контуре, ACL на собственные топики, ограничение частоты публикации на устройство | Чужой топик отклоняется брокером | [R0.3.2](R0.3.2-device-registry-minimal.md) | NFR-SEC-6 |
| [R0.3.4](R0.3.4-ingestion-minimal.md) | Telemetry Ingestion: подписчик MQTT внутри процесса → проверка принадлежности → расчёт AQI → запись показания в ClickHouse → событие в шину | Показание видно в ClickHouse | [R0.3.3](R0.3.3-emqx-token-auth.md) | FR-18, FR-20, Р-4 |
| [R0.3.5](R0.3.5-monitoring-minimal.md) | Monitoring: одно жёстко заданное правило, порождение тревоги и события `AlertTriggered` через outbox | Тревога создаётся по показанию выше порога | [R0.3.4](R0.3.4-ingestion-minimal.md) | FR-22 |
| [R0.3.6](R0.3.6-notification-minimal.md) | Notifications: отправка письма по `AlertTriggered` на адрес из конфигурации | Письмо приходит в SMTP-заглушку | [R0.3.5](R0.3.5-monitoring-minimal.md) | FR-26 |
| [R0.3.7](R0.3.7-gateway-latest-readings.md) | Gateway: один эндпоинт текущих показаний из сгенерированного `ServerInterface` | Ответ соответствует OpenAPI (Schemathesis) | [R0.3.4](R0.3.4-ingestion-minimal.md) | FR-25a |
| [R0.3.8](R0.3.8-e2e-latency-histogram.md) | Сквозная гистограмма задержки от `received_at` до фиксации тревоги | Метрика публикуется; P95 виден | [R0.3.5](R0.3.5-monitoring-minimal.md) | NFR-PERF-1 (измерение) |
| [R0.3.9](R0.3.9-staging-deploy.md) | Развёртывание скелета в `staging`: Helm-чарт монолита, 2 реплики, миграции задачей до выката | Скелет работает в `staging` | [R0.3.6](R0.3.6-notification-minimal.md), [R0.0.4](../R0.0-decisions/R0.0.4-choose-pilot-hosting.md) | `11-cicd`, раздел 3.1 |
| [R0.3.10](R0.3.10-test-device-token.md) | **Поток П:** тестовое устройство публикует показания и признак живости по токену | Показания реального устройства проходят весь путь | [R0.3.9](R0.3.9-staging-deploy.md) | FR-18, FR-18a |

## Контрольная точка и примечания

**КТ-R0.3 (главная контрольная точка R0):** сквозной путь работает в
`staging`. Все найденные здесь правки `.proto`, OpenAPI и схем событий
вносятся сейчас — дальше контракты gRPC и событий меняются только по
правилам совместимости. Публичный REST-контракт до R2 остаётся
черновиком (`x-status: draft`, `05-api-contracts-overview.md`, раздел
2.3) и может меняться несовместимо вместе с веб-клиентом из той же
спецификации; каждая такая правка фиксируется в листе регистрации
`alveola-api.yaml`.

### Как убедиться, что КТ-R0.3 достигнута

Предусловия: выполнены R0.3.1–R0.3.10; администратор выполнил
`deploy/staging/install.sh` (R0.3.9); последний коммит `main` прошёл
конвейер, задание «Выкат в staging» зелёное. Команды — с kubeconfig
`staging` (`export KUBECONFIG=~/.kube/alveola-staging.yaml`), из корня
репозитория.

1. **Конвейер и выкат.** В GitHub Actions у последнего коммита `main`
   зелёные «CI passed» (включая шаг 4 со Schemathesis — R0.3.7),
   «Публикация образа» и «Выкат в staging». В кластере — образ этого
   коммита и две готовые реплики на разных узлах:

   ```sh
   kubectl -n alveola get deploy alveola -o jsonpath='{.spec.template.spec.containers[0].image}{"\n"}'
   kubectl -n alveola get pods -l app.kubernetes.io/component=server -o wide   # 2/2 Running, разные NODE
   helm -n alveola history alveola | tail -1                                   # deployed
   ```

2. **Миграции выполнены задачей до выката** (R0.3.9): в PostgreSQL —
   последняя миграция этапа, в ClickHouse — таблица показаний.

   ```sh
   kubectl -n alveola exec alveola-pg-1 -c postgres -- psql -U postgres -d alveola -Atc \
     "SELECT max(version_id) FROM goose_db_version"                            # 30601
   kubectl -n alveola exec chi-alveola-alveola-0-0-0 -- clickhouse-client -q "EXISTS TABLE telemetry.readings"   # 1
   ```

3. **Организация, устройство, токен** — служебными подкомандами
   (R0.3.1–R0.3.3) внутри пода приложения:

   ```sh
   kubectl -n alveola exec deploy/alveola -- /alveola tenant create --name "КТ-R0.3" | tee tenant.out
   TENANT=$(awk '/^tenant_id/{print $2}' tenant.out)
   kubectl -n alveola exec deploy/alveola -- /alveola device register --tenant "$TENANT" --serial KT-R03-1 | tee device.out
   DEVICE=$(awk '/^device_id/{print $2}' device.out)
   kubectl -n alveola exec deploy/alveola -- /alveola device token --id "$DEVICE" > token.out
   ```

4. **Устройство публикует показания и признак живости** (R0.3.10) —
   симулятором с превышением порога (из сети, разрешённой
   `STAGING_DEVICE_CIDRS`; адрес — `EXTERNAL-IP` сервиса `emqx-devices`):

   ```sh
   MQTT=$(kubectl -n alveola get svc emqx-devices -o jsonpath='{.status.loadBalancer.ingress[0].ip}')
   go run ./test/devicesim -broker "mqtt://$MQTT:1883" -token-file token.out -scenario exceed -count 3 -interval 10s
   # … msg=остановка telemetry=3 heartbeats=1 (или больше)
   ```

   Либо физическое устройство с прошивкой `firmware/alveola-device`
   (R0.3.10, раздел 6) — выдох на датчик даёт CO₂ выше 1000 ppm.

5. **Показание в ClickHouse** (R0.3.4):

   ```sh
   kubectl -n alveola exec chi-alveola-alveola-0-0-0 -- clickhouse-client -q \
     "SELECT count(), max(co2_ppm), max(aqi) FROM telemetry.readings WHERE device_id = toUUID('$DEVICE') FORMAT TSV"
   # 3	14xx	1xx
   ```

6. **Тревога и `AlertTriggered`** (R0.3.5) и **запись журнала доставки**
   (R0.3.6):

   ```sh
   kubectl -n alveola exec alveola-pg-1 -c postgres -- psql -U postgres -d alveola -Atc \
     "SELECT a.state, d.status, d.address_masked FROM rules.alerts a
      JOIN notifications.notification_deliveries d USING (alert_id) WHERE a.device_id = '$DEVICE'"
   # FIRING|SENT|a***@staging.alveola.ru
   ```

7. **Письмо пришло в SMTP-заглушку** (R0.3.6):

   ```sh
   kubectl -n alveola port-forward svc/mailpit 8025 &
   curl -s http://localhost:8025/api/v1/messages | grep -o '"Subject":"[^"]*"' | head -1
   # "Subject":"[Alveola] Предупреждение: CO₂ 14xx ppm — порог 1000 ppm"
   ```

8. **Сквозная задержка измеряется** (R0.3.8): на служебном порту одной из
   реплик — наблюдение гистограммы; в Prometheus кластера — P95 запросом
   `histogram_quantile(0.95, sum by (le) (rate(alveola_pipeline_alert_latency_seconds_bucket[5m])))`
   (не больше 5 с, внутренняя цель — 4 с).

   ```sh
   for p in $(kubectl -n alveola get pod -l app.kubernetes.io/component=server -o name); do
     kubectl -n alveola port-forward "$p" 19090:9090 >/dev/null & PF=$!; sleep 2
     curl -s localhost:19090/metrics | grep '^alveola_pipeline_alert_latency_seconds_count'; kill $PF
   done
   ```

9. **Клиентский API соответствует контракту** (R0.3.7): шаг 4 конвейера
   («Schemathesis против реализации») зелёный; без токена API отвечает
   401 (`kubectl -n alveola port-forward svc/alveola 18000:8000`, `curl -si
   localhost:18000/api/v1/organizations/$TENANT/telemetry/latest`).
   Запрос с токеном в `staging` — после области Keycloak `staging`
   (R0.4.1); до неё тот же запрос с токеном выполняет сквозной тест
   `TestServe_TelemetryToClickHouseAndAlert` (`make test-integration`).

КТ-R0.3 достигнута, когда шаги 1–9 дают указанный результат. Сбой
любого шага — дефект соответствующей задачи этапа, а не «особенность
`staging`».

### Что важно для следующих этапов

- **Порты.** `telemetry/aggregation/port.TelemetryAggregation.GetLatestReadings`
  (R0.3.7: организация из субъекта, фильтр устройств; признак
  устаревания, категория индекса, число тревог, фильтр площадок —
  R0.6.7); у модуля Notifications входящих портов пока нет — потребитель
  `notification.alerts` и `delivery.Service.DispatchAlert` (R0.3.6).
- **Gateway.** Новая операция — метод `httpin.Server`, затеняющий
  `httpin.Unimplemented` (порождается `make gen-api`), и блок операции в
  `test/contract/schemathesis.toml` (00-conventions, раздел 14).
  Организация — `tenantctx.Bind`; проверка права (`authz.Require`) —
  с источником ролей R0.4.x.
- **Временное.** `smtp.alert_recipient` (удаляет R0.8.3), токены
  устройств и слушатель 1883 без TLS (R1.1.4), `connectivity: unknown`
  (R0.5.5/R0.6.7), Keycloak `staging` (R0.4.1), синее-зелёное
  развёртывание (R0.10.5).
