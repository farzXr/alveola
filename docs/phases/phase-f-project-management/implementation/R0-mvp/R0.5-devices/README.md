# R0.5 — Устройства (EPIC-3, R0-часть)

**Релиз:** [R0 — MVP / Walking Skeleton](../README.md)  
**Оглавление:** [../../README.md](../../README.md)

## Задачи этапа

Выполняются сверху вниз; столбец «Зависит от» перечисляет задачи, которые обязаны быть завершены раньше.

| ID | Задача | Результат | Зависит от | Трассировка |
|---|---|---|---|---|
| [R0.5.1](R0.5.1-device-batch-import.md) | Загрузка партии тестовых устройств: серийный номер и код привязки, хранимый только в виде имитовставки с ключом | Код невосстановим из базы | — | FR-14b |
| [R0.5.2](R0.5.2-device-binding.md) | Привязка устройства по серийному номеру и коду; проверка лимита тарифа в момент привязки; неверный код неотличим от несуществующего устройства | US-302 принят | [R0.5.1](R0.5.1-device-batch-import.md), [R0.4.4](../R0.4-access-tenants/R0.4.4-trial-period.md) | US-302, FR-14, FR-15 |
| [R0.5.3](R0.5.3-binding-rate-limit.md) | Ограничение попыток привязки по устройству, пользователю и организации; счётчик сохраняется при отказе операции | US-305 принят | [R0.5.2](R0.5.2-device-binding.md) | US-305, FR-14a, FR-14b |
| [R0.5.4](R0.5.4-device-unbind.md) | Отвязка с выдачей нового кода привязки (на R0 — без отзыва сертификата: его ещё нет) | US-306 принят | [R0.5.2](R0.5.2-device-binding.md) | US-306, FR-14b |
| [R0.5.5](R0.5.5-presence-heartbeat.md) | Device Runtime: индекс присутствия по признаку живости, порог 85 с, обход каждые 5 с; статус online/offline | US-310 принят; обнаружение ≤ 90 с | [R0.3.10](../R0.3-walking-skeleton/R0.3.10-test-device-token.md) | US-310, FR-18a, FR-16, NFR-PERF-3 |

## Контрольная точка и примечания

**КТ-R0.5:** устройство проходит полный жизненный цикл тестового контура
в процессе `serve`: партия заносится в реестр непривязанной, с кодами
привязки, хранимыми только имитовставкой (R0.5.1); администратор
организации привязывает устройство по серийному номеру и коду с
корпуса в пределах тарифа (US-302), перебор кода ограничен по
устройству, пользователю, организации и адресу (US-305); отвязка выдаёт
новый код (US-306); состояние связи online/offline определяется по
признаку живости, потеря связи обнаруживается не позднее 90 с при любом
интервале показаний (US-310, NFR-PERF-3). Служебные доступы И-1
(привязка), И-2 (отвязка), И-8 (засев индекса присутствия) — в наборе
изоляции, четвёртая мутация действует для И-1 и И-8.

### Как убедиться, что КТ-R0.5 достигнута: автоматически

Предусловия: выполнены R0.5.1–R0.5.5, Docker запущен. Из корня
репозитория:

| История / результат | Тест | Пакет |
|---|---|---|
| R0.5.1 код невосстановим из базы | `TestImport_StoresOnlyKeyedMAC`, `TestRun_DeviceImport` | `./internal/device/identity/app/`, `./cmd/alveola/` |
| US-302 привязка по коду | `TestServe_US302_BindDevice`, `TestUS302_BindDevice`, `TestBind_TC_FR14_01_RejectionsIndistinguishable`, `TestBind_TC_FR15_01_DeviceLimit` | `./cmd/alveola/`, `./internal/device/identity/app/` |
| US-305 ограничение попыток | `TestServe_US305_BindingAttemptsAndResetLimit`, `TestBind_TC_FR14a_*` | `./cmd/alveola/`, `./internal/device/identity/app/` |
| US-306 отвязка с новым кодом | `TestServe_US306_UnbindDevice`, `TestUS306_UnbindIssuesNewCode` | `./cmd/alveola/`, `./internal/device/identity/app/` |
| US-310, NFR-PERF-3 | `TestUS310_HeartbeatKeepsOnlineDespiteTelemetryInterval`, `TestNFR_PERF3_01_DetectionWithin90s`, `TestNFR_PERF3_02_SeedAfterStoreLoss`, `TestServe_US310_DeviceStatusOnline` | `./internal/device/runtime/app/liveness/`, `./cmd/alveola/` |
| И-1, И-2, И-8 | `TestStep9_ServiceAccessRegistry` | `./test/isolation/` |

