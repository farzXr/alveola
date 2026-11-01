# R0.7 — Правила и тревоги (EPIC-5)

**Релиз:** [R0 — MVP / Walking Skeleton](../README.md)  
**Оглавление:** [../../README.md](../../README.md)

## Задачи этапа

Выполняются сверху вниз; столбец «Зависит от» перечисляет задачи, которые обязаны быть завершены раньше.

| ID | Задача | Результат | Зависит от | Трассировка |
|---|---|---|---|---|
| [R0.7.1](R0.7.1-rules-crud-quota.md) | CRUD пороговых правил на устройство; квота числа правил — лимит от Tenant, проверка в M&R под advisory-lock по `device_id` | US-501 принят | [R0.4.4](../R0.4-access-tenants/R0.4.4-trial-period.md) | US-501, FR-21, FR-52, Р-11 |
| [R0.7.2](R0.7.2-alert-id-validated-eval.md) | Присвоение `alert_id` только в M&R; оценка только валидированных показаний | US-508 и US-502 приняты | [R0.7.1](R0.7.1-rules-crud-quota.md), [R0.6.3](../R0.6-telemetry/R0.6.3-ingestion-full.md) | US-508, US-502, FR-22c, FR-22, NFR-PERF-1 |
| [R0.7.3](R0.7.3-alert-lifecycle.md) | Жизненный цикл `FIRING → ACKNOWLEDGED → RESOLVED`, минимальная длительность нарушения, одна тревога на продолжающуюся проблему | US-503 принят | [R0.7.2](R0.7.2-alert-id-validated-eval.md) | US-503, FR-21a, FR-22a |
| [R0.7.4](R0.7.4-repeat-reminders.md) | Напоминания по неподтверждённой тревоге (`repeat_interval`, `repeat_index`) в M&R | Напоминания идут не чаще интервала | [R0.7.3](R0.7.3-alert-lifecycle.md), [R0.2.11](../R0.2-platform/R0.2.11-jobs-river.md) | Р-3, FR-22a |
| [R0.7.5](R0.7.5-acknowledge.md) | Подтверждение тревоги; отмена запланированных напоминаний | US-602 принят (вместе с R0.8.4) | [R0.7.4](R0.7.4-repeat-reminders.md) | US-602, FR-29 |
| [R0.7.6](R0.7.6-hysteresis-autoresolve.md) | Гистерезис и автоматическое закрытие после `for_duration` | US-504 принят | [R0.7.3](R0.7.3-alert-lifecycle.md) | US-504, FR-22b (Should) |
| [R0.7.7](R0.7.7-offline-alert.md) | Тревога о потере связи с собственным `alert_id` по событию Device Runtime | US-505 принят | [R0.7.3](R0.7.3-alert-lifecycle.md), [R0.5.5](../R0.5-devices/R0.5.5-presence-heartbeat.md) | US-505, FR-23 (Should) |

## Контрольная точка и примечания

**КТ-R0.7:** пороговые правила на устройство создаются, читаются,
изменяются по версии и удаляются через клиентский API, предел правил на
устройство — из тарифа, занятое считает Monitoring & Rules под
консультативной блокировкой (US-501, FR-24, Р-11); тревога порождается
только по проверенному показанию, её идентификатор присваивает только
M&R, и он один и тот же в событии, API и журнале доставки (US-502,
US-508); на продолжающуюся проблему — одна тревога с выдержкой и
подавлением повтора (US-503), напоминания по неподтверждённой тревоге —
не чаще периода правила (Р-3), подтверждение прекращает их (US-602, FR-29
— со стороны M&R), тревога закрывается сама после устойчивого возврата за
гистерезис без «дребезга» (US-504), потеря связи — тревога того же вида
с собственным `alert_id`, закрывается возвратом и отвязкой (US-505).

### Как убедиться, что КТ-R0.7 достигнута: автоматически

Предусловия: выполнены R0.7.1–R0.7.7, Docker запущен. Из корня
репозитория:

