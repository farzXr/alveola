# Программные интерфейсы



**Статус: определено.** Контракты спроектированы и лежат в Фазе B:

| Артефакт | Файл |
|---|---|
| Сквозные соглашения (версионирование, ошибки, пагинация, идемпотентность, rate limiting, коды 401/403/404/429) | `docs/phases/phase-b-requirements-and-contracts/05-api-contracts-overview.md` |
| Публичный REST API (OpenAPI 3.1) | `docs/phases/phase-b-requirements-and-contracts/api/alveola-api.yaml` |
| Общие типы и перечисления (gRPC) | `.../proto/alveola/common/v1/common.proto` |
| Identity & Access | `.../proto/alveola/identity/v1/identity.proto` |
| Tenant Management | `.../proto/alveola/tenant/v1/tenant.proto` |
| Device Provisioning и Device Identity | `.../proto/alveola/deviceidentity/v1/device_identity.proto` |
| Device Runtime | `.../proto/alveola/deviceruntime/v1/device_runtime.proto` |
| Monitoring & Rules | `.../proto/alveola/monitoringrules/v1/monitoring_rules.proto` |
| Telemetry Aggregation | `.../proto/alveola/aggregation/v1/aggregation.proto` |
| Notifications | `.../proto/alveola/notifications/v1/notifications.proto` |
| Platform Administration & Audit | `.../proto/alveola/admin/v1/admin.proto` |
| Контракты событий (Avro) и модель данных | `.../06-data-contracts.md` |

### Логические интерфейсы между компонентами

Зафиксированы на уровне C4 (`docs/diagrams/09-c4-container/09a-business-layer.puml`):

| Клиент | Сервис | Протокол | Назначение |
|---|---|---|---|
| Веб-приложение (в том числе в режиме установки) и мобильное приложение | API Gateway | REST по OpenAPI 3.1 / HTTPS | Единая точка входа для клиентов (решение Р-1) |
| Gateway | Провайдер идентификации платформы | OIDC / HTTPS | Обмен кода на токен, ключи проверки подписи, завершение сессии |
| Провайдер идентификации платформы | Корпоративный провайдер клиента | SAML / OIDC | Федерация через брокеринг (FR-3) |
| Gateway | Движок авторизации | gRPC | Решение о доступе к ресурсу с учётом площадки **и роли уровня организации** (BR-28) |
| Gateway | Identity & Access | gRPC | Профиль, права субъекта на свои данные, настройка федерации. **Роли внутри организации здесь не хранятся** — ими владеет Tenant Management |
| Gateway | Tenant Management | gRPC | Организация, тариф, лимиты, подписка, площадки и роли на них, права субъекта данных |
| Gateway | Device Identity / Provisioning | gRPC | Управление устройствами, привязка по коду, отзыв сертификата |
| Gateway | Monitoring & Rules | gRPC | Пороговые правила, тревоги, подтверждение тревог |
| Gateway | Notifications | gRPC | Журнал доставки, каналы и предпочтения |
| Gateway | Platform Admin & Audit | gRPC (mTLS) | Административные операции |
| Telemetry Ingestion | Device Identity | gRPC | `ResolveDevice` — разрешение `tenant_id` на каждое сообщение |
| Monitoring & Rules | Tenant Management | gRPC | Лимит правил на устройство, проверка площадки при создании правила площадки |
| Device Identity | Tenant Management | gRPC | Состояние организации и предел устройств тарифа при привязке (`GetTenant`, `GetPlanLimits`; занятое Device Identity считает сама, решение Р-11), проверка площадки при закреплении устройства |
| Tenant Management | Device Identity, Monitoring & Rules | gRPC | Занятое устройствами и правилами для отчёта об использовании (`CountDevices`, `CountRules`; FR-11) |
| Notifications | Движок авторизации | gRPC | Отбор получателей по области действия (FR-58) |
| Устройство | Device Provisioning | HTTPS/mTLS | Bootstrap и ротация сертификата |
| Устройство | MQTT Broker Cluster | MQTT/TLS | Телеметрия, команды |

### Ключевые соглашения, влияющие на архитектуру

1. **Идентификатор организации в каждом вызове.** Обязателен в
   метаданных (`x-tenant-id`) даже при наличии в теле — двойная проверка
   на границе сервиса. **Полный закрытый перечень исключений — семнадцать
   методов**, приведён в `05-api-contracts-overview.md`, раздел 3.2
   (семнадцатый — `IdentityService.RequestPasswordReset`, R0.4.5).
   Прежняя редакция называла три метода, тогда как без контекста
   вызывались шестнадцать: для каждого необъявленного это означало либо
   необъявленное исключение в сетевой политике, либо необъявленный
   служебный доступ к базе данных.
2. **404 вместо 403 за пределами области действия.** Критерий —
   вхождение ресурса в область действия пользователя, а не
   принадлежность организации: `404`/`NOT_FOUND` отдаётся и для чужой
   организации, и для недоступной площадки внутри своей.
   `403`/`PERMISSION_DENIED` применяется только к ресурсам **в
   области действия**, при нехватке прав роли
   (`05-api-contracts-overview.md`, раздел 2.6; `10-role-policy.md`).
3. **Роли уровня площадки не помещаются в JWT.** Они изменчивы и
   многочисленны, а токен кэшируется клиентом до истечения срока —
   claim создал бы окно, в котором отозванный доступ продолжает
   действовать. Роли уровня организации в токене тоже нет: её
   проверяет движок авторизации на каждый запрос (на R0 — по
   `tenants.users`), а для отображения клиент получает её полем
   `orgRole` ответа `GET /me`
   (`05-api-contracts-overview.md`, раздел 2.5); область действия
   разрешается на каждый запрос движком авторизации.
4. **Единственный владелец `alert_id`.** Идентификатор тревоги
   присваивается Monitoring & Rules; Notifications получает его на вход
   и не создаёт собственный.
5. **Идемпотентность обязательна** для всех создающих `POST` и операций
   смены состояния.

---

**История изменений** обзорного слоя ведётся в одном месте —
[`README.md`](README.md), раздел «Лист регистрации изменений»: документы
слоя правятся согласованно, и отдельные листы изменений расходились бы
между собой.