```sh
go test -race -count=1 -p 6 -tags=integration \
  -run 'TestServe_US(302|305|306|310)|TestRun_DeviceImport' ./cmd/alveola/
go test -race -count=1 -tags=integration \
  -run 'TestImport_|TestUS30[26]|TestBind_|TestUnbind_|TestResetClaimCode' ./internal/device/identity/app/
go test -race -count=1 -tags=integration ./internal/device/runtime/... ./internal/platform/ratelimit/
make test-isolation mutate-isolation   # И-1, И-2, И-8; мутации binder-predicate и liveness-seeder-predicate
make test-contract                     # 25 операций, в том числе bindDevice, listDevices, getDevice, unbindDevice, getDeviceStatus, getDevicesStatus
```

Ожидается `ok` у каждого пакета и «все мутации убиты». Тесты с
testcontainers при перегруженном Docker иногда падают на старте
контейнера («context deadline exceeded») — повторить пакет отдельно.

### Сквозной сценарий вручную (локальное окружение)

Окружение и приложение — как в КТ-R0.4 (`cp .env.example .env`,
`make up && make migrate`, `make run`); в `.env` есть
`ALVEOLA_CRYPTO__HMAC_KEY` (R0.5.1). Переменные `api`, `A`, `ORG` —
владелец организации пробного тарифа из сценария КТ-R0.4 (шаги 1–2).
Подкомандам нужны переменные окружения: `set -a; . ./.env; set +a`.

1. **R0.5.1 — партия.**

   ```sh
   printf 'serial_number\nKT-R05-1\nKT-R05-2\n' > batch.csv
   go run ./cmd/alveola device import --file batch.csv --out codes.csv
   cat codes.csv           # serial_number,device_id,claim_code — код в виде ABCDE-FGHJK
   docker compose -f deploy/compose/docker-compose.yml exec postgres psql -U postgres -d alveola \
     -c "SELECT d.serial_number, d.status, encode(c.claim_code_hmac,'hex') FROM devices.devices d JOIN devices.device_claims c USING (device_id)"
   # PROVISIONED, в базе — 64 шестнадцатеричных символа имитовставки, кода нет
   ```

2. **US-302 — привязка.** `C1` и `C2` — коды из `codes.csv`.

   ```sh
   api -X POST $A/organizations/$ORG/devices -d '{"serialNumber":"KT-R05-1","claimCode":"'$C2'"}' | jq .type   # not-found
   api -X POST $A/organizations/$ORG/devices -d '{"serialNumber":"KT-NONE","claimCode":"'$C1'"}' | jq .type    # тот же not-found
   api -X POST $A/organizations/$ORG/devices -d '{"serialNumber":"KT-R05-1","claimCode":"'$C1'","room":"Кабинет 1"}' | jq
   # 201: status bound, bindingGeneration 1, siteId null
   DEV=$(api $A/organizations/$ORG/devices | jq -r '.items[0].deviceId')
   ```

3. **US-305 — перебор.** Пять неверных кодов для `KT-R05-2`, затем
   верный `C2`: все шесть ответов — `not-found`; через 15 минут верный
   код привязывает (либо поддержка снимает блокировку:
   `go run ./cmd/alveola device reset-claim-code --id <device_id KT-R05-2>`
   — новый код в выводе). Восстановление доступа: одиннадцатый
   `curl -X POST $A/auth/password-reset …` за 15 минут с одного адреса —
   429 с `Retry-After`.

4. **US-310 — состояние связи.**

   ```sh
   go run ./cmd/alveola device token --id $DEV > token.txt
   go run ./test/devicesim --token-file token.txt --interval 300s &
   api $A/organizations/$ORG/devices/$DEV/status | jq    # online, reason reconnect
   kill %1; sleep 95
   api $A/organizations/$ORG/devices/$DEV/status | jq    # offline, reason heartbeatTimeout
   api $A/organizations/$ORG/devices/status | jq          # пакетно по всем устройствам
   ```

5. **US-306 — отвязка.**

   ```sh
   api -X DELETE $A/organizations/$ORG/devices/$DEV | jq   # 200: claimCode (новый), device.status unbound
   api -X POST $A/organizations/$ORG/devices -d '{"serialNumber":"KT-R05-1","claimCode":"'$C1'"}' | jq .type   # not-found: прежний код погашен
   ```

   Новым кодом из ответа устройство привязывается снова
   (`bindingGeneration` 3).

### Примечания для следующих этапов

