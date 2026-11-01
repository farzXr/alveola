# R0.4 — Доступ и организации (EPIC-1, EPIC-2)

**Релиз:** [R0 — MVP / Walking Skeleton](../README.md)  
**Оглавление:** [../../README.md](../../README.md)

## Задачи этапа

Выполняются сверху вниз; столбец «Зависит от» перечисляет задачи, которые обязаны быть завершены раньше.

| ID | Задача | Результат | Зависит от | Трассировка |
|---|---|---|---|---|
| [R0.4.1](R0.4.1-keycloak-realms.md) | Keycloak: управляемая область для клиентов и отдельная — для сотрудников платформы с обязательным вторым фактором; импорт конфигурации из репозитория | Конфигурация областей воспроизводится из кода | — | NFR-SEC-4, Р-8 |
| [R0.4.2](R0.4.2-bff-session.md) | Gateway BFF: вход и выход, серверная сессия в Redis, токен в браузер не передаётся | US-103 принят | [R0.4.1](R0.4.1-keycloak-realms.md) | US-103, FR-2 |
| [R0.4.3](R0.4.3-registration.md) | Регистрация организации с подтверждением email; организация в `pending_verification`, затем пробный период | US-101 принят | [R0.4.2](R0.4.2-bff-session.md) | US-101, FR-1, FR-5 |
| [R0.4.4](R0.4.4-trial-period.md) | Пробный период: 14 дней, не более 5 устройств, срок хранения 14 дней; по истечении — «ожидает оплаты» (периодическое задание) | US-215 принят | [R0.4.3](R0.4.3-registration.md), [R0.2.11](../R0.2-platform/R0.2.11-jobs-river.md) | US-215, FR-42 |
| [R0.4.5](R0.4.5-password-reset.md) | Восстановление доступа средствами Keycloak; ответ не зависит от существования учётной записи | US-104 принят | [R0.4.1](R0.4.1-keycloak-realms.md) | US-104, FR-6 |
| [R0.4.6](R0.4.6-staff-mfa.md) | Второй фактор для сотрудников платформы: требование подтверждения вместо отказа, проверка возраста подтверждения | US-105 принят | [R0.4.1](R0.4.1-keycloak-realms.md), [R0.2.13](../R0.2-platform/R0.2.13-authn.md) | US-105, FR-4, FR-2a |
| [R0.4.7](R0.4.7-invitations.md) | Приглашение участника с ролью, активация по ссылке | US-201 принят; ресурс добавлен в набор изоляции | [R0.4.3](R0.4.3-registration.md) | US-201, FR-7, FR-8 |
| [R0.4.8](R0.4.8-member-management.md) | Изменение роли и исключение участника; новая роль действует со следующего запроса | US-211 принят | [R0.4.7](R0.4.7-invitations.md) | US-211, FR-49 |
| [R0.4.9](R0.4.9-last-owner-guard.md) | Запрет удаления или понижения последнего Owner | US-210 принят | [R0.4.8](R0.4.8-member-management.md) | US-210, FR-50 |
| [R0.4.10](R0.4.10-subscription-owner-only.md) | Раздел подписки доступен только Owner (чтение — пока без оплаты) | US-209 принят | [R0.4.7](R0.4.7-invitations.md) | US-209, FR-9 |
| [R0.4.11](R0.4.11-user-limit.md) | Лимит числа пользователей тарифа: отказ `429` с указанием предела; механизм общий для будущего лимита площадок | US-214 принят | [R0.4.7](R0.4.7-invitations.md) | US-214, FR-11a |
| [R0.4.12](R0.4.12-usage-display.md) | Отображение использования относительно лимитов и предупреждение на 80 % | US-202 принят | [R0.4.11](R0.4.11-user-limit.md) | US-202, FR-11, FR-12 (Should) |

## Контрольная точка и примечания

**КТ-R0.4:** вход и регистрация организации, участники с ролями и
пределы тарифа работают в процессе `serve`: истории US-101, US-103,
US-104, US-105, US-215, US-201, US-211, US-210, US-209, US-214 и US-202
приняты. С этого этапа любой запрос клиентского API проходит
аутентификацию (токен или сессия BFF), контекст организации с проверкой
её состояния и решение о доступе по роли из `tenants.users`; изменяющий —
ещё и ключ идемпотентности.

### Как убедиться, что КТ-R0.4 достигнута: автоматически

Предусловия: выполнены R0.4.1–R0.4.12, Docker запущен. Из корня
репозитория — тесты, которыми принимается каждая история (в том числе
внутри `make test-integration`):

