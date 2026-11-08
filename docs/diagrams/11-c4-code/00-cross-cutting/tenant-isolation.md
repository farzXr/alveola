# C4 Level 4 — Транзакционная изоляция тенанта

**Компонент уровня 3:** Repository во всех сервисах, работающих с PostgreSQL
**Требования:** BR-4, NFR-SEC-2 (Must без послаблений на любом релизе)
**Модель данных:** `../../../phases/phase-b-requirements-and-contracts/06-data-contracts.md`, раздел 4.3
**Смежные документы:** `authorization-model.md` (разграничение по площадкам), `transactional-outbox.puml` (доступ публикатора)

Это единственное место комплекта, где нарушение правила не приводит к
отказу, падению теста или ошибке компиляции — оно приводит к тому, что
одна организация видит данные другой, а система при этом работает
штатно. Поэтому шаблон описан на уровне кода.

---

## 1. Установка контекста тенанта

Контекст устанавливается функцией `set_config` с третьим аргументом
`is_local = true` — это функциональный эквивалент `SET LOCAL`,
действующий до конца транзакции.

```go
tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID)
```

Два способа, которые кажутся равноценными, но применяться не могут:

| Вариант | Почему нельзя |
|---|---|
| `tx.Exec(ctx, "SET LOCAL app.tenant_id = $1", tenantID)` | Команда `SET` не принимает связанных параметров: `$1` не подставляется, запрос завершается синтаксической ошибкой |
| `"SET LOCAL app.tenant_id = '" + tenantID + "'"` | Внедрение SQL в команду, которая управляет политикой изоляции, — худшее место для такой уязвимости |

`SET` **без** `LOCAL` неприемлем по другой причине — см. раздел 4.

## 2. Шаблон репозитория

```go
package pg

// InTenantTx выполняет fn в транзакции с установленным tenant-контекстом.
// Единственный разрешённый способ обращения к таблицам, защищённым RLS.
func (p *Pool) InTenantTx(
    ctx context.Context,
    tenantID uuid.UUID,
    fn func(pgx.Tx) error,
) error {
    if tenantID == uuid.Nil {
        // Пустой tenant_id дал бы current_setting() = '' и политику,
        // не пропускающую ничего. Молчаливая пустая выборка хуже отказа:
        // её принимают за «данных нет».
        return ErrMissingTenantContext
    }

    tx, err := p.pool.Begin(ctx)
    if err != nil {
        return err
    }
    // no-op после Commit. WithoutCancel: откат обязан дойти до базы и
    // тогда, когда причиной ошибки fn стала отмена ctx.
    defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck

    // is_local = true → действует до конца транзакции.
    // Именно set_config, а не SET LOCAL: последний не принимает $1.
    if _, err := tx.Exec(ctx,
        `SELECT set_config('app.tenant_id', $1, true)`, tenantID.String(),
    ); err != nil {
        return err
    }

    if err := fn(tx); err != nil {
        return err
    }
    return tx.Commit(ctx)
}
```

Вызывающий код не имеет доступа к пулу напрямую. Пул не экспортируется из
пакета, поэтому обойти шаблон нельзя, не изменив сам пакет: обход
становится видимым на ревью.

### 2.1 Нетенантный API пакета

Часть законных операций выполняется **без** `tenant_id`, и делать вид,
что их нет, — источник дефектов: реализация всё равно найдёт обход.
Поэтому пакет экспортирует второй, узкий и явно названный API. Каждый
его метод соответствует строке реестра из раздела 5.

```go
// InSystemTx выполняет fn в транзакции БЕЗ tenant-контекста, под ролью
// role. Допустимые роли перечислены в реестре служебных доступов
// (раздел 5); любое иное значение — ошибка.
//
// Каждый вызов обязан иметь комментарий со ссылкой на строку реестра.
func (p *Pool) InSystemTx(ctx context.Context, role SystemRole, fn func(pgx.Tx) error) error

// InSystemTenantTx — InSystemTx с установленным tenant-контекстом. Нужен
// строкам реестра, политика служебной роли которых сравнивает новое
// значение с контекстом: привязка устройства (И-1) присваивает
// непривязанной строке только текущую организацию
// (WITH CHECK (tenant_id = <контекст>)).
func (p *Pool) InSystemTenantTx(ctx context.Context, role SystemRole, tenantID uuid.UUID, fn func(pgx.Tx) error) error

// WithAdvisoryLock выполняет fn, удерживая консультативную блокировку.
// Применяется Scheduler'ом и проверкой квоты правил (решение Р-11).
func (p *Pool) WithAdvisoryLock(ctx context.Context, key int64, fn func(pgx.Tx) error) error

// AdvisoryXactLock берёт консультативную блокировку до конца уже
// открытой транзакции — например, проверка квоты правил внутри InTenantTx.
func AdvisoryXactLock(ctx context.Context, tx pgx.Tx, key int64) error

// AuditPool возвращает пул со ролью, имеющей право INSERT (но не
// UPDATE/DELETE) в схему audit. Используется только платформенным
// журналом (10j).
func (p *Pool) AuditPool() *AuditPool
```

Правило ревью: число вызовов `InSystemTx` и `InSystemTenantTx` конечно, перечислимо поиском по
коду и сверяется с реестром раздела 5 в рамках шага 9 набора изоляционных
тестов (`10-test-strategy.md`, раздел 5; таблица раздела 6).

## 3. Политика RLS

```sql
ALTER TABLE devices.devices ENABLE ROW LEVEL SECURITY;

-- Без FORCE владелец таблицы политике НЕ подчиняется. Миграции
-- выполняются от владельца, и при его совпадении с рабочей ролью
-- изоляция окажется выключенной при формально созданной политике.
ALTER TABLE devices.devices FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON devices.devices
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
```

Четыре детали, каждая из которых при пропуске обнуляет защиту или ломает
работу:

**`FORCE ROW LEVEL SECURITY`.** `ENABLE` не распространяется на владельца
таблицы. Если рабочая роль сервиса совпадает с владельцем схемы (частая
конфигурация по умолчанию), политика существует, но не применяется.

**Второй аргумент `current_setting(..., true)`.** Флаг `missing_ok`
возвращает `NULL` вместо ошибки, если настройка **никогда** не
устанавливалась в этом соединении.