- **Порт `deviceport.DeviceRegistry`:** `ResolveDevice`, `CountDevices`,
  `BindDevice` (`RequestedBy`, `ClientAddress` — измерения ограничения
  попыток), `UnbindDevice` (`NewClaimCode`), `GetDevice`, `ListDevices`;
  `deviceapp.Service.Locator()` — `authz.ResourceLocator` устройств
  (подключён в `newAuthorizer`). Порт `runtimeport.DeviceRuntime`:
  `GetDeviceStatus`, `BatchGetDeviceStatus` (состояния `ONLINE`,
  `OFFLINE`, `UNKNOWN`; ответ отфильтрован по организации).
  `binding.Manager.ResetClaimCode` — операция поддержки без метода
  порта (подкоманда; консоль — R1.4).
- **События:** `device.binding.changed.v1` — BOUND (привязка по коду и
  регистрация), UNBOUND (отвязка: `previous_tenant_id`,
  `previous_site_id`, `certificate_revoked=false`), ключ `device_id`;
  потребители — `monitoring.bindings`, `runtime.bindings`.
  `device.status.changed.v1` (`runtime.outbox`, ключ
  `tenant_id:device_id`; тип `runtimeport.DeviceStatusChanged`): ONLINE
  с `RECONNECT`, OFFLINE с `HEARTBEAT_TIMEOUT` и `DEVICE_UNBOUND`.
- **R0.6 (телеметрия):** кэш `ResolveDevice` в Redis (R0.6.3) обязан
  отвергать запись с `binding_generation` не больше текущей (06, раздел
  3.6) и сбрасываться по `device.binding.changed` (UNBOUND увеличивает
  номер привязки); статус организации — `tenant_status` строки
  устройства (И-4): организация в `PENDING_PAYMENT` показания отдаёт, а
  новых устройств не привязывает. R0.6.7: `connectivity` в текущих
  показаниях и карточке устройства — из `runtimeport.DeviceRuntime`
  (`BatchGetDeviceStatus`), `unknown` — «нет сведений», не «не в сети».
- **R0.7.7 (тревога о потере связи, US-505):** потребитель
  `device.status.changed` в Monitoring & Rules: тревога — только на
  `HEARTBEAT_TIMEOUT` (OFFLINE), закрытие — `RECONNECT` (ONLINE) и
  `DEVICE_UNBOUND`; повтор события возможен (засев после утраты
  хранилища, повтор публикации после отказа базы) — обработка
  идемпотентна; `last_seen_at` устройства, засеянного без признака, —
  момент обнаружения. Порядок событий устройства держит ключ
  партиционирования. R0.7.1 удаляет засев жёстко заданного правила по
  BOUND — правило прежней организации после UNBOUND сейчас остаётся
  (не срабатывает).
- **R0.9.5 (экраны привязки и отвязки):** форма — серийный номер и код
  (регистр, пробелы и дефис не важны; формат — 10 символов Crockford
  base32, иначе 422 с `errors[].pointer` `/claim_code`); 404 `not-found`
  — один текст на «нет устройства / неверный код / заблокировано»,
  экран не различает их; 429 `quota-exceeded` — показывать
  `problem.quota`; 409 — `detail` (организация не принимает устройств);
  отвязка — ответ 200 с `claimCode`, показать один раз с предложением
  сохранить; список и карточка — `listDevices`, `getDevice`, состояние —
  `getDevicesStatus` одним запросом (`unknown` — «ожидание первых
  данных»). QR на корпусе содержит код (R0.5.1, раздел 3, шаг 8).
- **Ограничение частоты:** `platform/ratelimit.Limiter.Take(ctx,
  keys...)` / `Reset`; ответ 429 — `apperr.Limited(apperr.RateLimit{…})`
  (заголовки пишет `problem.Mapper`). Предел вызовов API организацией по
  тарифу (10a/08) не реализован.
- **R0.10.6:** реестр `tenant-isolation.md` (И-1 — две политики, вставка
  устройств партии; И-2 — вызов функции для отвязки Admin, расширенная
  сигнатура `devices.unbind`, политики владельца схемы); 06, раздел 4.2,
  и 10f/README (коды привязки — у Device Identity); 10-test-strategy
  TC-FR15-01 (409 → 429); пределы FR-14a против 10f/07 (5/10/20/60);
  неиспользуемый `claim-locked` каталога Problem; поле `client_address`
  `BindDeviceRequest`; OpenAPI 1.3.8–1.3.10 (409 `bindDevice`, удалён 423,
  `DeviceUnbindResult`); схема `runtime` в 00-conventions/06, раздел 4.2.