| История / результат | Тест | Пакет |
|---|---|---|
| US-501, FR-21, FR-52 | `TestServe_US501_ThresholdRule`, `TestCreateRule_*`, `TestUpdateRule`, `TestDeleteRule*`, `TestListRules` | `./cmd/alveola/`, `./internal/monitoring/app/rules/`, `./internal/gateway/adapter/httpin/` |
| FR-24, Р-11, TC-FR24-03 | `TestCreateRule_QuotaPerDevice`, `TestCreateRule_TC_FR24_03_ConcurrentLastSlot`, `TestCreateRule_LimitsUnavailable` | `./internal/monitoring/app/rules/` |
| US-502, US-508, TC-FR22c-01 | `TestServe_US502_US508_AlertFromValidatedReading`, `TestMonitoring_Float32ReadingMatchesDecimalThreshold`, `TestFromFloat32` | `./cmd/alveola/`, `./internal/monitoring/...` |
| US-503, FR-21a, FR-22a, TC-FR22a-01 | `TestMonitoring_US503_OneAlertForSustainedBreach`, `TestMonitoring_ForDurationResetsOnNormalReading`, `TestRepeat_US503_RemindersNotMoreOftenThanInterval` | `./internal/monitoring/adapter/bus/`, `./internal/monitoring/adapter/jobs/` |
| US-602, FR-29, TC-FR29-01, TC-FR29-02 | `TestServe_US602_AcknowledgeAlert`, `TestAcknowledge_US602_*`, `TestAcknowledge_TC_FR29_02_*` | `./cmd/alveola/`, `./internal/monitoring/adapter/jobs/` |
| US-504, FR-22b, TC-FR22a-02, TC-FR22a-03, TC-FR22b-01 | `TestMonitoring_US504_HysteresisAndAutoResolve`, `TestMonitoring_TC_FR22b_01_*` | `./internal/monitoring/adapter/bus/` |
| US-505, FR-23 | `TestMonitoring_US505_OfflineAlertLifecycle`, `TestMonitoring_DeviceUnboundClosesAllDeviceAlerts`, `TestServe_DeviceUnbindClosesAlerts` | `./internal/monitoring/adapter/bus/`, `./cmd/alveola/` |
| Шаг 2 набора изоляции | `TestStep2_ForeignRulesAreIndistinguishable`, `TestStep2_ForeignAlertsAreIndistinguishable` | `./test/isolation/` |

```sh
go test -race -count=1 ./internal/monitoring/... ./internal/gateway/adapter/httpin/
go test -race -count=1 -tags=integration ./internal/monitoring/... ./internal/tenant/app/
go test -race -count=1 -p 6 -tags=integration \
  -run 'TestServe_(US501|US502|US602|DeviceUnbind|TelemetryToClickHouseAndAlert|DeviceSimulator)' ./cmd/alveola/
make test-isolation          # шаг 2: чужие правило и тревога — 404, как несуществующие
make test-contract           # правила, тревоги, подтверждение — по контракту
```

Ожидается `ok` у каждого пакета. Тесты с testcontainers при
перегруженном Docker иногда падают на старте контейнера («context
deadline exceeded») — повторить пакет отдельно.

### Сквозной сценарий вручную (локальное окружение)

Окружение и приложение — как в КТ-R0.5 (`cp .env.example .env`,
`make up && make migrate`, `make run`); привязанное устройство `$DEV` с
токеном `token.txt` — шаги 2 и 4 КТ-R0.5; функция `api`, переменные `A`,
`ORG` — владелец организации из КТ-R0.4. Новых миграций этап не вводит
(схема `rules` и её очередь river — R0.3.5); письма — в Mailpit
(`http://localhost:8025`). `idem` — новый ключ на каждый изменяющий
запрос:

```sh
idem() { uuidgen; }
```