**`NULLIF(..., '')` обязателен.** Это не украшение: `set_config` с
`is_local = true` по завершении транзакции не удаляет настройку, а
возвращает её к прежнему значению, и для настройки, установленной первой
в жизни соединения, прежним значением является **пустая строка**, а не
`NULL`. Соединение возвращается в пул, следующая транзакция без контекста
получает `current_setting('app.tenant_id', true) = ''`, а `''::uuid`
завершается ошибкой `invalid input syntax for type uuid`. Вместо
задуманного fail-closed (пустая выборка) получается отказ запроса —
и, что хуже, отказ, зависящий от того, какое соединение выдал пул, то
есть воспроизводимый через раз. `NULLIF` приводит пустую строку к `NULL`,
сравнение `tenant_id = NULL` даёт `NULL`, строка не проходит фильтр:
поведение fail-closed восстанавливается.

**`WITH CHECK` наряду с `USING`.** `USING` ограничивает чтение,
`WITH CHECK` — запись. Без второго сервис может **вставить** строку с
чужим `tenant_id`, хотя прочитать её не сможет: данные организации
окажутся отравлены записями, которых она не создавала.

Дополнительно: `FOR ALL TO alveola_app` ограничивает политику рабочей
ролью приложения. Служебные роли из раздела 5 имеют **собственные**
политики с иными предикатами; без указания роли в `TO` они наследовали бы
общую политику и не смогли бы выполнить свою работу.

## 4. Почему `SET LOCAL`, а не `SET`

```
Запрос A (tenant-A)        Пул соединений        Запрос B (tenant-B)
        │                        │                        │
        ├─ взять соединение ────►│                        │
        ├─ SET app.tenant_id=A ──┤  ← без LOCAL           │
        ├─ SELECT ... ───────────┤                        │
        ├─ вернуть соединение ──►│                        │
        │                        │◄──── взять соединение ─┤
        │                        │   app.tenant_id ВСЁ ЕЩЁ = A
        │                        │◄──── SELECT ... ───────┤
        │                        │   → строки tenant-A
```

Политика RLS формально включена, запрос содержит корректный предикат,
ревью SQL ничего не покажет. Дефект проявляется только при конкурентной
нагрузке и только для части запросов — то есть в проде.

## 5. Реестр служебных доступов

Формулировка «закрытый перечень трёх исключений» из более ранней редакции
была неполной: она не покрывала операции, физически невыполнимые под
общей политикой. Ниже — полный реестр. **Каждая строка обязана иметь
роль, политику, обоснование и тест**; строк без теста быть не может.

Общие правила реестра:

1. **Ни одна роль в реестре не имеет `BYPASSRLS`.** Атрибут `BYPASSRLS`
   не выдаётся никому, включая роль Platform Admin: он снимает изоляцию
   целиком, тогда как каждой служебной операции нужен узкий предикат.
   Утверждение об обратном исключено из `06-data-contracts.md`.
2. Служебная роль получает права **только на перечисленные таблицы и
   только на перечисленные операции** (в том числе колоночные `GRANT`,
   где это возможно).
3. Служебная роль не используется для обслуживания пользовательских
   запросов: она доступна отдельному процессу или отдельному
   `InSystemTx`-вызову.
4. Ни одна служебная роль **не имеет признака `BYPASSRLS`**. Это
   принципиально: признак снимает политику изоляции на *всех* таблицах
   сразу, тогда как перечисленные ниже роли нуждаются в доступе к одной
   или двум. Соблазн выдать его «чтобы работало» велик — каждая строка
   реестра появилась именно там, где обычный порядок работы с контекстом
   организации неприменим, и отладка такого случая естественно приводит
   к мысли обойти политику целиком.
5. **Служебная роль не наследуется рабочей.** Пользователь приложения
   `alveola` входит в рабочую роль `alveola_app` с наследованием, а в
   служебные роли — без наследования, но с правом переключения:
   `GRANT alveola_binder TO alveola WITH INHERIT FALSE, SET TRUE`
   (PostgreSQL 16+). `InSystemTx` переключается на роль командой
   `SET LOCAL ROLE`, которая действует до конца транзакции. Если бы
   служебные роли наследовались, их разрешительные политики
   (`USING (tenant_id IS NULL)` у `alveola_binder`, `USING (true)` у
   `alveola_validator`) объединялись бы через `OR` с `tenant_isolation`
   на **каждом** запросе приложения, и рабочая роль видела бы
   непривязанные устройства и строки чужих организаций.

