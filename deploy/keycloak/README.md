# deploy/keycloak

Области (realm) Keycloak платформы (R0.4.1; `13a-technology-stack.md`,
раздел 6.1; решение Р-8). Файлы импортируются при старте Keycloak с
`--import-realm`: каждый `*.json` каталога — одна область; область,
которая уже есть в базе Keycloak, при импорте пропускается
(`IGNORE_EXISTING`). Файлы, отличные от `*.json` (этот README),
Keycloak пропускает.

| Где | Как попадают файлы |
|---|---|
| dev (`deploy/compose`) | каталог смонтирован в `/opt/keycloak/data/import`; база встроенная и живёт до `make down` |
| тесты (`testkit.Keycloak`) | файлы копируются в контейнер; секреты клиентов — свои, тестовые |
| staging (`deploy/staging/keycloak.yaml`) | ConfigMap `keycloak-realms`, который создаёт `install.sh` |

Тема входа `themes/alveola` (R1.8.6) монтируется в
`/opt/keycloak/themes/alveola`: в dev — каталогом, в тестах — копией
файлов, в staging и prod — ConfigMap `keycloak-theme` (`install.sh`).
Каталог `themes` импорт областей не читает.

## Области

**`alveola`** — управляемая область пользователей организаций (один
realm на всех клиентов, с брокерингом корпоративных IdP с R1/R3):

- самостоятельная регистрация (`registrationAllowed`) — пароль
  пользователь вводит только на странице Keycloak (NFR-SEC-4, FR-2);
  вход не блокируется до подтверждения адреса (`verifyEmail: false`):
  письмо подтверждения запрашивает платформа после регистрации
  организации, а организация остаётся в `PENDING_VERIFICATION` до
  подтверждения (FR-5, R0.4.3);
- восстановление доступа средствами Keycloak (`resetPasswordAllowed`,
  FR-6, R0.4.5);
- политика паролей: не короче 12 символов, не совпадает с именем и
  адресом, история трёх последних, хеш Argon2id (NFR-SEC-4: требование к
  стойкости хеширования предъявляется к конфигурации IdP);
- защита от перебора: временная блокировка после 5 неудач подряд, с
  нарастающей паузой до 15 минут;
- атрибут учётной записи `tenant_id` (декларативный профиль): видит и
  меняет только администратор — пользователь не может назначить себе
  организацию. Его выставляет платформа через административный API при
  регистрации организации (R0.4.3); преобразователь клиента `alveola-bff`
  выпускает его утверждением `tenant_id` токена;
- клиенты: `alveola-bff` — конфиденциальный, поток кода с PKCE (S256),
  адреса возврата `<источник>/api/v1/auth/callback` и
  `<источник>/api/v1/auth/login` (переход после подтверждения адреса),
  прямой выдачи по паролю нет; `alveola-mobile` (R2.7.2) — публичный
  клиент мобильного приложения (RFC 8252): поток кода с PKCE (S256) в
  системном браузере, без секрета, единственный адрес возврата и выхода
  — схема приложения `ru.alveola.mobile:/oauth2redirect`, прямой выдачи
  по паролю нет; те же преобразователи `tenant_id` и `identity_provider`,
  что у `alveola-bff`, и адресат `alveola-bff` в токене доступа — сервер
  проверяет `aud` по `oidc.client_id`, и токен приложения принимается
  тем же проверяющим, что токен сессии BFF; `alveola-admin` — сервисная учётная
  запись административного API с ролями `manage-users` и `view-users`
  области (10g/04: не `realm-admin` — им можно ослабить политику
  паролей), с R1.8.3 — и `manage-identity-providers`,
  `view-identity-providers`: регистрация корпоративных провайдеров
  организаций (потоки входа и политику паролей эти роли не меняют);
- федерация корпоративных провайдеров (R1.8.3): провайдер организации
  регистрирует платформа (`PUT /organizations/{orgId}/sso`), в файле
  провайдеров нет. Псевдоним — `sso-<tenant_id>`, провайдер скрыт со
  страницы входа (его выбирает `kc_idp_hint`), первый вход — поток
  `first broker login` без автоматического связывания по адресу,
  преобразователи — закрытый перечень: фиксированный `tenant_id`
  организации и у SAML почта, имя, фамилия. Преобразователь клиента
  `alveola-bff` `identity_provider` (заметка сессии) выпускает псевдоним
  провайдера входа утверждением токена доступа — по нему Gateway
  допускает федерированный вход.

**`alveola-platform`** — сотрудники платформы (отдельная область:
преобразователь федерированного IdP клиента не может выставить
`platform:support`, `08-threat-model…`, раздел 1.3):

- регистрации и самостоятельного восстановления доступа нет —
  учётные записи заводит администратор платформы;
- второй фактор обязателен: новому сотруднику назначается настройка
  одноразового кода (TOTP, `CONFIGURE_TOTP` по умолчанию), поток входа
  `staff browser` — пароль (уровень `pwd`) и код (уровень `mfa`);
- `acr.loa.map = {"pwd":1,"mfa":2}`: токен после второго фактора несёт
  `acr = "mfa"` — значение `authn.ACRMFA`; у клиента `alveola-support`
  минимальный уровень `mfa`, то есть токена без второго фактора этот
  клиент не получает вовсе;