1. **US-501 — правило.**

   ```sh
   RULE=$(api -X POST "$A/organizations/$ORG/rules" -H "Idempotency-Key: $(idem)" \
     -d "{\"scope\":\"device\",\"deviceId\":\"$DEV\",\"metric\":\"co2Ppm\",\"operator\":\"gt\",\"value\":1000,
          \"hysteresisValue\":950,\"forDurationSec\":60,\"repeatIntervalSec\":300}" | jq -r .id)
   ETAG=$(api -i "$A/organizations/$ORG/rules/$RULE" | awk -F': ' 'tolower($1)=="etag"{print $2}' | tr -d '\r')
   api -X PATCH "$A/organizations/$ORG/rules/$RULE" -H "If-Match: $ETAG" -H "Idempotency-Key: $(idem)" -d '{"severity":"critical"}'
   api -X PATCH "$A/organizations/$ORG/rules/$RULE" -H "If-Match: $ETAG" -H "Idempotency-Key: $(idem)" -d '{"value":900}'
   # 412 precondition-failed: версия устарела
   for m in temperatureC humidityPct aqi; do
     api -X POST "$A/organizations/$ORG/rules" -H "Idempotency-Key: $(idem)" \
       -d "{\"scope\":\"device\",\"deviceId\":\"$DEV\",\"metric\":\"$m\",\"operator\":\"gt\",\"value\":100}" | jq -c '{status, quota}'
   done
   # третье — 429 quota-exceeded {resource: rules, current: 3, limit: 3} (пробный тариф)
   api "$A/organizations/$ORG/usage" | jq '{rulesPerDeviceLimit, maxRulesOnSingleDevice, totalRuleCount}'
   ```

2. **US-502, US-503, US-508 — тревога, одна на проблему.**

   ```sh
   go run ./test/devicesim --token-file token.txt --interval 30s --scenario exceed &
   sleep 75
   api "$A/organizations/$ORG/alerts?state=firing" | jq '.items[] | {id, kind, metric, value, threshold, repeatIndex}'
   # одна тревога после 60 с выше порога; id — тот же, что в письме Mailpit и в журнале доставки:
   docker compose -f deploy/compose/docker-compose.yml exec postgres psql -U postgres -d alveola \
     -c "SELECT alert_id, repeat_index, status FROM notifications.notification_deliveries ORDER BY sent_at DESC NULLS LAST LIMIT 3"
   ```

3. **Р-3 — напоминание.** Через 5 минут после срабатывания — письмо
   «Напоминание (1)»; задание следующего — в очереди:

   ```sh
   docker compose -f deploy/compose/docker-compose.yml exec postgres psql -U postgres -d alveola \
     -c "SELECT state, scheduled_at, args FROM rules.river_job WHERE kind = 'monitoring_alert_repeat' ORDER BY id"
   ```

4. **US-602 — подтверждение.**

   ```sh
   ALERT=$(api "$A/organizations/$ORG/alerts?state=firing" | jq -r '.items[0].id')
   api -X POST "$A/organizations/$ORG/alerts/$ALERT/ack" -H "Idempotency-Key: $(idem)" | jq '{state, acknowledgedByUserId}'
   # задание напоминания — cancelled; писем «Напоминание» больше нет
   ```

5. **US-504 — автоматическое закрытие.** Перезапустить симулятор со
   сценарием нормы (`--scenario normal`): через 60 с ниже 950 ppm
   тревога — `resolved`, `recoveryConfirmed`:

   ```sh
   api "$A/organizations/$ORG/alerts/$ALERT" | jq '{state, resolution, resolvedAt}'
   ```

6. **US-505 — потеря связи.** Остановить симулятор (`kill %1`): через
   ≤ 90 с — тревога `deviceOffline` (подтверждается так же, как в шаге
   4); запустить симулятор снова — она `resolved`, `deviceOnline`:

   ```sh
   api "$A/organizations/$ORG/alerts?deviceId=$DEV" | jq '.items[] | {kind, state, resolution}'
   ```

7. **Удаление правила и отвязка.** `api -X DELETE
   "$A/organizations/$ORG/rules/$RULE" -H "Idempotency-Key: $(idem)"` —
   открытая тревога правила закрывается `ruleDeleted`; отвязка устройства
   (`api -X DELETE $A/organizations/$ORG/devices/$DEV …`) закрывает все
   его открытые тревоги `deviceUnbound`.

### Примечания для следующих этапов

- **Порт `monitoringport.MonitoringRules`:** `CreateRule`, `UpdateRule`
  (`UpdateMask` — имена полей .proto, `IfMatch` — версия `ETag`),
  `GetRule`, `ListRules`, `DeleteRule`, `CountRules`, `GetAlert`,
  `ListAlerts` (`Range`, `SiteFilter`, `Kinds`, `States`; новые первыми),
  `AcknowledgeAlert`. Реализация — фасад `monitoring/app.Service`.
  `ResolveAlert` (ручное закрытие, US-506) и правила площадки — R1.