| № | Операция | Роль | Политика | Обоснование | Тест |
|---|---|---|---|---|---|
| И-1 | Привязка устройства к организации (FR-14); занесение непривязанного устройства с кодом привязки при загрузке партии (FR-14b) | `alveola_binder` | Три политики на `devices.devices`: `CREATE POLICY binder_read … FOR SELECT TO alveola_binder USING (tenant_id IS NULL OR tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)`; `CREATE POLICY binder_bind … FOR UPDATE TO alveola_binder USING (tenant_id IS NULL) WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)`; `CREATE POLICY binder_provision … FOR INSERT TO alveola_binder WITH CHECK (tenant_id IS NULL AND status = 'PROVISIONED')`; колоночные `GRANT SELECT (device_id, tenant_id, serial_number, status, binding_generation)`, `UPDATE (tenant_id, status, tenant_status, retention_days, room, bound_at, binding_generation)`, `INSERT (device_id, serial_number, status, provisioned_at)`; на `devices.device_claims` (RLS нет: в таблице нет `tenant_id`, доступ ограничен правами) — `INSERT`, `SELECT`, `UPDATE (claim_code_hmac, failed_attempts, locked_until, rotated_at)` | До привязки `tenant_id IS NULL`, поэтому под общей политикой строка невидима, привязка невозможна, а строку партии не вставить: `WITH CHECK` для `NULL` ложно при любом контексте. Роль изменяет **только** непривязанные устройства и может присвоить им **только** текущий контекст (его устанавливает `InSystemTenantTx`, раздел 2.1); вставить — только непривязанное устройство без организации, помещения и статуса организации. Читать может ещё устройства организации контекста — их и так видит рабочая роль, а роль привязки по ним считает предел устройств тарифа (FR-15); привязанных к другой организации не видит. Политик чтения и изменения две, а не одна `FOR SELECT, UPDATE … USING (tenant_id IS NULL)`: `UPDATE` с условием `WHERE` требует права чтения, и PostgreSQL проверяет **новую** строку ещё и по `USING` политик `SELECT` — привязанная строка эту проверку не проходит (42501) | TC-FR14-03: под `alveola_binder` без контекста видны только строки с `tenant_id IS NULL`, с контекстом организации A — ещё и устройства A, устройство организации B не видно; присвоение `tenant_id`, отличного от контекста, отвергается (42501); вставка привязанной строки или строки с помещением, чтение `room` и `site_id`, удаление строк отвергаются |
| И-2 | Отвязка (`tenant_id → NULL`) — поддержкой и администратором организации — и принудительная перепривязка A → B (FR-34); блокировка устройства, сертификат которого организация отозвала как скомпрометированный (T-18c, R1.6.2); диагностический поиск устройства по серийному номеру консолью поддержки (FR-34a, R1.4.4) | `alveola_platform_admin` через `SECURITY DEFINER`-функции `devices.unbind(device_id, expected_tenant, claim_code_hmac, at)`, `devices.rebind(device_id, from_tenant, to_tenant, tenant_status, retention_days, claim_code_hmac, at)` (R1.4.5: контекст транзакции — целевая организация, в той же транзакции ролью И-1 проверяется её предел устройств; политика владельца `definer_rebind FOR UPDATE USING (tenant_id IS NOT NULL) WITH CHECK (tenant_id IS NOT NULL AND status = 'BOUND')`), `devices.block(device_id, expected_tenant, at)` (R1.6.2: как отвязка, но статус `BLOCKED` и без кода привязки; вызывает подписчик `device.compromised` события `device.certificate.revoked` с организацией события; политика владельца `definer_block FOR UPDATE USING (tenant_id IS NOT NULL) WITH CHECK (tenant_id IS NULL AND status = 'BLOCKED')`) и `devices.find_by_serial(serial)` — фиксированный перечень колонок устройства и момент снятия блокировки попыток привязки, без помещения и без имитовставки кода | Функции объявлены `SECURITY DEFINER`, владелец — роль схемы `alveola_owner`; внутри сверяют `expected_tenant` с организацией устройства и с контекстом транзакции (`app.tenant_id`, если задан). `devices.unbind` одной операцией очищает организацию, площадку, помещение, копию статуса организации и срок хранения, увеличивает номер привязки и перевыпускает код (имитовставку нового кода и момент передаёт приложение: ключа у базы нет) и возвращает строку до отвязки. Под `FORCE ROW LEVEL SECURITY` владелец подчиняется политикам, поэтому у него две собственные — ровно отвязка: `definer_read FOR SELECT TO alveola_owner USING (true)` и `definer_unbind FOR UPDATE TO alveola_owner USING (tenant_id IS NOT NULL) WITH CHECK (tenant_id IS NULL AND status = 'UNBOUND')`. Запись в `devices.OUTBOX` делает вызывающий в той же транзакции после возврата к рабочей роли | Смена `tenant_id` не проходит `WITH CHECK` ни под каким контекстом: старое значение не равно новому. Вынесение в функцию оставляет операцию атомарной и аудируемой, а право выполнения — только у служебной роли. Администратор организации отвязывает той же функцией: Gateway проверяет право `device.manage` на устройство, модуль вызывает функцию явным нетенантным вызовом пакета `pg` с `expected_tenant` из проверенного контекста — вызов от имени одной организации чужое устройство не отвяжет, а отдельная роль или политика «рабочая роль делает строку непривязанной» расширяли бы реестр без нужды | TC-FR34-02: вызов функции под рабочей ролью приложения → отказ; под ролью поддержки с неверным `expected_tenant` → пустой результат без изменения строки; с контекстом организации, отличным от `expected_tenant`, → отказ |
| И-3 | Публикация записей outbox: в шину событий (на R0–R1 — внутрипроцессную, публикатор работает внутри процесса приложения) и в Permify (с R1) | `alveola_outbox_publisher` | Раздельные политики на чтение и на изменение: `CREATE POLICY publisher_read ON <схема>.outbox FOR SELECT TO alveola_outbox_publisher USING (true)` и `CREATE POLICY publisher_lease ON <схема>.outbox FOR UPDATE TO alveola_outbox_publisher USING (true) WITH CHECK (true)` для `tenants.outbox`, `devices.outbox`, `rules.outbox`, на R0–R1 ещё `ingestion.outbox` (Telemetry Ingestion, R0.3.4) и `runtime.outbox` (Device Runtime, `device.status.changed`, R0.5.5) — все создаёт `platform.create_outbox`; `GRANT SELECT, UPDATE (published_at, locked_until, attempts, last_error)` | Публикатор — фоновый процесс без пользовательского контекста. Под общей политикой он видит нуль строк, то есть **события не доходят до подписчиков, а права в движке авторизации не публикуются никогда**, и вся модель «роль на площадке» не работает. Доступ ограничен таблицами `*.outbox` и четырьмя колонками аренды и учёта попыток: без `locked_until` аренда записи (`transactional-outbox.puml`) невыполнима. Политики раздельны, потому что `UPDATE … WHERE` проверяет строки и по `USING` политик чтения | TC-NFR-SEC7-02: публикатор читает записи разных организаций и меняет колонки аренды; изменение `payload` или `tenant_id`, вставка и удаление записей, чтение `tenants.users` под той же ролью → отказ по `GRANT` |
| И-4 | `ResolveDevice` — разрешение `device_id → tenant_id` в конвейере приёма | `alveola_validator` | `CREATE POLICY validator_read ON devices.devices FOR SELECT TO alveola_validator USING (true)` плюс колоночный `GRANT SELECT (device_id, tenant_id, site_id, status, binding_generation, tenant_status, retention_days)` | В `telemetry.raw` `tenant_id` отсутствует по замыслу изоляции — его как раз и требуется разрешить. Колоночные `GRANT` **не обходят** RLS, поэтому без отдельной политики вся телеметрия уходит в DLQ как `DEVICE_UNKNOWN`. Роль не видит ни метаданных, ни владельца | TC-FR13-04: под `alveola_validator` выборка колонки `room` → отказ; выборка `tenant_id` по чужому устройству → успех (это и есть назначение роли) |
| И-5 | Приём приглашения по токену (FR-7) | `alveola_invitation_reader` | `FOR SELECT ON tenants.invitations TO alveola_invitation_reader USING (expires_at > now() AND status = 'PENDING')` | Пользователь, принимающий приглашение, ещё не принадлежит организации, поэтому контекста нет; поиск идёт по `token_hash`. Политика ограничена непросроченными приглашениями, то есть роль не является средством перечисления | TC-FR7-02: просроченное приглашение не видно даже по верному токену |
| И-6 | Фоновые задания по всем организациям: истечение пробного периода (`tenant_trial_expiry`), `SuspendExpired`, `MarkCompleted`, Deadline Monitor, Retention Resolver, `ListTenants`, перебор организаций сверкой отношений движка авторизации (R1.3.4; роли участников читаются дальше в транзакции каждой организации) | `alveola_tenant_scanner` | `FOR SELECT ON tenants.tenants TO alveola_tenant_scanner USING (true)`, только колонки `(tenant_id, status, plan, trial_ends_at)` и для перечня организаций консоли поддержки `ListTenants` (FR-32, R1.4.1) — `name`, `created_at`; колонка начала ожидания оплаты `grace_started_at` добавляется в таблицу и в этот перечень вместе с переходом `PENDING_PAYMENT` → `SUSPENDED_NONPAYMENT` по истечении 14 дней (R3.1.4) — до него колонку заполнять нечем; заявки на выгрузку и удаление данных (R1.5.2) — `FOR SELECT ON tenants.data_requests TO alveola_tenant_scanner USING (true)`, только колонки `(request_id, tenant_id, kind, status, requested_at, due_at, export_expires_at)` — без заявителя и адреса архива | Задание обязано перебрать организации, чтобы узнать, для каких из них выполнять работу. Роль **только читает реестр организаций**; сама работа выполняется дальше через `InTenantTx` на каждую организацию отдельно, то есть под общей политикой | TC-FR37-03: задание под `alveola_tenant_scanner` не может прочитать `tenants.users`; заявки обеих организаций видны, а `requested_by_user_id`, `export_uri` и изменение заявки — отказ (шаг 9, R1.5.2); шаг обработки каждой организации выполняется с установленным контекстом (проверяется по журналу запросов) |
| И-7 | Запись в DLQ-таблицу `platform.failed_messages` (R0–R1, где DLQ реализован таблицей) | `alveola_dlq_writer` | Таблица `platform.failed_messages` **не включает RLS**: в ней хранятся сообщения, для которых `tenant_id` не удалось определить — именно это и является причиной отказа. Роли записи — только `GRANT INSERT` (без `SELECT` и `DELETE`) и `EXECUTE` функции `platform.purge_failed_messages()` (`SECURITY DEFINER`, удаляет только строки старше 14 суток) | Требовать контекст для записи «сообщение неизвестного устройства» логически невозможно. Взамен: колонка `tenant_id` объявлена nullable; рабочая роль приложения таблицу не видит, роль записи её не читает; полезная нагрузка хранится шифротекстом (AES-256-GCM, ключ платформы `crypto.master_key`, связанные данные — `id` строки); срок хранения — 14 суток. Чтение классов отказов — только роли поддержки `alveola_dlq_reader` (строка И-11, R1.4.4); полезную нагрузку и текст ошибки по-прежнему разбирает администратор базы по плейбуку `13-runbook.md`, раздел 4.10 | TC-FR13-05: сообщение с неизвестным `device_id` попадает в `failed_messages` с `tenant_id IS NULL`; чтение таблицы рабочей ролью приложения → отказ |
| И-8 | Засев индекса обхода признаков живости в Device Runtime (FR-23, NFR-PERF-3); сверка отношений устройств движка авторизации — организация и площадка привязанных устройств (R1.3.4) | `alveola_liveness_seeder` | `FOR SELECT ON devices.devices TO alveola_liveness_seeder USING (tenant_id IS NOT NULL)` плюс колоночный `GRANT SELECT (device_id, tenant_id, site_id, status)`. С R2.5.5 роль — только схемы `devices`: засев индекса обхода Device Runtime получает привязанные устройства вызовом `ListBoundDevices` контракта Device Identity, а отметки недоставленных команд (R1.2.3) засевает И-22 | Хранилище состояния живости не резервируется: при его утрате индекс обхода пуст. Правило «пустой индекс не означает, что все устройства молчат» защищает от шторма оповещений, но само по себе оставляет устройство, замолчавшее во время утраты, **необнаруженным навсегда** — признаков живости от него больше не поступит, а в индекс запись попадает только по такому признаку. Роль читает **только привязанные** устройства и **только** четыре колонки; данных показаний, тревог и участников не видит | TC-NFR-PERF3-03: после полной утраты хранилища живости индекс засевается, и устройство, замолчавшее во время простоя, обнаруживается за время «льготный период + порог + обход»; выборка колонки `room` под этой ролью → отказ; с R2.5.5 — и выборка `runtime.device_commands` (TC-FR19-02 — у И-22) |
| И-9 | Чтение журнала действий операторов платформы поперёк организаций (FR-35, NFR-AUD-1): журнал консоли поддержки (`QueryAdminLog`) и запись начала операции при записи её завершения (`CompleteAdminAction`, R1.4.2) | `alveola_audit_reader` | `CREATE POLICY operator_read ON audit.audit_log FOR SELECT TO alveola_audit_reader USING (true)` плюс `GRANT SELECT ON audit.audit_log` | Журнал административных действий читается по организациям, операторам и периоду — то есть поперёк организаций, и контекста организации у читающего нет. Отдельная политика для отдельной роли предпочтена отключению политики на таблице: отключение открыло бы таблицу **всем** ролям, включая рабочую роль приложения, тогда как политика открывает ровно одну таблицу ровно одной роли. Роль имеет только `SELECT` и только на эту таблицу; записи о действиях уровня платформы (с незаполненной организацией) под обычной политикой не видны никому, и это нужное поведение | TC-FR35-03: под рабочей ролью приложения выборка из `audit.audit_log` возвращает только записи своей организации; под `alveola_audit_reader` — записи всех организаций, а попытка `INSERT` либо чтения `tenants.users` → отказ |
| И-10 | Выпуск операционного сертификата устройства по заводскому (FR-13; R1.1.3) | `alveola_provisioner` | `CREATE POLICY provisioner_read ON devices.devices FOR SELECT TO alveola_provisioner USING (true)` плюс колоночный `GRANT SELECT (device_id, serial_number, status, tenant_id)`; на `devices.device_certificates` (RLS нет: в таблице нет `tenant_id`, доступ ограничен правами) — `SELECT`, `INSERT`, `UPDATE (status, revocation_reason, revoked_at, superseded_by, supersede_deadline)` (последние два — ротация, R1.1.6); на `devices.device_crl` (список отзыва, который приложение отдаёт брокеру, R1.1.5; открытые данные, одна строка) — `SELECT`, `INSERT`, `UPDATE`; обновление прошивки по воздуху (R1.2.1; в таблицах нет `tenant_id`): `devices.firmware_releases` — `SELECT`, `INSERT`; `devices.firmware_rollouts` — `SELECT`, `INSERT`, `UPDATE (state, percent, max_failures, max_failure_percent, pause_reason, updated_at)` (`max_failure_percent` — R1.8.5); `devices.firmware_rollout_devices` — `SELECT`, `INSERT`; `devices.device_firmware` — `SELECT`, `INSERT`, `UPDATE` колонок состояния | Устройство обращается за сертификатом до привязки (организации нет) либо после привязки по коду до первого включения, а сам сертификат организацию не содержит (FR-13): контекста организации у выпуска нет. Роль читает четыре колонки реестра — сверить серийный номер заводского сертификата, статус `BLOCKED` и наличие организации (повторный выпуск привязанного запрещён, T-18c) — и пишет только реестр сертификатов; ни метаданных устройства, ни его изменения, ни кодов привязки. Рабочей роли реестр сертификатов недоступен вовсе: сертификат удостоверяет устройство, а не организацию | Набор изоляции, шаг 9 (`checkProvisioner`): под `alveola_provisioner` видны устройства обеих организаций и выполняются вставка и отметка отзыва сертификата; выборка `room`, изменение устройства, изменение `certificate_pem`, удаление сертификатов, чтение `device_claims` и `outbox` → отказ (42501); под рабочей ролью выборка из `devices.device_certificates` → отказ; запись и чтение `devices.device_crl` под ролью — разрешены, удаление — отказ, рабочей роли список недоступен (R1.1.5); выпуск, выкат, группа и состояние обновления под ролью — разрешены, изменение и удаление выпуска, удаление группы и состояния — отказ, рабочей роли таблицы обновления недоступны (R1.2.1) |
| И-11 | Последние отказы обработки показаний устройства в консоли поддержки (FR-34a, US-704; `SupportDeviceView.recentFailures`, R1.4.4) | `alveola_dlq_reader` | Таблица без RLS (И-7), граница — колоночные права: `GRANT SELECT (original_key, original_topic, failure_class, failed_at) ON platform.failed_messages`; индекс `failed_messages_key_idx (original_key, failed_at)` | Оператору, разбирающему обращение «устройство не передаёт показания», нужно видеть, ЧТО отказывало и когда, а не сами показания: ключ сообщения (идентификатор устройства либо «организация:устройство») связывает отказ с устройством, класс и момент — то, что показывает консоль. Полезная нагрузка (шифротекст показаний), текст ошибки, заголовки и организация роли не выданы; записи и удаления нет | Набор изоляции, шаг 9 (`checkDLQReader`): под ролью читаются ключ, топик, класс и момент; выборка `original_payload`, `failure_message`, `original_headers`, `tenant_id`, `*`, изменение, удаление, вставка и чтение `tenants.users` → отказ (42501); рабочей роли таблица недоступна |
| И-12 | Очистка опубликованных записей исходящих таблиц по сроку хранения — задание `outbox-cleanup` планировщика (R1.5.1; сверка R0.10.6, G6-04) | `alveola_outbox_cleaner` | Для каждой `<схема>.outbox` (функция `platform.grant_outbox_cleaner`, её вызывает и `platform.create_outbox`): `GRANT SELECT (id, published_at), DELETE`; `CREATE POLICY cleaner_read … FOR SELECT TO alveola_outbox_cleaner USING (published_at IS NOT NULL)` и `CREATE POLICY cleaner_delete … FOR DELETE TO alveola_outbox_cleaner USING (published_at IS NOT NULL)` | Задание работает по всем организациям сразу и без контекста организации: под общей политикой оно не видит ни строки, а рабочей роли удаление из исходящей таблицы не выдано вовсе. Роль отдельная, а не право публикатора (И-3): публикатор работает и в отдельных процессах, которым удаление не нужно. Роль видит и удаляет только **опубликованные** записи — неопубликованную ждёт публикатор; тело записи (`payload`, в теле `notifications.requested` — открытый адрес приглашённого) ей недоступно правами на колонки | Набор изоляции, шаг 9 (`checkOutboxCleaner`): под `alveola_outbox_cleaner` удаляются давно опубликованные записи обеих организаций, неопубликованная не видна и не удаляется; чтение `payload`, изменение и вставка записи, чтение `tenants.users`, удаление из `tenants.tenants` → отказ (42501) |
| И-13 | Удаление данных организации по заявке на удаление — шаги процесса `scheduler.data_deletion` (R1.5.3, FR-47) | `alveola_data_eraser` | Для `platform.failed_messages` и `audit.activity_log` (журнал действий организации, R2.7.1); таблицы схем `rules` и `runtime` с R2.5.4 — у И-19 и И-21, схем `tenants` и `profiles` с R2.5.6 — у И-25 и И-26 (роль осталась заданием планировщика по всем схемам): `GRANT SELECT (tenant_id), DELETE`; `CREATE POLICY eraser_read … FOR SELECT` и `CREATE POLICY eraser_delete … FOR DELETE TO alveola_data_eraser USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)`. Для каждой `<схема>.outbox` (функция `platform.grant_outbox_eraser`, её вызывает и `platform.create_outbox`): `GRANT SELECT (tenant_id, kind, published_at, locked_until), DELETE`, те же политики, у `eraser_delete` условие дополнено `AND (published_at IS NOT NULL OR (kind = 'RELATION' AND (locked_until IS NULL OR locked_until < now())))` | Шаг удаления работает с контекстом удаляемой организации (`InSystemTenantTx`): без контекста роль не видит ни строки, чужих строк не видит никогда. Роль отдельная от рабочей: рабочей роли удаление строк организации целиком (самой организации, пользователей, журнала доставок) не выдано. Права на колонки — только `tenant_id`: содержимое удаляемых строк роли недоступно. Неопубликованные доменные события роль видит, но не удаляет — шаг `outbox` ждёт их публикации (событие отвязки устройства обязано дойти до отзыва сертификата); неопубликованные записи отношений, не взятые публикатором, удаляет: опубликованные после шага `authz`, они вернули бы кортежи организации в движок, а при встроенном движке их не публикует никто. Журнал действий организации `audit.activity_log` — данные организации и удаляется вместе с ними в том же шаге `outbox` (шаг повторяется, пока есть неопубликованные события, а среди них бывают и события журнала). `tenants.data_requests`, `audit.audit_log`, `platform.tenant_keys` роли недоступны: заявка и журнал операторов сохраняются, ключи уничтожает отдельная роль (R1.5.4) | Набор изоляции, шаг 9 (`checkDataEraser`): с контекстом A удаляются ровно строки A каждой таблицы, из исходящей — опубликованные записи и свободные записи отношений A (неопубликованное событие и взятое публикатором отношение остаются); без контекста — ни одной строки; чтение содержимого, изменение, вставка, удаление из `platform.tenant_keys`, `tenants.data_requests`, `audit.audit_log` → отказ (42501) |
| И-14 | Уничтожение ключей организации — шаг `tenant_keys` саги удаления и `alveola data replay-deletions` после восстановления резервной копии (R1.5.4, FR-47a, US-707) | `alveola_key_shredder` | `GRANT SELECT (tenant_id, version), DELETE ON platform.tenant_keys`; `CREATE POLICY shredder_read … FOR SELECT` и `CREATE POLICY shredder_delete … FOR DELETE TO alveola_key_shredder USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)` | Рабочей роли изменение и удаление ключей не выдано (R0.8.1): уничтожение ключа необратимо делает нечитаемыми все шифротексты организации, в том числе в резервных копиях, и выполняется только этой ролью с контекстом удаляемой организации (`InSystemTenantTx`), в одной транзакции с записью `TENANT_KEYS_DESTROYED` в журнал аудита (`SET LOCAL ROLE alveola_audit_writer`, `pg.EnterAuditWriter`). Роль отдельная от И-13: удаление строк данных обратимо восстановлением копии, уничтожение ключа — нет, и запись в журнал аудита нужна только ему. Обёрнутых ключей (`wrapped_key`) роль не читает | Набор изоляции, шаг 9 (`checkKeyShredder`): с контекстом A удаляются ровно версии ключа A; без контекста — ни строки; чтение `wrapped_key`, изменение и вставка ключа, удаление из `tenants.users` и `tenants.data_requests`, вставка в `audit.audit_log` без переключения роли → отказ (42501) |
| И-15 | Очистка журнала действий организаций по сроку хранения — задание планировщика `activity-retention` (R2.7.1, FR-35a) | `alveola_activity_cleaner` | `GRANT USAGE ON SCHEMA audit`; `GRANT SELECT (activity_id, expires_at), DELETE ON audit.activity_log`; `CREATE POLICY cleaner_read … FOR SELECT` и `CREATE POLICY cleaner_delete … FOR DELETE TO alveola_activity_cleaner USING (expires_at <= now())` | Срок хранения записи журнала — срок истории тарифа организации — вычислен при записи и пересчитывается при смене тарифа (колонка `expires_at`), поэтому задание удаляет истёкшие записи всех организаций без контекста организации (`InSystemTx`) и без обращения к тарифу. Рабочей роли удаление записей журнала не выдано. Политика не пропускает действующую запись ни к чтению, ни к удалению даже без условия срока в запросе; содержимое записи (субъект, объект, организация) роли недоступно правами на колонки. Роль отдельная от И-12 и И-13: у них другие таблицы и другое условие | Набор изоляции, шаг 9 (`checkActivityCleaner`): видны и удаляются ровно истёкшие записи обеих организаций; действующие записи не видны и не удаляются по идентификатору; чтение `actor_id` и `tenant_id`, изменение, вставка, удаление из `audit.audit_log`, чтение `tenants.users` → отказ (42501); мутация `activity-cleaner-predicate` роняет шаг 9 |
| И-16 | Удаление данных организации в схеме `notifications` выделенным сервисом — `PurgeTenantData` (R2.5.1, FR-47, G1-43) | `alveola_notifications_eraser` | Те же пять таблиц и те же условия, что у `alveola_data_eraser` (И-13) в схеме `notifications`: политики `notifications_eraser_read` и `notifications_eraser_delete` `TO alveola_notifications_eraser`, `SELECT (tenant_id)`, `DELETE` | И-13 даёт доступ и к другим схемам: пользователь сервиса с такой ролью мог бы удалить данные чужого контекста. Своя роль сужает право до схемы сервиса; с R2.5.2 схема `notifications` снята с И-13, а роль монолита `alveola` входит в И-16, только пока `services.notifications` пусто (`migrate service-access`) | `TestStep9_*` (строка реестра И-16), `TestStep13_ServiceUser*` |
| И-17 | Публикация записей `ingestion.outbox` (событие `telemetry.validated`) выделенным сервисом Telemetry Ingestion (R2.5.3) | `alveola_ingestion_publisher` | Те же права и политики, что у `alveola_outbox_publisher` (И-3), но только на `ingestion.outbox`: `GRANT SELECT, UPDATE (published_at, locked_until, attempts, last_error)`; роль добавлена в политики `publisher_read` и `publisher_lease` этой таблицы | И-3 охватывает исходящие таблицы всех модулей: пользователь сервиса с ней читал бы события чужих контекстов. Своя роль сужает публикацию до таблицы конвейера. Очистка (И-12) и удаление по заявке (И-13) `ingestion.outbox` остаются у монолита: это задания планировщика по всем исходящим таблицам. Роль монолита `alveola` входит в И-17 с `SET` (реестр проверяется от его имени), но не использует её — у него И-3 | `TestStep9_*` (строка реестра И-17, `servicePublisherCheck`), `TestStep13_Ingestion*` |
| И-18 | Публикация записей `rules.outbox` (правила, тревоги, `rules.changed`) выделенным сервисом Monitoring & Rules (R2.5.4) | `alveola_rules_publisher` | Как И-17, но на `rules.outbox`: `GRANT SELECT, UPDATE (published_at, locked_until, attempts, last_error)`; роль добавлена в политики `publisher_read` и `publisher_lease` этой таблицы | Та же причина, что у И-17: И-3 открыла бы исходящие таблицы всех контекстов. Очистка (И-12) и удаление опубликованных записей по заявке (И-13) остаются у монолита. Роль монолита `alveola` входит в И-18 с `SET` | `TestStep9_*` (строка реестра И-18, `servicePublisherCheck`), `TestStep14_*` |
| И-19 | Удаление данных организации в схеме `rules` выделенным сервисом — `PurgeTenantData` (R2.5.4, FR-47) | `alveola_rules_eraser` | Те же условия, что у И-13, для `rules.{rules,alerts,rule_eval_state,device_sites}`: политики `rules_eraser_read` и `rules_eraser_delete` `TO alveola_rules_eraser`, `SELECT (tenant_id)`, `DELETE`. Политики И-13 на этих таблицах сняты | Как И-16: И-13 открыла бы сервису схемы других контекстов. Роль монолита `alveola` входит в И-19, пока `services.monitoring` пусто (`migrate service-access`) | `TestStep9_*` (строка реестра И-19, `schemaEraserCheck`) |
| И-20 | Публикация записей `runtime.outbox` (`device.status.changed`, события команд) выделенным сервисом Device Runtime (R2.5.4) | `alveola_runtime_publisher` | Как И-17, но на `runtime.outbox` | Как И-18 | `TestStep9_*` (строка реестра И-20, `servicePublisherCheck`), `TestStep14_*` |
| И-21 | Удаление команд организации — `PurgeTenantData` Device Runtime (R2.5.4, FR-47) | `alveola_runtime_eraser` | Те же условия, что у И-13, для `runtime.device_commands`: политики `runtime_eraser_read` и `runtime_eraser_delete` `TO alveola_runtime_eraser` | Как И-19; роль монолита `alveola` входит в И-21, пока `services.device_runtime` пусто | `TestStep9_*` (строка реестра И-21, `schemaEraserCheck`) |
| И-22 | Засев отметок недоставленных команд Device Runtime после утраты хранилища живости (R1.2.3, FR-19; с R2.5.5 — отдельно от И-8) | `alveola_runtime_seeder` | `FOR SELECT ON runtime.device_commands TO alveola_runtime_seeder USING (state = 'ACCEPTED')` плюс колоночный `GRANT SELECT (device_id, state, expires_at)` | Те же права, что были у И-8 на `runtime.device_commands`: роль Device Runtime больше не открывает схему `devices`. Роль монолита `alveola` входит в И-22, пока `services.device_runtime` пусто | TC-FR19-02: после утраты хранилища команда доставляется с первым признаком живости; `TestStep9_*` (строка реестра И-22, `checkRuntimeSeeder`): `tenant_id` и полезная нагрузка команд, их изменение и выборка `devices.devices` под ролью → отказ |
| И-23 | Публикация записей `devices.outbox` (`device.binding.changed`, `device.compromised`, отношения устройств) выделенным сервисом devices (R2.5.5) | `alveola_devices_publisher` | Как И-17, но на `devices.outbox` | Как И-18. Публикатор отношений устройств (`alveola outbox-publisher device`) берёт ту же роль | `TestStep9_*` (строка реестра И-23, `servicePublisherCheck`), `TestStep14_*` |
| И-24 | Публикация записей `tenants.outbox` (события организаций, участников, площадок и заявок, отношения организаций и площадок) выделенным сервисом tenant и его публикатором отношений (R2.5.6) | `alveola_tenants_publisher` | Как И-17, но на `tenants.outbox`. Сверка отношений (`outbox.PendingKeys`) читает неопубликованные ключи той же ролью публикатора таблицы, а не И-3 | Как И-18. Публикатор отношений организаций (`tenant outbox-publisher`, в образе монолита — `alveola outbox-publisher tenant`) берёт ту же роль; роль монолита `alveola` входит в И-24 с `SET` | `TestStep9_*` (строка реестра И-24, `servicePublisherCheck`), `TestStep14_*` |
| И-25 | Удаление данных организации в схеме `tenants` — `PurgeTenantData` сервиса tenant, части «площадки» и «организация» (R2.5.6, FR-47) | `alveola_tenants_eraser` | Те же условия, что у И-13, для `tenants.{tenants,users,invitations,sites,user_site_roles}`: политики `tenants_eraser_read` и `tenants_eraser_delete` `TO alveola_tenants_eraser`. Политики И-13 на этих таблицах сняты; `tenants.outbox` остаётся у И-13 и И-12 | Как И-19: И-13 открыла бы сервису схемы других контекстов. Роль монолита `alveola` входит в И-25, пока `services.tenant` пусто (`migrate service-access`) | `TestStep9_*` (строка реестра И-25, `schemaEraserCheck`) |
| И-26 | Удаление профилей и настроек корпоративного входа организации — `DeleteByTenant` сервиса identity (R2.5.6, FR-47) | `alveola_profiles_eraser` | Те же условия, что у И-13, для `profiles.{profiles,sso_configs}`: политики `profiles_eraser_read` и `profiles_eraser_delete` `TO alveola_profiles_eraser`. С И-13 снято и `USAGE` на схему `profiles`: исходящей таблицы в ней нет | Как И-25; роль монолита входит в И-26, пока `services.identity` пусто | `TestStep9_*` (строка реестра И-26, `schemaEraserCheck`) |

