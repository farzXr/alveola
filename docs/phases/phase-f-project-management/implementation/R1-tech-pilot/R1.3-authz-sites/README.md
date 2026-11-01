# R1.3 — Движок авторизации и площадки (EPIC-2)

**Релиз:** [R1 — завершение технического пилота](../README.md)  
**Оглавление:** [../../README.md](../../README.md)

Сначала движок, затем площадки: площадки — первый потребитель проверки
прав с областью действия, и вводить их на библиотечной реализации
значило бы переделывать проверку дважды.

## Задачи этапа

Выполняются сверху вниз; столбец «Зависит от» перечисляет задачи, которые обязаны быть завершены раньше.

| ID | Задача | Результат | Зависит от | Трассировка |
|---|---|---|---|---|
| [R1.3.1](R1.3.1-permify-deploy.md) | Развернуть Permify отдельным экземпляром; схема отношений по `authorization-model.md` | Схема загружена; проверки отвечают | — | NFR-SEC-7, R-13 |
| [R1.3.2](R1.3.2-outbox-publishers.md) | `tenant-outbox-publisher` и `device-outbox-publisher` — единственные писатели отношений | Отношения синхронизируются из outbox | [R1.3.1](R1.3.1-permify-deploy.md) | R-4 |
| [R1.3.3](R1.3.3-permify-adapter.md) | Адаптер Permify для порта `platform/authz`: кэш положительных решений, fail-closed с ответом `503`, а не `403` | Замена адаптера без изменения вызывающего кода | [R1.3.2](R1.3.2-outbox-publishers.md) | R-7, NFR-SEC-7 |
| [R1.3.4](R1.3.4-authz-drift-metric.md) | Метрика расхождения домена и движка; сужение прав при расхождении | Шаг 12 набора изоляции проходит | [R1.3.3](R1.3.3-permify-adapter.md) | R-4 |
| [R1.3.5](R1.3.5-sites.md) | Площадки: создание, переименование, удаление с проверкой ссылок; закрепление устройств; лимит площадок механизмом R0.4.11 | US-206 принят | [R1.3.3](R1.3.3-permify-adapter.md) | US-206, FR-53, FR-54, FR-59, FR-11a |
| [R1.3.6](R1.3.6-site-roles.md) | Роли на площадках, объединение прав организации и площадки; Owner только на уровне организации; права выдаёт `organization.administer` | US-207 и US-208 приняты | [R1.3.5](R1.3.5-sites.md) | US-207, US-208, FR-55, FR-56, FR-60, FR-10a, FR-51, Р-5 |
| [R1.3.7](R1.3.7-site-inheritance.md) | Наследование площадки правилами, тревогами и журналом доставки | Сущности фильтруются областью действия | [R1.3.6](R1.3.6-site-roles.md) | FR-57 |
| [R1.3.8](R1.3.8-scoped-dashboard.md) | Дашборд в пределах области действия; нераспределённые устройства скрыты | US-904 принят | [R1.3.7](R1.3.7-site-inheritance.md) | US-904, FR-10a |
| [R1.3.9](R1.3.9-scoped-recipients.md) | Отбор получателей оповещений по области действия; деградация при недоступности движка — получатели с ролями уровня организации | US-605 принят | [R1.3.7](R1.3.7-site-inheritance.md) | US-605, FR-58, R-7 |
| [R1.3.10](R1.3.10-isolation-sites.md) | Набор изоляции: шаги 10–12 `10-test-strategy.md`, раздел 5 | Шаг 12 конвейера покрывает площадки | [R1.3.9](R1.3.9-scoped-recipients.md) | NFR-SEC-2, FR-51 |
| [R1.3.11](R1.3.11-api-rate-limit.md) | Ограничение частоты клиентского API по организации (предел из тарифа) и анонимных путей по адресу и подсети /24 — прослойка `ratelimit` Gateway, заголовки `X-RateLimit-*`, суточные пределы дорогих операций | Превышение предела организации, анонимного пути или дорогой операции отвечает `429` с `Retry-After`; предел организации берётся из тарифа | — | `05-api-contracts-overview.md`, раздел 2.11; `14-pricing-model.md`, раздел 2 |
| [R1.3.12](R1.3.12-sites-web-ui.md) | Веб-клиент: экраны площадок (создание, переименование, удаление с перечнем ссылок), закрепление устройств за площадками, роли участников на площадках, участник без роли организации, фильтры журналов тревог и доставки по площадкам, скрытие действий по эффективным правам | Сценарии US-206, US-207, US-208, US-904 проходят в браузере; пользователь с ролью только на площадке видит и может только своё | [R1.3.6](R1.3.6-site-roles.md), [R1.3.8](R1.3.8-scoped-dashboard.md), [R1.3.9](R1.3.9-scoped-recipients.md) | US-206, US-207, US-208, US-904, FR-53, FR-54, FR-55, FR-59, FR-10a |

