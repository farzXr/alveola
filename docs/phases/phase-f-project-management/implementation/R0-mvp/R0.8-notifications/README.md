# R0.8 — Оповещения (EPIC-6, R0-часть)

**Релиз:** [R0 — MVP / Walking Skeleton](../README.md)  
**Оглавление:** [../../README.md](../../README.md)

## Задачи этапа

Выполняются сверху вниз; столбец «Зависит от» перечисляет задачи, которые обязаны быть завершены раньше.

| ID | Задача | Результат | Зависит от | Трассировка |
|---|---|---|---|---|
| [R0.8.1](R0.8.1-contact-channels-encryption.md) | Контактные каналы: шифрование адресов и токенов, отображение по маске, поиск дубликатов по имитовставке с секретным ключом. **Ключи шифрования — на организацию**, чтобы на R1 удаление ключа делало нечитаемыми резервные копии (FR-47a) без перешифрования | US-611 принят | — | US-611, FR-28c; задел для US-707 |
| [R0.8.2](R0.8.2-delivery-queue.md) | Таблица-очередь доставки через outbox: приоритет критических сортировкой, повторы с отсрочкой | Критическое письмо обгоняет очередь некритических (тест) | [R0.2.11](../R0.2-platform/R0.2.11-jobs-river.md) | `16-roadmap`, раздел 2.1 |
| [R0.8.3](R0.8.3-email-delivery.md) | Доставка по электронной почте в пределах целевой задержки | US-601 принят | [R0.8.1](R0.8.1-contact-channels-encryption.md), [R0.8.2](R0.8.2-delivery-queue.md) | US-601, FR-26 |
| [R0.8.4](R0.8.4-cancel-reminders-on-ack.md) | Отмена доставки напоминаний по подтверждённой тревоге | US-602 принят (вместе с R0.7.5) | [R0.8.3](R0.8.3-email-delivery.md), [R0.7.5](../R0.7-rules-alerts/R0.7.5-acknowledge.md) | US-602 |
| [R0.8.5](R0.8.5-delivery-log.md) | Журнал доставки: адресат, канал, время, результат, причина подавления | US-608 принят | [R0.8.3](R0.8.3-email-delivery.md) | US-608, FR-31 |
| [R0.8.6](R0.8.6-web-push.md) | Канал Web Push: только псевдонимный идентификатор подписки и шифрованная нагрузка; предупреждение организации о трансграничной передаче при включении | US-903 (серверная часть) принят | [R0.8.3](R0.8.3-email-delivery.md) | US-903, FR-27a, NFR-COMPL-2, NFR-COMPL-3 |

## Контрольная точка и примечания

**КТ-R0.8:** контактные каналы хранятся тремя производными адреса —
шифротекстом ключом организации (конвертное шифрование: мастер-ключ →
ключ организации → поле), имитовставкой с секретным ключом и маской; у
каждого участника есть гарантированный канал — адрес учётной записи
(US-611, FR-28c); оповещения ставятся в таблицу-очередь river в одной
транзакции с записью журнала, критические обгоняют скопление
некритических, повторы — лестницей 1 → 5 → 15 с (16-roadmap, раздел
2.1); письмо о тревоге уходит каждому активному участнику организации,
сквозная задержка «приём показания → приём релеем» измеряется
(`alveola_pipeline_notification_latency_seconds`, правило `AL-NOTIF-E2E`;
US-601, FR-26, NFR-PERF-2); подтверждение и закрытие тревоги отменяют
незавершённые доставки, переигранное старое событие отбрасывается
(SeqGuard; US-602 вместе с R0.7.5); журнал доставки показывает адресата,
канал, время, результат и причину подавления (US-608, FR-31); Web Push —
дополнительный канал с минимальной шифрованной нагрузкой и
предупреждением о трансграничной передаче до подписки (US-903 серверная
часть, NFR-COMPL-2, NFR-COMPL-3).

### Как убедиться, что КТ-R0.8 достигнута: автоматически

Предусловия: выполнены R0.8.1–R0.8.6, Docker запущен. Из корня
репозитория:

| История / результат | Тест | Пакет |
|---|---|---|
| US-611, FR-28c | `TestChannels_US611_AccountEmailEncrypted`, `TestServe_US611_ContactChannels`, `TestTenantKeys_*`, `TestStore_*` | `./internal/notification/app/channels/`, `./cmd/alveola/`, `./internal/platform/crypto/...` |
| FR-28a (каналы, подтверждение) | `TestChannels_AddVerifyRemove`, `TestChannels_VerifyAttemptsLimited`, `TestChannels_RevokeUser` | `./internal/notification/app/channels/` |
| 16-roadmap 2.1 (очередь, приоритет, повторы) | `TestQueue_CriticalOvertakesNonCritical`, `TestQueue_PrioritySortWithinQueue`, `TestQueue_RetryWithBackoff`, `TestQueue_ExhaustedAndPermanent` | `./internal/notification/adapter/jobs/` |
| US-601, FR-26, NFR-PERF-2 | `TestServe_US601_AlertEmailToMembers`, `TestDispatch_RecipientsAreActiveMembers`, `TestDeliver_RevokedChannelSuppressed`; `make lint-alerts` (`AL-NOTIF-E2E`) | `./cmd/alveola/`, `./internal/notification/app/delivery/` |
| US-602, FR-29 | `TestQueue_AcknowledgeCancelsPendingDelivery`, `TestCancelPending_SeqGuard`, `TestServe_US602_AcknowledgeAlert` | `./internal/notification/...`, `./cmd/alveola/` |
| US-608, FR-31 | `TestServe_US608_DeliveryLog`, `TestGetNotificationLog`, `TestListNotificationDeliveries` | `./cmd/alveola/`, `./internal/notification/app/deliverylog/`, `./internal/gateway/adapter/httpin/` |
| US-903 (сервер), NFR-COMPL-2, NFR-COMPL-3 | `TestWebPush_US903_SubscribeVerifyDeliver`, `TestSend_US903_MinimalEncryptedPayload`, `TestNormalize`, `TestPushConfigAndConsent` | `./internal/notification/adapter/push/`, `./internal/gateway/adapter/httpin/` |
| Шаги 2 и 5 набора изоляции | `TestStep2_ForeignContactChannelsAreIndistinguishable`, `TestStep2_ForeignDeliveriesAreInvisible`, `TestStep5_*` | `./test/isolation/` |

```sh
go test -race -count=1 ./internal/notification/... ./internal/platform/crypto/... ./internal/gateway/adapter/httpin/
go test -race -count=1 -tags=integration ./internal/notification/... ./internal/platform/crypto/...
go test -race -count=1 -p 6 -tags=integration \
  -run 'TestServe_(US601|US602|US608|US611)' ./cmd/alveola/
make lint-alerts             # AL-NOTIF-E2E: promtool test rules, реестр и плейбук
make test-isolation          # чужой канал — 404 неотличимо; чужие записи журнала не видны
make mutate-isolation        # новые таблицы под RLS — в мутациях ENABLE/FORCE/NULLIF
make test-contract           # каналы, журнал, параметры push — по контракту
make vuln                    # новая зависимость webpush-go
```

Ожидается `ok` у каждого пакета. Тесты с testcontainers при
перегруженном Docker иногда падают на старте контейнера («context
deadline exceeded») — повторить пакет отдельно.

### Сквозной сценарий вручную (локальное окружение)

Окружение и приложение — как в КТ-R0.7 (`make up && make migrate`,
`make run`), функция `api`, переменные `A`, `ORG`, устройство `$DEV` с
правилом. Из `.env` удалить `ALVEOLA_SMTP__ALERT_RECIPIENT` (ключ удалён
R0.8.3 — с ним процесс не стартует); ключи `ALVEOLA_WEBPUSH__*` — из
`.env.example`. `idem` — новый ключ на каждый изменяющий запрос:

```sh
idem() { uuidgen; }
```

1. **US-611 — каналы.**

   ```sh
   api "$A/organizations/$ORG/notifications/channels" | jq '.items[] | {channel, maskedAddress, verificationStatus}'
   # email владельца — verified, адрес по маске
   docker compose -f deploy/compose/docker-compose.yml exec postgres psql -U postgres -d alveola -c \
     "SELECT channel, get_byte(address_ciphertext, 0) AS format, octet_length(address_hmac), address_masked
      FROM notifications.contact_channels"
   # format = 2 (ключ организации), 32 байта имитовставки, адреса открытым текстом нет
   api -X DELETE "$A/organizations/$ORG/notifications/channels/<id email>" -H "Idempotency-Key: $(idem)"
   # 409: адрес учётной записи — гарантированный канал
   ```