### 5.1 Что вынесено из реестра намеренно

- **Межсхемный `JOIN` `devices.devices × tenants.tenants`** для проверки
  статуса организации в конвейере приёма — исключён. После разделения
  сервисов на R2 такой запрос невозможен (разные владельцы схем и разные
  подключения), а до R2 он создавал бы зависимость, которую позже
  пришлось бы снимать. Взамен статус организации **денормализован** в
  `devices.devices.tenant_status` и обновляется потребителем события
  `tenant.status.changed` (строка И-4 включает эту колонку в `GRANT`).
- **Чтение правил из схемы `rules` сервисом Tenant Management** для
  подсчёта квоты — исключено решением Р-11: лимит отдаёт Tenant, считает
  Monitoring & Rules. Отчёт об использовании (FR-11) с R2.5.4 считает
  занятое правилами по своей проекции `tenants.rule_usage`, которую ведёт
  подписчик события `rules.changed`, а не чтением схемы `rules`.
- **Засев индекса обхода Device Runtime (И-8) из `devices.devices`** —
  межсхемное чтение R2.5.4 (пользователь `alveola_runtime` через
  `SET ROLE alveola_liveness_seeder`) снято в R2.5.5: привязанные
  устройства засев получает вызовом `ListBoundDevices` контракта Device
  Identity, а `alveola_runtime` переключается только на И-22.