## Контрольная точка и примечания

**КТ-R1.3:** решения о доступе принимает отдельный движок авторизации
(Permify, R1.3.1–R1.3.4), а разграничение по площадкам внутри организации
действует сквозным образом — в карточках, перечнях, журналах и рассылке
оповещений: пользователь с ролью только на площадке «Корпус А» не видит
и не получает ничего о «Корпусе Б» и о нераспределённых устройствах.

Сквозь этап держатся три свойства: (1) отношения пишутся только через
outbox модуля-владельца и сверяются с источником истины (R-4); (2)
отказ движка — `503`, а не `403`/`404`, а для рассылки — деградация к
ролям уровня организации (R-7); (3) ресурс вне области действия — `404`,
неотличимый от несуществующего (FR-51).

Ограничения R1 (записаны в задачах): правил уровня площадки (FR-21c) в R1
нет; приглашения сразу с перечнем площадок (FR-8) нет — роль организации
снимается после приглашения (`none`, R1.3.6); экраны площадок, ролей на
площадках и отбора по площадкам в веб-клиенте — задача R1.3.12,
добавленная в этап после обнаружения пробела плана; свои каналы
оповещений пользователю только с ролями на площадках сервер не отдаёт
(`organization.view`, R0.8.1 — раздел скрыт, R1.3.12); `prod` на движок
Permify не переключён (`authz.engine` — R1.3.3).

### Как убедиться, что КТ-R1.3 достигнута: автоматически

Предусловия: выполнены R1.3.1–R1.3.11, Docker запущен. Полный набор —
`make test-integration`, `make test-isolation`, `make mutate-isolation`,
`make test-contract`, `make lint-alerts`; точечно:

| Свойство | Тест | Пакет |
|---|---|---|
| Схема Permify = модель авторизации; матрица раздела 5 одинакова на встроенной реализации и Permify | `TestSchema_MatchesAuthorizationModel`, `TestMatrix_SameOnBothImplementations`, `TestSubjects_SameOnBothImplementations` | `./internal/platform/authz/permify/` |
| Отношения — только через outbox, публикаторы переносят их в движок | `TestRun_OutboxPublishersSyncRelations`, `TestSink_AppliesRelationsInKeyOrder` | `./cmd/alveola/`, `./internal/platform/authz/permify/outboxsink/` |
| Движок решает за Gateway; отказ — `503`; отзыв роли действует после сброса кэша | `TestServe_PermifyEngineDecides`, `TestServe_PermifyDownIs503` | `./cmd/alveola/` |
| **US-206:** площадки, закрепление, отказ удаления с перечнем | `TestServe_US206_SitesWithDevices` | `./cmd/alveola/` |
| **US-207, US-208:** роль на площадке, `404` неотличимый от несуществующего, `403` при роли только для чтения | `TestServe_US207_US208_SiteRoles` | `./cmd/alveola/` |
| **FR-57:** правила, тревоги и журнал доставки наследуют площадку устройства | `TestServe_FR57_RulesInheritDeviceSite`, `TestMonitoring_SiteChangeMovesOpenAlertsAndRules` | `./cmd/alveola/`, `./internal/monitoring/adapter/bus/` |
| **US-904:** дашборд в пределах области действия, нераспределённые скрыты | `TestServe_US904_ScopedDashboard` | `./cmd/alveola/` |
| **US-605:** оповещения по области действия; деградация при отказе движка | `TestServe_US605_RecipientsByScope`, `TestSelect_EngineDownDegradesToOrgRoles` | `./cmd/alveola/`, `./internal/notification/app/recipients/` |
| Набор изоляции, шаги 10–12; мутации слоя площадок | `TestStep10_SiteIsolationWithinTenant`, `TestStep11_DeliveryChannelRespectsSiteScope`, `TestStep12_DomainEngineDriftNarrowsAccess`; `make mutate-isolation` | `./test/isolation/` |
| Ограничение частоты по тарифу, анонимных путей и дорогих операций; окно отзыва прав | `TestServe_RateLimits`, `TestCached_RevocationWindow`; `make lint-alerts` (`AL-AUTHZ-REVOKE`) | `./cmd/alveola/`, `./internal/gateway/adapter/cache/` |
| Веб-клиент: площадки, роли на площадках, закрепление, отбор журналов, кнопки по праву на площадку ресурса (US-206, US-207, US-208, US-904) | `SitesPage.test.tsx`, `SitePage.test.tsx`, `DevicesPage.test.tsx`, `RulesPage.test.tsx` (US-208), `DashboardPage.test.tsx` (US-904), `permissions.test.ts`; `make web-test` | `apps/web/src/` |