| История | Тест | Пакет |
|---|---|---|
| US-101 регистрация организации | `TestServe_US101_Registration` | `./cmd/alveola/` (Keycloak, Mailpit) |
| US-103 вход и выход через BFF | `TestBFF_US103_LoginLogout` | `./internal/gateway/adapter/httpin/` |
| US-104 восстановление доступа | `TestServe_US104_PasswordReset` | `./cmd/alveola/` |
| US-105 второй фактор сотрудников | `TestStaff_US105_KeycloakMFA` | `./internal/gateway/app/staff/` |
| US-215 пробный период | `TestUS215_TrialPeriod` | `./internal/tenant/app/` |
| US-201 приглашение | `TestServe_US201_Invitation`, `TestUS201_InviteAndAccept` | `./cmd/alveola/`, `./internal/tenant/app/` |
| US-211 смена роли и исключение | `TestServe_US211_RoleChangeAndRemoval` | `./cmd/alveola/` |
| US-210 последний владелец | `TestServe_US210_LastOwner`, `TestLastOwner_ConcurrentDemotions` | `./cmd/alveola/`, `./internal/tenant/app/` |
| US-209 подписка только Owner | `TestServe_US209_SubscriptionOwnerOnly` | `./cmd/alveola/` |
| US-214 предел пользователей | `TestServe_US214_UserLimit`, `TestUS214_UserLimit` | `./cmd/alveola/`, `./internal/tenant/app/` |
| US-202 использование и 80 % | `TestServe_US202_UsageDisplay`, `TestUS202_UsageReport` | `./cmd/alveola/`, `./internal/tenant/app/` |

```sh
go test -race -count=1 -tags=integration \
  -run 'TestServe_US(101|104|201|209|210|211|214|202)' ./cmd/alveola/
go test -race -count=1 -tags=integration -run 'TestBFF_US103' ./internal/gateway/adapter/httpin/
go test -race -count=1 -tags=integration -run 'TestStaff_US105' ./internal/gateway/app/staff/
go test -race -count=1 -tags=integration \
  -run 'TestUS(215|201|211|210|214|202)|LastOwner_Concurrent|UserLimit_Concurrent' ./internal/tenant/app/
make test-isolation mutate-isolation   # таблицы users, invitations, profiles — в наборе изоляции
make test-contract                     # 19 операций этапа и R0.3.7 против alveola-api.yaml
```

Ожидается `ok` у каждого пакета и «все мутации убиты». Тесты с
testcontainers при перегруженном Docker иногда падают на старте
контейнера («context deadline exceeded» при ожидании готовности) — это
не дефект кода: повторить пакет отдельно или запустить
`go test -p 4 …`.

### Сквозной сценарий вручную (локальное окружение)

Терминал 1 — окружение и приложение; терминал 2 — веб-клиент (прокси
`/api` на `:8000`, им же браузер ходит на страницы входа):

```sh
cp .env.example .env
make up && make migrate
make run            # терминал 1: клиентский API :8000, консоль поддержки :8001
make web-dev        # терминал 2: http://localhost:5173
```

Почта всех писем — Mailpit `http://localhost:8025`; консоль Keycloak —
`http://localhost:8180`.

1. **US-103, US-101.** Владелец открывает
   `http://localhost:5173/api/v1/auth/login`, регистрируется на странице
   Keycloak (адрес `owner@example.test`) и возвращается с сессией. Из
   инструментов разработчика браузера (Application → Cookies) взять
   значения кук `__Host-sid` и `__Host-csrf` и объявить помощник:

   ```sh
   export SID=… CSRF=…
   api() { curl -s -H "Cookie: __Host-sid=$SID; __Host-csrf=$CSRF" -H "Origin: http://localhost:5173" \
     -H "X-CSRF-Token: $CSRF" -H "Idempotency-Key: $(uuidgen)" -H 'Content-Type: application/json' "$@"; }
   A=http://localhost:8000/api/v1
   api -X POST $A/organizations -d '{"name":"КТ-R0.4","ownerEmail":"owner@example.test"}' | jq   # 201, status pendingVerification
   api $A/me | jq .organizationId          # повторять, пока не появится (токен обновляется после регистрации)
   ORG=$(api $A/me | jq -r .organizationId)
   ```

   Письмо подтверждения адреса — в Mailpit; после перехода по ссылке
   `api $A/me | jq .emailVerified` — `true`, следующий запрос переводит
   организацию в пробный период.

2. **US-215, US-209 (владелец).**
   `api $A/organizations/$ORG/subscription | jq` — `"plan":"trial"`,
   `"status":"trial"`, `periodEnd` через 14 дней от `periodStart`.