- **Запись заданий в схему `scheduler` сторонними сервисами** — исключена:
  задание планируется самим Scheduler'ом по событию из outbox владельца
  (`13a-technology-stack.md`, раздел 5).

## 6. Как это проверяется

| Проверка | Где | Что делает |
|---|---|---|
| `TC-FR10-01` | Isolation, шаги 2–4 | Чтение устройства чужой организации → `404`; тело ответа совпадает с ответом для несуществующего устройства **при сравнении без полей `traceId` и `instance`** (они по определению различаются — см. примечание ниже); совпадают также набор заголовков, длина тела и время ответа (шаг 4) |
| Шаг 5 набора изоляции | Integration | Запрос с `app.tenant_id = tenant-A` не возвращает ни строки `tenant-B`; **ни одна** роль в базе, кроме суперпользователя кластера (у него атрибут есть всегда, и приложение под ним не работает) и предопределённых ролей `pg_*`, не имеет атрибута `BYPASSRLS` (проверяется запросом к `pg_roles`) |
| Шаг 6 набора изоляции | Integration | Шина: потребитель получает события только своего топика; организация события — организация производителя (модуль в транзакции организации A не может записать в исходящую таблицу событие от имени B — политика `WITH CHECK`, SQLSTATE 42501). На R0–R1 принципал шины — подписка; проверка правами сервисных принципалов Kafka — с R2.2.1 |
| Шаг 7 набора изоляции | Integration | Каждый слой проверяется отдельно, стендом, на котором остальные его не страхуют: Gateway — все операции с `{orgId}` при движке, считающем любого пользователя владельцем любой организации; движок авторизации — прямыми решениями над настоящими источниками ролей и принадлежности; SQL-предикат — в ClickHouse на перепривязанном устройстве (реестр, движок и RLS пропускают, в хранилище — показания прежнего владельца) |
| **Шаг 8 набора изоляции** | Integration | **Утечка контекста через пул.** После `InTenantTx(A)` на том же соединении выполняется запрос **без** `InTenantTx` — ожидается нуль строк **без ошибки**: ошибка разбора идентификатора (SQLSTATE 22P02) означает отсутствие `NULLIF` в политике и считается провалом, а не признаком «утечки нет». Тем же шагом — конкурентные запросы двух организаций через общий пул в течение N секунд (`13a-technology-stack.md`, раздел 3.5): ни один ответ не содержит строк чужой организации |
| Шаг 9 набора изоляции | Integration | Для каждой строки реестра раздела 5: служебная роль выполняет разрешённую операцию успешно и **любую** операцию за пределами своей политики или `GRANT` — с отказом |
| Шаг 13 набора изоляции | Integration | Пользователь базы выделенного сервиса (R2.5.1, G1-43): `NOINHERIT`, без `BYPASSRLS`; вне своей схемы — отказ СУБД по каждой таблице; чужую служебную роль включить нельзя (кроме И-7: запись отказа шины, R2.5.2); права на схему — у группы, у ролей монолита их нет, поэтому отзыв членства закрывает её целиком; журнал `platform.bus_deliveries` виден только по своим потребителям; RLS изолирует организации так же. Сервис Telemetry Ingestion (R2.5.3): вне таблицы `ingestion.outbox` и своих строк журнала доставок — ни одного права, переключение — только на И-17 и И-7. Сервисы Monitoring & Rules и Device Runtime (R2.5.4, шаг 14): схема модуля у группы сервиса целиком, у рабочей роли монолита на неё нет даже `USAGE`; переключение — на свои роли публикации и удаления (И-18 и И-19, И-20 и И-21) и И-7, у Device Runtime ещё И-22 (R2.5.5). Сервис devices (R2.5.5): схема `devices` у группы сервиса, переключение — на И-23, И-1, И-2, И-4, И-8, И-7 и роль выпуска сертификатов. Сервисы R2.5.6 (шаг 14): tenant — схема `tenants` и `platform.tenant_keys`, переключение на И-24, И-25, И-5, И-6, И-7; identity — схема `profiles` и ключи, И-26 и И-7; admin — схема `audit` и ключи, запись журнала операторов, И-9, И-14, И-7; планировщик — схема `scheduler`, И-12, И-13, И-15, И-7; Gateway — без схемы, только свои строки журнала доставок и И-7 |
| Мутационная проверка | CI, блокирует merge | Семнадцать мутаций: четырнадцать в четырёх точках шага 7 `10-test-strategy.md` и три в слое площадок (R1.3.10), каждая обязана уронить набор с признаком своей причины (`scripts/mutate-isolation.sh`). **Политика RLS** (восемь): (1) снятие `ENABLE ROW LEVEL SECURITY` в миграции; (2) снятие `FORCE`; (3) замена `NULLIF(current_setting(...), '')` на `current_setting(...)`; (4) расширение предиката служебной роли из реестра до `USING (true)` там, где он ограничен, — для строк И-1, И-5, И-8, И-15 (R2.7.1), а для И-4, ограниченной перечнем колонок, — расширение колоночного `GRANT` до всей таблицы. **SQL-предикат** (две): снятие `tenant_id` из запросов текущих показаний и истории ClickHouse. **Gateway** (одна): `tenantctx` не сверяет `{orgId}` маршрута с организацией субъекта. **Движок авторизации** (три): не сравнивается организация ресурса, не учитывается устройство вне организации, право организации выдаётся любой роли. **Слой площадок** (три, шаги 10–11): право площадки — по любой роли на любой площадке, а не по площадке ресурса; перечни Gateway не сужаются областью действия роли площадки; отбор получателей оповещения не учитывает область действия |