2. **US-601 — письма участникам.** Пригласить участника (КТ-R0.4,
   шаг приглашения), запустить симулятор со сценарием `exceed` (КТ-R0.7,
   шаг 2): письмо «[Alveola] …» приходит в Mailpit каждому участнику на
   адрес его учётной записи; задержка:

   ```sh
   curl -s localhost:9090/metrics | grep 'alveola_pipeline_notification_latency_seconds_count'
   docker compose -f deploy/compose/docker-compose.yml exec postgres psql -U postgres -d alveola -c \
     "SELECT queue, priority, state FROM notifications.river_job ORDER BY id DESC LIMIT 5"
   ```

3. **US-602 — отмена.** Остановить Mailpit (`docker compose … stop mailpit`),
   дождаться тревоги (письмо уходит в повтор по лестнице), подтвердить
   тревогу (КТ-R0.7, шаг 4): записи журнала тревоги — `suppressed` с
   причиной `alertAcknowledged`, задания доставки — `cancelled`;
   запустить Mailpit — писем по подтверждённой тревоге нет.

4. **US-608 — журнал.**

   ```sh
   api "$A/organizations/$ORG/notifications/log?limit=20" | \
     jq '.items[] | {userId, channel, maskedAddress, status, suppressionReason, sentAt}'
   # письма о тревогах (userId участника), приглашение (userId null), подавленные — с причиной
   ```

5. **US-903 — Web Push (сервер).** Параметры подписки и предупреждение:

   ```sh
   api "$A/organizations/$ORG/notifications/push-config" | jq '{key: .webPush.vapidPublicKey, version: .crossBorderNotice.version}'
   api -X POST "$A/organizations/$ORG/notifications/channels" -H "Idempotency-Key: $(idem)" \
     -d '{"channel":"push","pushProvider":"webpush","address":"{}"}' | jq '{status, errors}'
   # 422 /consentVersion: без принятого предупреждения push не включается
   ```

   Подписку настоящего браузера (адрес службы push, ключи) создаёт
   PWA (R0.9.7); код подтверждения приходит в push-сообщении, а
   сообщение о тревоге содержит только её идентификатор.

### Примечания для следующих этапов

- **Порт `notificationport.Notifications`:** `AddContactChannel`
  (`ConsentVersion` у push), `VerifyContactChannel` (с `UserID` —
  расширение относительно .proto), `ListContactChannels`,
  `RemoveContactChannel`, `GetNotificationLog`; фасад —
  `notification/app.Service`. Константы предупреждения —
  `port.CrossBorderNoticeVersion`, `port.CrossBorderNoticeText`.
- **Ключи организаций — `crypto.TenantKeys`** (формат шифротекста 2,
  версия ключа в заголовке; хранилище `crypto/pgkeys`,
  `platform.tenant_keys`; без кэша — уничтожение действует сразу).
  **R1.4.2** (журнал аудита: `tenant_name_ciphertext`) шифрует тем же
  механизмом. **R1.5.4 (FR-47a, US-707):** уничтожение ключа — удаление
  строк `platform.tenant_keys` организации отдельной ролью с записью в
  журнал аудита (у `alveola_app` нет `UPDATE`/`DELETE`); `Open` после
  этого возвращает `crypto.ErrKeyUnavailable`. Резервная копия базы
  содержит обёрнутые ключи — нечитаемость копий требует хранилища ключей
  вне копируемой базы (OpenBao Transit на R2 либо отдельный кластер со
  сроком хранения копий не больше срока удаления) или повтора журнала
  уничтожений после восстановления; интерфейс `crypto.KeyStore` и формат
  данных от выбора не зависят. Ротация мастер-ключа — перешифровка
  строк `platform.tenant_keys` (отпечаток `kek_id`).
- **R1.6.3 (последний канал):** адрес учётной записи удалить нельзя
  уже сейчас (409 с пояснением); правило «последний подтверждённый канал
  критических» обобщается, когда появятся SMS (R3) и предпочтения.
