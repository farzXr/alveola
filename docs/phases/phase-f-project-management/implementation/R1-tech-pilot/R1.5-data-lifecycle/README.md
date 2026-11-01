# R1.5 — Жизненный цикл данных (EPIC-2, Scheduling)

**Релиз:** [R1 — завершение технического пилота](../README.md)  
**Оглавление:** [../../README.md](../../README.md)

## Задачи этапа

Выполняются сверху вниз; столбец «Зависит от» перечисляет задачи, которые обязаны быть завершены раньше.

| ID | Задача | Результат | Зависит от | Трассировка |
|---|---|---|---|---|
| [R1.5.1](R1.5.1-scheduler-module.md) | Модуль Scheduler: ad-hoc задания river в схеме `scheduler`; периодические задания ставит лидер river (`platform/jobs`), Kubernetes Lease — при выделении в отдельный Deployment (R2.5.6) | Задание выполняется на единственном экземпляре | [R0.2.11](../../R0-mvp/R0.2-platform/R0.2.11-jobs-river.md) | Р-2 |
| [R1.5.2](R1.5.2-data-export.md) | Выгрузка данных организации в S3-совместимое хранилище; срок ≤ 30 дней; статус запроса | US-205 (выгрузка) принят | [R1.5.1](R1.5.1-scheduler-module.md) | US-205, FR-46, FR-48, NFR-COMPL-1 |
| [R1.5.3](R1.5.3-data-deletion.md) | Удаление данных организации идемпотентными шагами, включая `DELETE` в ClickHouse; состояние шагов видно | US-205 (удаление) принят | [R1.5.2](R1.5.2-data-export.md) | US-205, FR-47, FR-48, Р-7 |
| [R1.5.4](R1.5.4-crypto-shredding.md) | Уничтожение ключа организации с записью в журнал: восстановленная копия нечитаема | US-707 принят | [R1.5.3](R1.5.3-data-deletion.md), [R0.8.1](../../R0-mvp/R0.8-notifications/R0.8.1-contact-channels-encryption.md) | US-707, FR-47a |
| [R1.5.5](R1.5.5-subject-rights.md) | Выгрузка и уничтожение данных субъекта: анонимизация профиля, удаление каналов | US-106 принят | [R1.5.3](R1.5.3-data-deletion.md) | US-106, FR-48a |

## Контрольная точка и примечания

**КТ-R1.5**: жизненный цикл данных исполним и наблюдаем — организация
выгружает свои данные и удаляет их у всех владельцев (PostgreSQL,
ClickHouse, Keycloak, Permify, объектное хранилище, привязки устройств с
отзывом сертификатов), ключ организации уничтожается с записью в журнал
аудита, и резервная копия, восстановленная после удаления, не возвращает
читаемых данных; пользователь исполняет права субъекта персональных
данных независимо от организации. Сроки (30 дней для организации, 14 и
30 — для субъекта) отслеживает наблюдатель, просрочка — `AL-SCHED-FR47`.

Решения этапа, на которые опираются следующие:

- задания планировщика — в схеме `scheduler` (river), периодические
  ставит лидер river, прогоны ограждены номером из
  `scheduler.scheduler_runs` (R1.5.1); заявки на данные — одна таблица
  `tenants.data_requests` у Tenant Management, исполнитель — планировщик
  по событию `tenant.data-request.created`;
- служебные роли реестра И-12 (очистка исходящих таблиц), И-13 (удаление
  данных организации), И-14 (уничтожение ключей); этап выполняется после
  консоли поддержки R1.4 — строка И-11 занята ролью `alveola_dlq_reader`
  (R1.4.4), версии контракта этапа — 1.3.30 (R1.5.2), 1.3.31 (R1.5.3),
  1.3.32 (R1.5.4), 1.3.33 (R1.5.5) после 1.3.27–1.3.29 консоли, номер
  `ADMIN_ACTION_TENANT_KEYS_DESTROYED` в `admin.proto` — 8 после
  `ADMIN_ACTION_CLIENT_DATA_VIEWED = 7` (R1.4.2);
- нечитаемость копий — журнал уничтожений вне базы
  (`key-destructions/` в бакете `datalifecycle.bucket`) и его повтор
  `alveola data replay-deletions` первой операцией `restore.sh restore`
  (обоснование выбора — [R1.5.4](R1.5.4-crypto-shredding.md), раздел 1).

### Как убедиться, что КТ-R1.5 достигнута: автоматически

Предусловия: выполнены R1.5.1–R1.5.5, Docker запущен. Из корня
репозитория — полный набор (`make test-integration`, `make
test-isolation`, `make test-contract`) либо точечно:

| Свойство | Тест | Пакет |
|---|---|---|
| Задание — на одном экземпляре, вытесненный прогон не пишет; пропуск задания — `AL-SCHED-MISS` | `TestScheduler_PeriodicJobRunsOnSingleInstance`, `TestGuard_*`, `TestFence_StaleRunIsFenced`, `TestRuns_FenceAndSummary`, правила `scheduler.rules.test.yaml` | `./internal/scheduler/...`, `./internal/platform/jobs/`, `make lint-alerts` |
| **US-205 (выгрузка)**: заявка 202 со сроком 30 дней, архив по подписанной ссылке, выгрузка при блокировке | `TestServe_US205_DataExport`, `TestServe_DataExportWhenBlocked` | `./cmd/alveola/` |
| **US-205 (удаление)**: второй фактор и фраза, все шаги саги, в PostgreSQL — только заявка и журнал аудита, ClickHouse пуст, учётная запись Keycloak и архив удалены | `TestServe_US205_DataDeletion`, `TestDelete_*`, `TestPurgeTenantData_FR47`, `TestDeleteByTenant_FR47` | `./cmd/alveola/`, `./internal/scheduler/app/datareq/`, `./internal/telemetry/aggregation/adapter/chquery/`, `./internal/identity/app/` |
| Возобновление прерванного удаления | `TestData_RetryResumesFailedDeletion` | `./cmd/alveola/` |
| **US-707**: копия базы до удаления после восстановления и повтора журнала нечитаема, запись с оператором и основанием | `TestServe_US707_RestoredBackupUnreadable`, `TestDestroyTenantKeys_*`, `TestJournal_RecordList` | `./cmd/alveola/`, `./internal/admin/app/keyshred/`, `./internal/scheduler/adapter/objstore/` |
| **US-106**: выгрузка своих данных, уничтожение (исключение, удаление учётной записи, отзыв каналов), отказ единственному владельцу | `TestServe_US106_SubjectRights`, `TestDelete_SubjectSteps`, `TestWriteSubject_OnlySubjectRecords` | `./cmd/alveola/`, `./internal/scheduler/app/datareq/` |
| Строки И-12, И-13, И-14; заявки другой организации и другого субъекта неотличимы от несуществующих | `TestStep9_ServiceAccessRegistry`, `TestStep2_*`, `TestStep7_*` | `./test/isolation/` |

```sh
go test -tags=integration -count=1 -v -run 'TestServe_(US205|US707|US106)|TestServe_DataExportWhenBlocked|TestData_Retry' ./cmd/alveola/
make test-isolation test-contract
```

### Как убедиться, что КТ-R1.5 достигнута: сквозной сценарий вручную

Предусловия: стенд dev (`make up`, `make migrate`, `make run`; RustFS из
`deploy/compose` — бакет `alveola-exports` приложение создаёт само),
организация `ORG` с названием «Гимназия № 1», владелец — токен `OWNER`
со вторым фактором, второй участник — токен `MEMBER`; к организации
привязано устройство, есть показания.

| № | Шаг | Ожидается |
|---|---|---|
| 1 | `POST /api/v1/organizations/$ORG/data-requests` `{"kind":"export"}` (OWNER) | 202, `dueAt` = `requestedAt` + 30 дней, `Location` |
| 2 | `GET` по `Location` через несколько секунд | `status: ready`, `exportUri` — подписанная ссылка на 15 минут, `exportExpiresAt` — через неделю; архив: `manifest.json`, `members.json`, `devices.json`, `readings.csv` и др. |
| 3 | `POST /api/v1/me/export` (MEMBER), затем `GET /api/v1/me/data-requests/{id}` | 202, срок 12 дней (`requestedAt` + 12 суток, не позже 10 рабочих дней); готовый архив только с данными участника; в перечне заявок организации его нет |
| 4 | `DELETE /api/v1/me` (OWNER — единственный владелец) | 409 с пояснением |
| 5 | `DELETE /api/v1/me` (MEMBER) | 202, срок 30 дней; участник исключён, вход невозможен, учётная запись в Keycloak удалена, каналы отозваны; шаг `copies` ждёт 7 суток |
| 6 | `POST …/data-requests` `{"kind":"deletion","confirmationPhrase":"Гимназия № 1"}` без второго фактора, затем со вторым | 401 с `WWW-Authenticate: … insufficient_user_authentication`; затем 202, организация — `PENDING_DELETION` |
| 7 | Через 2–3 минуты (`datalifecycle.quiet_period`) — `SELECT status, jsonb_pretty(steps) FROM tenants.data_requests WHERE tenant_id = '$ORG' AND kind = 'DELETION' AND subject_user_id IS NULL` | `COMPLETED`, все шаги `DONE` (`authz` — `SKIPPED` при встроенном движке), включая `tenant_keys` |
| 8 | `SELECT actor_type, actor_id, reason_code FROM audit.audit_log WHERE action = 'TENANT_KEYS_DESTROYED' AND tenant_id = '$ORG'` | `SYSTEM`, `scheduler.data_deletion`, `ORGANIZATION_DELETION_REQUEST` |
| 9 | Объект `key-destructions/$ORG.json` в бакете `alveola-exports` (`mc cat` / консоль RustFS) | Запись журнала уничтожений с заявкой |
| 10 | Восстановление копии базы, снятой до шага 6 (staging: `RESTORE_OPERATOR=<id> make restore-drill`; dev: `pg_dump` до шага 6 и `pg_restore` после шага 9) и `alveola data replay-deletions --operator <id>` | До повтора адрес владельца из копии читается; после — `keys_destroyed: 1`, адрес нечитаем, в журнале аудита — запись `PLATFORM_OPERATOR` с основанием `RESTORE_REPLAY`, заявка на удаление создана заново и исполняется |
| 11 | `curl -s localhost:9090/metrics \| grep alveola_scheduler_data_requests_at_risk` | Показатель по рискам; просрочек нет |