**Почему шаг 8 сформулирован именно так.** Мутация «заменить
`set_config(..., true)` на `set_config(..., false)`» уронить тест не
может: `InTenantTx` переустанавливает контекст в начале **каждой**
транзакции, поэтому следующий тенант просто перезапишет чужое значение
своим. Утечка обнаруживается только запросом, который идёт **в обход**
`InTenantTx` по соединению, уже использованному другой организацией, —
именно это и делает шаг 8 набора `10-test-strategy.md` (раздел 5,
дополнения v1.2); нумерация шагов в таблице выше совпадает с тем же
документом.

**Почему тело 404 сравнивается не побайтово.** Ответ формата RFC 9457
содержит `traceId` и `instance`, которые различаются между любыми двумя
запросами. Требование «побайтовое совпадение» невыполнимо буквально;
проверяемое свойство — совпадение полей `type`, `title`, `status`,
`detail` и **отсутствие** любых признаков существования объекта
(отличающийся `detail`, `Retry-After`, иной размер тела с точностью до
переменных полей). Это зафиксировано в `10a/13-error-mapper.puml`.

## 7. Граница применимости

Шаблон закрывает изоляцию **между организациями** и только её.
Разграничение по площадкам внутри организации (BR-28) на уровне RLS не
выражается: политика оперирует одним значением `tenant_id` на
транзакцию, тогда как перечень доступных площадок — величина переменной
длины, зависящая от пользователя.

Область действия применяется предикатом `site_id = ANY($1)` **после**
решения движка авторизации (`authorization-model.md`, раздел 3). Два
механизма не взаимозаменяемы и не дублируют друг друга:

| Механизм | Что защищает | Что будет при его отказе |
|---|---|---|
| RLS по `tenant_id` | Границу между организациями | Межорганизационная утечка — нарушение BR-4 |
| Движок авторизации | Границу между площадками внутри организации | Сотрудник видит объекты соседнего филиала — нарушение BR-28 |

Отказ от первого в пользу второго был бы ошибкой: RLS остаётся
страховкой на случай дефекта в синхронизации отношений, то есть
защищает ровно от отказа второго механизма.

Обратное тоже верно и потому вынесено явно: RLS **не** защищает от
ошибки в самом приложении, если оно установило контекст не той
организации. Источник `tenant_id` — единственный: claim токена,
разобранный middleware `tenantctx` Gateway (`10a/05-tenant-context.puml`).
Ни один сервис не принимает `tenant_id` из тела запроса или из параметра
пути без сверки с контекстом.