3. **US-201.** `api -X POST $A/organizations/$ORG/invitations -d '{"email":"admin@example.test","role":"admin"}'`
   — 201. Ссылка из письма в Mailpit содержит токен
   (`…/invitations/<токен>`). Во втором окне браузера (приватном) войти
   через `/api/v1/auth/login`, зарегистрировавшись как
   `admin@example.test`, взять его куки в `SID2`, `CSRF2`, объявить
   `api2` так же и принять приглашение:
   `api2 -X POST $A/invitations/<токен>/accept | jq` — `"role":"admin"`.

4. **US-209 (Admin).** `api2 $A/organizations/$ORG/subscription` и
   `api2 -X PUT $A/organizations/$ORG/subscription -d '{"plan":"pro"}'` —
   оба 403 `forbidden`; у владельца тот же `PUT` — 404 (изменение подписки
   появится с оплатой, R3).

5. **US-214, US-202.** Пробный тариф — 3 пользователя, 5 устройств.
   Третье место — приглашением: `api -X POST $A/organizations/$ORG/invitations -d '{"email":"third@example.test"}'`
   — 201; четвёртое — 429:

   ```sh
   api -X POST $A/organizations/$ORG/invitations -d '{"email":"fourth@example.test"}' | jq
   # "type": ".../quota-exceeded", "quota": {"resource":"users","current":3,"limit":3}
   for i in 1 2 3 4; do go run ./cmd/alveola device register --tenant $ORG --serial KT-R04-$i; done
   api $A/organizations/$ORG/usage | jq '{deviceCount, deviceLimit, userCount, userLimit, warnings}'
   # warnings: devices 4/5 (exhausted false) и users 3/3 (exhausted true)
   ```

   Команде `device register` нужны переменные окружения из `.env`
   (`set -a; . ./.env; set +a`).

6. **US-210.** `api -X PATCH $A/organizations/$ORG/members/<id владельца> -d '{"role":"admin"}' | jq .detail`
   — 409 «последнего владельца нельзя исключить или понизить»
   (идентификатор владельца — `api $A/organizations/$ORG/members`).

7. **US-211.** Владелец понижает администратора:
   `api -X PATCH $A/organizations/$ORG/members/<id admin> -d '{"role":"viewer"}'`
   — 200; следующий запрос `api2 $A/me` — 401 (сессии участника
   завершены по событию), после повторного входа роль — `viewer`.
   Исключение: `api -X DELETE $A/organizations/$ORG/members/<id admin>` —
   204; в консоли Keycloak учётная запись `admin@example.test` отключена.

8. **US-104.** `curl -s -o /dev/null -w '%{http_code}\n' -X POST $A/auth/password-reset -H 'Content-Type: application/json' -d '{"email":"owner@example.test"}'`
   — 202, письмо в Mailpit; для несуществующего адреса — тоже 202 и
   письма нет.

9. **US-105.** `curl -s -o /dev/null -w '%{http_code}\n' http://localhost:8001/api/v1/support/organizations`
   — 401; токен сотрудника области `alveola-platform` без второго
   фактора — 401 с требованием повторной аутентификации. Вход сотрудника
   с OTP вручную требует приложения-аутентификатора; сквозная проверка —
   `TestStaff_US105_KeycloakMFA`.

10. **US-215 (истечение).** Перевод в «ожидает оплаты» выполняет
    периодическое задание раз в час:

    ```sh
    docker compose -f deploy/compose/docker-compose.yml exec postgres \
      psql -U postgres -d alveola -c "UPDATE tenants.tenants SET trial_ends_at = now() - interval '1 minute' WHERE tenant_id = '$ORG'"
    ```

    после ближайшего запуска задания (или перезапуска `make run` —
    лидер ставит задание при старте) подписка — `"status":"pendingPayment"`,
    приём показаний продолжается, регистрация устройства отклоняется.

### Примечания для следующих этапов

- Пределы тарифа: общий механизм — `quota.Service.check` (блокировка
  ресурса организации в транзакции создания, предел из
  `PlanCatalog.For`, отказ `quota.Exceeded` → 429 `quota-exceeded` с
  полем `quota`). Площадки (R1.3.5) добавляют `CountSites` и `CheckSite`;
  устройства (R0.5.2) считает Device Identity и отвечает
  `apperr.OverQuota(apperr.Quota{Resource: "devices", …})`.
- Порт `tenantport.Tenant`: `GetSubscription` (R0.4.10),
  `GetUsageReport` (R0.4.12); порт `deviceport.DeviceRegistry`:
  `CountDevices` (R0.4.12).
- Изменяющие операции подписки до R3: проверка права
  `manage_billing`, затем 404 (00-conventions.md, раздел 14).
- Письмо Owner при 80 % предела (14-pricing-model.md, раздел 4) не
  отправляется: в `SystemTemplate` нет шаблона — передано в R0.10.6.