- **R1.6.4 (DND, предпочтения):** таблицы `NOTIFICATION_PREFERENCES` и
  операций `get/updateNotificationPreferences` на R0 нет — каналы
  выбираются добавлением подписок; причина подавления `DND_WINDOW` и
  выбор канала критического в окне тишины вводятся там.
- **R1.3 (площадки):** отбор адресатов по области действия роли
  площадки (обратный запрос `LookupSubjects`, 10d/02) и принудительный
  фильтр журнала доставки для роли площадки.
- **R0.9.6 (экраны журнала доставки и каналов):** журнал —
  `listNotificationDeliveries` (новые первыми; `userId` может быть
  `null` — приглашённый, показывать маску адреса; `alertId` `null` —
  системное уведомление; `suppressionReason` у `suppressed`, в том числе
  `alertAcknowledged`/`alertResolved` — «отменено: тревога подтверждена/
  закрыта»; `failureReason` — без персональных данных; `attempt` и
  `sentAt` — время у отправленных; курсор `nextCursor`; фильтр
  `alertId`). Имя адресата — сопоставлением `userId` с `listMembers`.
  Каналы — `listContactChannels` (адрес только маской; email —
  гарантированный, кнопку «удалить» не показывать: 409), удаление —
  `removeContactChannel` (204), подтверждение — `verifyContactChannel`
  (422 `/code` — неверный или просроченный код; 429 с `Retry-After` —
  исчерпано 5 попыток за 15 минут).
- **R0.9.7 (PWA, подписка Web Push):** публичный ключ VAPID клиент
  берёт из `getPushConfig` (`webPush.vapidPublicKey`, base64url без
  дополнения → `Uint8Array` для `applicationServerKey`); `webPush:
  null` — push на сервере выключен, подписку не предлагать. **До**
  `PushManager.subscribe` показать `crossBorderNotice.text` и получить
  явное согласие; затем `createContactChannel` с `channel: push`,
  `pushProvider: webpush`, `address: JSON.stringify(subscription)`
  (`toJSON()`: `endpoint`, `keys.p256dh`, `keys.auth`) и
  `consentVersion: crossBorderNotice.version` (иначе 422
  `/consentVersion`). Сервис-воркер получает два вида сообщений (JSON
  после расшифровки браузером): `{"type":"channel_verification",
  "channelId","code"}` — передать код странице (`postMessage`/
  `clients.matchAll`), страница вызывает `verifyContactChannel`;
  `{"type":"alert","alertId","repeatIndex","title","body"}` — показать
  уведомление с `title`/`body`, по нажатию открыть карточку тревоги
  (данные — запросом к API, в сообщении их нет). Повторное добавление
  той же подписки — тот же канал и новый код. Отменённую браузером
  подписку сервер отзывает сам (410).
- **R0.10.6 (синхронизация документации):** OpenAPI 1.3.13–1.3.16 (409
  у `createContactChannel`/`verifyContactChannel`; `channelId` строкой у
  `removeContactChannel`; `suppressionReason` `alertAcknowledged`,
  `alertResolved`; `userId` nullable; `getPushConfig`, `PushConfig`,
  `consentVersion`); `notifications.proto` —
  `SUPPRESSION_REASON_ALERT_ACKNOWLEDGED = 7`, `_ALERT_RESOLVED = 8`;
  не перенесены в proto: `VerifyContactChannelRequest.user_id`,
  `NotificationDelivery.site_id/repeat_index/suppression_reason`,
  RPC параметров push; таблицы `platform.tenant_keys` и
  `notifications.alert_progress` в модели данных 06 нет; 06 «ключом
  организации из OpenBao» — на R0–R1 ключи в базе обёрнутыми; письмо о
  возврате в норму по `RESOLVED` (10d/01) — нет шаблона в 10d/08; адрес
  учётной записи открытым текстом остаётся в `tenants.users.email` и
  `profiles.profiles.email` (FR-28c для них не выполнен — решение R1.5);
  «включение push организацией» Owner-ом в модели отсутствует —
  предупреждение принимает пользователь, включающий push; приоритет
  RuStore (NFR-COMPL-2) — при втором провайдере push (R2); C4 10d/06
  (RabbitMQ) — на R0–R1 river.