- **События `alerts.events.v1`** (ключ — `alert_id`): `alveola.alert.v1.AlertTriggered`
  (`port.AlertTriggeredEvent`; `repeat_index` 0 — срабатывание, > 0 —
  напоминание; у `DEVICE_OFFLINE` нет `rule_id`, `metric`, `value`,
  `threshold`) и `alveola.alert.v1.AlertStateChanged`
  (`port.AlertStateChangedEvent`: `state` ACKNOWLEDGED|RESOLVED,
  `resolution` у RESOLVED — RECOVERY_CONFIRMED|DEVICE_ONLINE|DEVICE_UNBOUND|RULE_DELETED,
  `actor_type` USER|SYSTEM, `actor_id` у USER). `seq` монотонен в
  пределах тревоги; `occurred_at` у напоминания — момент срабатывания.
- **R0.8 (Notifications):** потреблять оба варианта (`notification.alerts`);
  `SeqGuard` — отбрасывать событие тревоги с `seq` не больше
  обработанного (переигранное `AlertTriggered` после
  `AlertStateChanged`); по `ACKNOWLEDGED` и `RESOLVED` — отмена
  незавершённых доставок этой тревоги (решение о повторах принимает M&R:
  напоминания отменены в транзакции подтверждения, и задание напоминания
  по подтверждённой тревоге не публикует); идемпотентность доставки —
  `(alert_id, repeat_index)`; письмо о закрытии — по `RESOLVED`, если
  шаблон появится в контракте.
- **R0.9.5 (экраны правил и тревог):** правило — `createRule` (вариант
  `scope: device`; площадки до R1.3 — 404), `updateRule` только с
  `If-Match` из `ETag` карточки (`getRule`) или предыдущего изменения, на
  412 — перечитать и показать изменения; в PATCH `null` у
  `hysteresisValue`/`forDurationSec`/`repeatIntervalSec` — «по
  умолчанию», отсутствие поля — «не менять»; ненулевой период — не меньше
  300 с (422 с указателем `/repeatIntervalSec`); 429 `quota-exceeded`
  показывать по `problem.quota` (`resource: rules`, на устройство).
  Журнал — `listAlerts` (новые первыми; `from`/`to` — `[from, to)`;
  `state` — массив), карточка — `getAlert`, кнопка «Подтвердить» —
  `acknowledgeAlert` (повтор — 200; 409 — «тревога уже закрыта»; 403 —
  скрыть кнопку для наблюдателя); `kind: deviceOffline` — без метрики и
  значения; тревогу отвязанного устройства карточкой не открыть (404) —
  она остаётся в журнале.
- **R1.3 (площадки):** `effectiveSiteId` правила устройства — текущая
  площадка устройства; отбор `siteIds` правил устройства; правила
  площадки в квоте устройства (эффективный набор, FR-24); проверка
  квоты при закреплении устройства за площадкой; площадка открытых
  тревог при переносе (10c/09, `siteFreshnessRule`).
- **R1.6.1, R1.6.2:** `ResolveAlert` (MANUAL, сброс состояния оценки,
  актор) и закрытие тревоги о потере связи по `CERTIFICATE_REVOKED` и
  `TENANT_SUSPENDED` (FR-22e, US-507).
- **R0.10.6 (синхронизация документации):** OpenAPI 1.3.12;
  `monitoring_rules.proto` — `CountRules`, `ThresholdRule.etag`,
  `UpdateRuleRequest.if_match`; `CreateRuleRequest` без признака
  присутствия у полей 6–8 (порт — указатели); комментарий proto «квота —
  409» против 429 соглашений; нижняя граница периода 300 с (10c/11) —
  только в описании OpenAPI; критичность по умолчанию WARNING и
  критичность тревоги о потере связи не заданы контрактом; период
  напоминания тревоги о потере связи — «настройка организации», которой
  нет (действует 60 мин); `TC-FR22-02` (DLQ для непривязанного
  устройства) против R0.6.1; журнал тревог — новые первыми (порядок
  контрактом не задан); `ThresholdRule.effectiveSiteId` до R1.3 — null.