- уровень `mfa` действует 15 минут (`loa-max-age = 900`), затем
  Keycloak спрашивает код снова — та же давность, что у
  `authn.StaffPolicy` (FR-2a);
- `amr` — методы входа (`pwd`, `otp`) по ссылкам аутентификаторов
  потока (`default.reference.value`) с той же давностью, что у уровней:
  `pwd` — 8 часов, `otp` — 15 минут (`default.reference.maxAge`; без
  неё Keycloak включает метод в `amr`, только если токен выпущен в ту же
  секунду, что и вход); `auth_time` — в токене доступа (клиентская
  область `basic`);
- роль области `platform:support`.

## Тема входа и сроки журналов (R1.8.6)

- Тема `alveola` (`themes/alveola/login`) наследует `keycloak.v2` и
  добавляет в подвал карточки входа ссылку «Политика обработки
  персональных данных» на `https://alveola.ru/privacy` (свойство
  `privacyPolicyUrl` темы; тот же адрес — в веб-клиенте,
  `apps/web/src/privacy.ts`). Ссылка есть на страницах входа,
  регистрации и восстановления доступа области `alveola` — там, где
  пользователь вводит персональные данные (152-ФЗ, ст. 18.1, ч. 2).
  Область `alveola-platform` остаётся на стандартной теме: её учётные
  записи заводит администратор платформы.
- Журналы входа (`eventsExpiration`) и действий администраторов
  (атрибут области `adminEventsExpiration`) обеих областей хранятся
  90 суток (7 776 000 с) — срок журналов безопасности и входа политики
  обработки ПДн (`R1.8.4`, П-6). Keycloak удаляет записи старше срока
  сам.

## Подстановки

Значения, различающиеся по окружениям, заданы подстановками
`${ПЕРЕМЕННАЯ:умолчание}`: Keycloak заменяет их значениями переменных
окружения своего процесса при импорте. Умолчания — значения dev.

| Переменная | Что задаёт | dev | staging |
|---|---|---|---|
| `KC_SMTP_HOST`, `KC_SMTP_PORT`, `KC_SMTP_FROM` | SMTP писем областей | Mailpit | Mailpit staging |
| `KC_SMTP_AUTH`, `KC_SMTP_USER`, `KC_SMTP_PASSWORD`, `KC_SMTP_STARTTLS` | Вход и STARTTLS почтового релея (R0.10.5) | `false`, пусто | `false` (Mailpit); prod — `true`, вход из секрета `smtp` (`deploy/prod`) |
| `KC_BFF_CLIENT_SECRET` | секрет `alveola-bff` (= `oidc.client_secret`) | `.env` | Secret `keycloak-clients` |
| `KC_SUPPORT_CLIENT_SECRET` | секрет `alveola-support` (= `oidc.platform_client_secret`, вход в консоль поддержки через BFF — R1.4.1) | `.env` | то же |
| `KC_ADMIN_CLIENT_SECRET` | секрет `alveola-admin` (= `keycloak_admin.client_secret`) | `.env` | то же |
| `KC_BFF_WEB_ORIGIN` | источник веб-клиента: адреса возврата и Web Origins `alveola-bff` | `http://localhost:5173` | `https://api.staging.alveola.ru` |
| `KC_SUPPORT_ORIGIN` | источник консоли поддержки: адреса возврата и Web Origins `alveola-support` (R1.4.1) | `http://localhost:8001` | то же умолчание: консоль открывается через `kubectl port-forward svc/alveola 8001:8001` и наружу не публикуется (T-71) |

## Изменение области

Файл — источник истины, но импорт не обновляет уже существующую
область. В dev после правки файла: `make down && make up`. В staging и
prod область меняется частичным импортом в административной консоли
(«Realm settings → Action → Partial import») тем же файлом либо правкой
вручную с последующим обновлением файла (R1.8.3: роли
`manage-identity-providers` и `view-identity-providers` сервисной учётной
записи `alveola-admin` — «Clients → alveola-admin → Service account
roles», преобразователь `identity_provider` клиента `alveola-bff` —
«Clients → alveola-bff → Client scopes → dedicated → Add mapper → By
configuration → User Session Note»; R2.7.2: клиент `alveola-mobile` —
частичным импортом с выбором «Clients», политика «Skip» для
существующих) — расхождение файла и области
обнаруживает экспорт (`kc.sh export --realm <имя>`) и сравнение.

Для R1.8.6 (тема входа и сроки журналов) в уже развёрнутой области —
после `install.sh` (ConfigMap `keycloak-theme` и том пода):

```bash
kubectl -n identity exec -it deploy/keycloak -- bash -c '
  K=/opt/keycloak/bin/kcadm.sh; C="--config /tmp/kcadm.config"
  $K config credentials $C --server http://localhost:8080 --realm master \
    --user "$KC_BOOTSTRAP_ADMIN_USERNAME" --password "$KC_BOOTSTRAP_ADMIN_PASSWORD"
  $K update realms/alveola $C -s loginTheme=alveola -s eventsExpiration=7776000 \
    -s attributes.adminEventsExpiration=7776000
  $K update realms/alveola-platform $C -s eventsExpiration=7776000 \
    -s attributes.adminEventsExpiration=7776000
  rm -f /tmp/kcadm.config'
```