```sh
go test -tags=integration -count=1 -v -run 'TestServe_(US206|US207|FR57|US904|US605|PermifyEngineDecides|RateLimits)' ./cmd/alveola/
go test -tags=isolation -count=1 -v -run 'TestStep1[012]' ./test/isolation/
```

### Как убедиться, что КТ-R1.3 достигнута: сквозной сценарий вручную (staging)

Предусловия: staging развёрнут с R1.3.1–R1.3.11 (`deploy/staging/install.sh`
до образа: секреты Permify и публикаторов, R1.3.1–R1.3.2), `authz.engine:
permify` (values-staging), два устройства-образца или симулятор
`test/devicesim`.

1. Владелец организации на тарифе Pro (или с расширением предела
   площадок) создаёт площадки «Корпус А» и «Корпус Б»
   (`POST /api/v1/organizations/{orgId}/sites`) и закрепляет за ними по
   устройству (`PUT …/devices/{deviceId}/site`); третье устройство
   оставляет нераспределённым.
2. Приглашает инженера (`POST …/invitations`), инженер принимает
   приглашение; владелец снимает с него роль организации
   (`PATCH …/members/{userId}` `{"role":"none"}`) и выдаёт роль Operator на
   «Корпус А» (`PUT …/sites/{siteA}/members/{userId}` `{"role":"operator"}`).
   В Permify появляется `site:<A>#operator@user:<id>`
   (`POST <permify>/v1/tenants/t1/data/relationships/read`).
3. Инженер в течение 30 секунд видит устройство корпуса А
   (`GET …/devices/{deviceA}` — `200`), а устройство корпуса Б и
   нераспределённое — `404` с тем же телом, что у случайного
   идентификатора; `GET …/devices` и `GET …/sites` — только корпус А;
   `GET /api/v1/me` — `siteGrants` с «Корпус А».
4. Показание выше порога правила на устройстве корпуса Б: письмо о
   тревоге получает владелец, инженер — нет; в журнале доставки
   (`GET …/notifications/log` владельцем) записи для инженера нет.
5. Владелец отзывает роль (`DELETE …/sites/{siteA}/members/{userId}`):
   не позже чем через 30 секунд инженер получает `404` на устройство
   корпуса А; на дашборде Grafana —
   `histogram_quantile(0.95, sum by (le)(rate(alveola_authz_revocation_effective_seconds_bucket[30m])))`
   не выше 30 с.
6. Ручная правка в Permify (удаление `site:<B>#organization`) в течение
   15 минут исправляется сверкой: `alveola_outbox_drift_total{check="authz_relation"}`
   растёт, срабатывает `AL-AUTHZ-DRIFT`, кортеж восстановлен.
7. Больше 50 запросов в секунду от пробной организации — ответы `429`
   `rate-limited` с `Retry-After`; разрешённые ответы несут
   `X-RateLimit-Limit`.
