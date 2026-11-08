# Сквозные соглашения реализации

Документ фиксирует всё, что используется более чем в одной задаче:
раскладку, имена, версии, форматы. Задачи на него ссылаются и его не
повторяют. Если задача и этот документ расходятся, нормативен этот
документ, а расхождение — дефект задачи.

Соглашения выводятся из документов комплекта и не противоречат им.
Источник указан там, где правило взято оттуда; правила без источника
введены здесь, потому что комплект их не задавал.

---

## 1. Где лежит код

Код размещается в **корне репозитория** (`diplom/`), рядом с `docs/`.
Модуль Go уже объявлен: `go.mod: module alveola`.

**Контракты остаются там, где они есть**, и не копируются:

| Контракт | Путь | Что из него порождается |
|---|---|---|
| OpenAPI | `docs/phases/phase-b-requirements-and-contracts/api/alveola-api.yaml` | `api/` (Go-сервер), `packages/api-client/` (TS-клиент) |
| gRPC | `docs/phases/phase-b-requirements-and-contracts/proto/` | `gen/` |
| Модель данных, топики, AQI | `docs/phases/phase-b-requirements-and-contracts/06-data-contracts.md` | Миграции и типы событий пишутся по нему вручную |

Копия контракта рядом с кодом разошлась бы с оригиналом при первой же
правке. Скрипты проверки комплекта (`scripts/check-*.py`) уже читают
контракты из `docs/`.

## 2. Раскладка репозитория

Раскладка Go-части — `docs/diagrams/11-c4-code/00-cross-cutting/go-module-structure.md`,
раздел 1. Клиентская часть — `13a-technology-stack.md`, раздел 9.1.
Сводно, с дополнениями этого документа (помечены `+`):

```
diplom/
├── go.mod, go.sum
├── Makefile                          + единая точка входа для команд (раздел 4)
├── .golangci.yml                     уже есть; блоки depguard порождаются скриптом
├── .env.example                      + переменные для локального запуска
├── Dockerfile, .dockerignore         + образ distroless (R0.1.5)
├── cliff.toml, CHANGELOG.md          + журнал изменений из conventional commits (R0.1.7)
├── .github/                          + конвейер CI и шаблон запроса на слияние (R0.1.5, R0.1.7)
├── cmd/alveola/                      R0–R1: один бинарь; с R2.5 — монолит, из которого выделяются сервисы
├── cmd/<сервис>/                     + выделенный сервис (R2.5.1): `serve`, `version`, своя сборка Wire; образ — Dockerfile.service
├── api/                              СГЕНЕРИРОВАНО oapi-codegen (api.gen.go; oapi-codegen.yaml и overlay.yaml пишутся вручную)
├── gen/                              СГЕНЕРИРОВАНО buf; gen/avro — Avro-схемы топиков из 06, раздел 3 (make gen-avro, R2.2.3)
├── internal/
│   ├── platform/                     инфраструктура, не домен
│   │   ├── config/  pg/  ch/  otel/  outbox/  authz/  msgbus/  jobs/
│   │   ├── authn/   httpx/
│   │   ├── apperr/                   + виды ошибок и их отображение (раздел 8)
│   │   ├── clock/                    + источник времени для тестов (раздел 7)
│   │   ├── crypto/                   + шифрование полей (R0.2.10) и имитовставки (R0.5.1, R0.8.1)
│   │   ├── ratelimit/                + ограничение частоты попыток на Redis (R0.5.3)
│   │   └── testkit/                  + контейнеры и фикстуры для тестов (раздел 12)
│   ├── gateway/  identity/  tenant/  monitoring/  notification/  admin/  scheduler/
│   ├── device/{provisioning,identity,runtime}/
│   └── telemetry/{ingestion,aggregation}/
├── migrations/
│   ├── postgres/                     goose, SQL; пакет Go с embed.FS и запуском Run (R0.2.4)
│   └── clickhouse/
├── deploy/
│   ├── compose/                      + docker-compose.yml для dev
│   ├── helm/alveola/                 + чарт монолита (R0–R1)
│   ├── staging/                      + хранилища и брокер staging, install.sh администратора (R0.3.9); резервное копирование, restore.sh (R0.10.4)
│   ├── prod/                         + пилотный prod: kustomize поверх staging/, Traefik, ClusterIssuer, install.sh (R0.10.5)
│   ├── keycloak/                     + экспорт областей (realm) для импорта
│   ├── emqx/                         + конфигурация брокера
│   ├── pki/                          + процедура PKI устройств: корни, промежуточные центры, заводские сертификаты (pki.sh, step CLI; R1.1.1)
│   ├── step-ca/                      + конфигурация удостоверяющего центра устройств step-ca (R1.1.1)
│   ├── monitoring/                   + правила Prometheus и их модульные тесты (R0.6.4), дашборды Grafana (R1.7.1)
│   ├── policy/                       + политика допуска Kyverno: подпись образов, права выката конвейера, render.py, тесты (R1.8.1)
│   ├── ci/                           + права конвейера в кластере по OIDC-токену задания GitHub Actions (ci-deployer.sh, R1.8.1)
│   └── postgres/                     + создание пользователей входа
├── test/
│   ├── isolation/                    + обязательный набор изоляции (шаг 12 CI)
│   ├── contract/                     + Schemathesis против реализации (шаг 4 CI, R0.3.7)
│   ├── devicesim/                    + симулятор тестового устройства: команда и пакет sim (R0.3.10)
│   ├── e2e/                          + сквозные сценарии против staging
│   └── load/                         + k6 и emqtt-bench
├── firmware/alveola-device/          + прошивка тестового устройства ESP32-S3, ESP-IDF 5.x (поток П, R0.3.10)
├── apps/web/                         веб-клиент (R0.9)
├── apps/mobile/                      + приложение Android на Expo (R2.7.2): src/, app.config.ts; android/ — вывод expo prebuild, вне git
├── packages/api-client/  packages/domain/
├── package.json, pnpm-workspace.yaml, turbo.json, pnpm-lock.yaml
├── tsconfig.base.json, eslint.config.js  + общие настройки TypeScript и ESLint клиента (R0.9.1)
└── scripts/                          уже есть
```

### 2.1 Модули домена

Двенадцать bounded contexts (решение Р-10) отображаются на каталоги так:

| Контекст | Каталог | Схема PostgreSQL |
|---|---|---|
| Identity & Access | `internal/identity` | `profiles` |
| Authorization | `internal/platform/authz` (не модуль: порт и адаптеры) | — |
| Tenant Management | `internal/tenant` | `tenants` |
| Device Provisioning | `internal/device/provisioning` | `devices` (Shared Kernel) |
| Device Identity & Registry | `internal/device/identity` | `devices` (в том числе коды привязки `device_claims`: их погашение и перевыпуск — в транзакциях привязки и отвязки, R0.5.1) |
| Device Runtime | `internal/device/runtime` | — (Redis); на R0–R1 — `runtime` только с исходящей таблицей `outbox` для `device.status.changed` (R0.5.5) |
| Telemetry Ingestion | `internal/telemetry/ingestion` | — (ClickHouse); на R0–R1 — `ingestion` только с исходящей таблицей `outbox` для `telemetry.validated` (R0.3.4) |
| Telemetry Aggregation | `internal/telemetry/aggregation` | — (ClickHouse) |
| Monitoring & Rules | `internal/monitoring` | `rules` |
| Notifications | `internal/notification` | `notifications` |
| Platform Administration & Audit | `internal/admin` | `audit` |
| Scheduling & Data Lifecycle | `internal/scheduler` | `scheduler` |

Внутреннее устройство модуля — `port/`, `domain/`, `app/`,
`adapter/{grpcin,repo,bus,...}` (`go-module-structure.md`, раздел 1).

### 2.2 Порт модуля

- Пакет `port` содержит **входящие** интерфейсы модуля. Имя интерфейса —
  имя gRPC-сервиса без суффикса `Service` (`TenantService` →
  `port.Tenant`); имена методов совпадают с именами RPC (`CreateTenant`,
  `GetPlanLimits`).
- Типы запросов и ответов в `port` — обычные структуры Go с типами из
  раздела 6, а не сгенерированные типы protobuf (`go-module-structure.md`,
  раздел 2.2, правило 3). Имена: `CreateTenantRequest`,
  `CreateTenantResponse`. Поля повторяют поля сообщения `.proto` в
  `CamelCase`.
- Методы, которых нет в `.proto`, в `port` не добавляются: порт обязан
  оставаться заменяемым gRPC-клиентом на R2. Служебные операции без RPC
  (подкоманды `alveola tenant|device …`, R0.3.x) вызывают прикладной
  сервис модуля напрямую из `cmd/`.
- В порт объявляются только реализованные методы сервиса: остальные RPC
  добавляет задача, которая их реализует (заглушка «не реализовано» была
  бы ловушкой для вызывающего). Поля запроса, которые реализация ещё не
  обрабатывает, тоже добавляются вместе с обработкой (R0.3.1).
- Перечисления, участвующие в запросах и ответах порта, объявляются в
  `domain` и доступны через порт псевдонимами (`type Plan = domain.Plan`
  и константы): потребитель импортирует только `port`. Если имя
  сообщения `.proto` совпадает с именем интерфейса порта, структура
  сообщения получает суффикс `Info` (`port.Tenant` — интерфейс,
  `port.TenantInfo` — сообщение `Tenant`, R0.3.1).
- Типы событий, публикуемых модулем, лежат в `port/events.go` модуля-производителя
  (раздел 10). Потребитель импортирует только `port` производителя — это
  разрешено правилом зависимостей.

## 3. Инструменты и версии

Версии — минорные ветки из `13a-technology-stack.md`, раздел 2, на дату
составления документа уточнённые до конкретного выпуска эталонной сборки.
Точные версии библиотек фиксирует `go.sum`; версии ниже — минимальные.

### 3.1 Go и генераторы

| Инструмент | Версия | Как подключается |
|---|---|---|
| Go | 1.27.x; эталон — 1.27.3 | Системная установка; `go 1.27` и `toolchain go1.27.3` в `go.mod` (R1.8.1: при `GOTOOLCHAIN=auto` старший выпуск скачивается сам, `setup-go` в CI берёт его из строки `toolchain`; образ сборки — `golang:1.27.3`, раздел 3.6) |
| Wire | 0.7.x; эталон — 0.7.0 | `go get -tool github.com/google/wire/cmd/wire`; инжектор — `cmd/alveola/wire.go` с тегом `wireinject` (в `internal/` его запрещают правила depguard), порождение — `make gen-wire` (R0.2.3) |
| oapi-codegen | 2.4.x и новее; эталон — 2.8.0 (первая ветка с поддержкой OpenAPI 3.1) | `go get -tool github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen` |
| buf | 1.4x и новее; эталон — 1.73.0 | `go get -tool github.com/bufbuild/buf/cmd/buf` |
| protoc-gen-go, protoc-gen-go-grpc | последние; эталон — 1.36.12 и 1.6.2 | `go get -tool` для обоих; buf вызывает их как локальные плагины через `go tool` (R0.1.3) |
| goose | 3.2x; эталон — 3.28.0 | Только библиотека (`go get github.com/pressly/goose/v3`): миграции применяет `alveola migrate` тем же кодом в dev, CI и кластере (R0.2.4). CLI не подключается: `goose create` порождает имена с меткой времени вместо номера из идентификатора задачи (раздел 10.2) |
| Bob (генератор и библиотека) | 0.50.x; эталон — 0.50.0, одна версия для генератора и библиотеки (риск R-6) | `go get -tool github.com/stephenafamo/bob/gen/bobgen-psql@v0.50.0` и `go get github.com/stephenafamo/bob@v0.50.0`; порождение — `make gen-db` (R0.2.5) |
| mockery | 2.5x; эталон — 2.53.7 | `go get -tool github.com/vektra/mockery/v2@v2.53.7`; конфигурация — `.mockery.yaml` в корне (перечень портов), порождение — `make gen-mocks` (R0.2.12) |
| golangci-lint | 2.x; эталон — 2.14.0 (с R1.8.1; 2.13.2 не читает данные экспорта пакетов go1.27.2); конфигурация `.golangci.yml` в формате v2 (`linters.settings`) | Отдельный бинарь, не `go tool`: `make tool-golangci-lint` (`go install` закреплённой версии выпуском Go из строки `toolchain` `go.mod` — линтер, собранный более старой версией Go, чем в `go.mod`, модуль не анализирует). С R1.8.6 `make lint` сверяет версию сам (цель `golangci-lint-ensure`): линтер по умолчанию — `$(go env GOBIN или GOPATH)/bin/golangci-lint` — при расхождении переустанавливается, заданный через `GOLANGCI_LINT` останавливает проверку с ошибкой вместо ложных typecheck |

Директива `tool` в `go.mod` (Go 1.24+) фиксирует версии генераторов в
`go.sum` наравне с библиотеками, поэтому у всех, кто собирает проект,
одинаковые генераторы, и отдельный `tools.go` не нужен. Вызов —
`go tool wire`, `go tool buf` и т. д.

### 3.1a Линтеры и сканеры CI

Версии закреплены переменными `Makefile` (R0.1.5) и одинаковы локально
и в CI. Go-инструменты ставятся `make tools` (`go install` в
`GOPATH/bin`), инструменты на Node.js запускаются через `npx` с
закреплённой версией.

| Инструмент | Эталон | Шаг конвейера | Установка |
|---|---|---|---|
| golangci-lint | 2.14.0 (R1.8.1) | 1 | `make tool-golangci-lint` |
| actionlint | 1.7.12 | 1 | `make tool-actionlint` |
| spectral | 6.17.0 | 1 | `npx @stoplight/spectral-cli` |
| PlantUML | 1.2026.8 (+ Graphviz, Java 21) | 1 | `brew install plantuml`; в CI — jar с GitHub |
| gitleaks | 8.30.1 | 2 | `make tool-gitleaks` |
| squawk | 2.66.0 | 6 | `npx squawk-cli` |
| govulncheck, osv-scanner | 1.8.0, 2.6.0 | 7 | `make tool-govulncheck tool-osv-scanner` |
| syft | 1.54.0 | 8 | `make tool-syft` |
| gosec | 2.29.0 | 10 | `make tool-gosec` |
| Trivy | 0.75.0 | 8, 10 | `make tool-trivy` (официальный установщик) либо `brew install trivy` |
| git-cliff | 2.14.2 | журнал изменений | `npx git-cliff` |
| Helm | 4.3.0 | 1, выкат | `make tool-helm` (R0.3.9) |
| kubeconform | 0.7.0 | 1 | `make tool-kubeconform` (R0.3.9) |
| Schemathesis | 4.29.0 (образ `schemathesis/schemathesis:v4.29.0`) | 4 | Не ставится: контейнер запускает `make test-contract` (R0.3.7) |
| promtool | 3.5.0 (выпуск Prometheus длительной поддержки) | 1 | `make tool-promtool` — бинарь выпуска с проверкой `sha256sums.txt`; `go install` невозможен из-за `replace` в `go.mod` Prometheus (R0.6.4) |
| amtool | 0.34.1 (та же версия, что Alertmanager стека наблюдаемости) | 1 | `make tool-amtool` — бинарь выпуска Alertmanager с проверкой `sha256sums.txt`; `make lint-alerts` (R2.6.2) |
| Kyverno CLI | 1.19.1 (как Kyverno в кластере) | 1 | `make tool-kyverno` — бинарь выпуска с проверкой `checksums.txt` (`replace` в `go.mod` Kyverno); `make lint-policy` (R1.8.1) |
| cosign | 3.1.3; подпись в прежнем формате (`--new-bundle-format=false`) | 9 | `make tool-cosign` (R1.8.1) |
| k3d | 5.9.0 (k3s `rancher/k3s:v1.35.4-k3s1`) | 9 | `make tool-k3d`; учебный кластер `make test-admission` (R1.8.1) |

### 3.2 Библиотеки Go

| Назначение | Модуль |
|---|---|
| Драйвер PostgreSQL | `github.com/jackc/pgx/v5` |
| Доступ к данным | `github.com/stephenafamo/bob` |
| ClickHouse | `github.com/ClickHouse/clickhouse-go/v2` |
| Redis | `github.com/redis/go-redis/v9` |
| MQTT (подписчик в процессе) | `github.com/eclipse/paho.golang` (MQTT 5) |
| Фоновые задания | `github.com/riverqueue/river` (эталон — 0.48.0, одна версия для всех модулей river), `riverdriver/riverpgxv5`, `rivertype`; `riverdriver/riverdatabasesql` и `rivermigrate` — Go-миграции таблиц river (R0.2.9) |
| Конфигурация | `github.com/knadh/koanf/v2` + `providers/{env/v2,file,confmap}`, `parsers/yaml` (файл `ALVEOLA_CONFIG_FILE` — YAML), `github.com/go-playground/validator/v10` |
| Идентификаторы | `github.com/google/uuid` (UUIDv7) |
| OIDC | `github.com/coreos/go-oidc/v3`, `golang.org/x/oauth2`; `github.com/go-jose/go-jose/v4` — набор ключей JWKS с ограничением частоты перезапроса (R0.2.13); `golang.org/x/oauth2/jwt` — токен сервисного аккаунта FCM HTTP v1 (R2.7.3) |
| Наблюдаемость | `go.opentelemetry.io/otel`, `.../contrib/instrumentation/net/http/otelhttp`, `.../exporters/otlp/...`, `go.opentelemetry.io/contrib/bridges/otelslog`; метрики — `.../exporters/prometheus` и `github.com/prometheus/client_golang` (`/metrics` служебного слушателя, R0.2.2); спаны запросов PostgreSQL — `github.com/exaring/otelpgx` (R0.2.4) |
| Миграции | `github.com/pressly/goose/v3` (с `github.com/jackc/pgx/v5/stdlib`) |
| HTTP | `github.com/felixge/httpsnoop` — обёртка `ResponseWriter` в журнале запросов, сохраняющая `http.Flusher` (R0.2.2) |
| Тесты | `github.com/stretchr/testify`, `github.com/testcontainers/testcontainers-go` с модулями `postgres`, `clickhouse`, `redis`; Keycloak и EMQX — через `testcontainers.Run` (готовых модулей для них нет, R0.1.6) |
| Сгенерированный код | `google.golang.org/grpc`, `google.golang.org/protobuf` (`gen/`), `github.com/oapi-codegen/runtime` (`api/`) |
| Группы горутин | `golang.org/x/sync/errgroup` |
| Web Push | `github.com/SherClockHolmes/webpush-go` (MIT; эталон — 1.4.0): шифрование нагрузки RFC 8291 с дополнением до записи 4096 байт и JWT VAPID (R0.8.6) |
| Протокол PROXY | `github.com/pires/go-proxyproto` (Apache 2.0; эталон — 0.15.0): адрес устройства за Traefik с пропуском TLS на точке входа устройств (R1.1.2) |
| Признаки функциональности | `github.com/open-feature/go-sdk` (эталон — 1.19.0, экземпляр API — `isolated.NewAPI`) и `github.com/open-feature/go-sdk-contrib/providers/ofrep` (0.1.7) — клиент OpenFeature с поставщиком OFREP к flagd (`internal/platform/flags`, R1.8.3); gRPC-поставщик flagd не подключается |
| Kafka | `github.com/twmb/franz-go` (эталон — 1.22.2; `13a`, раздел 4.1, ветка 1.18 таблицы 13a устарела), `pkg/kadm` 1.19.0 (топики, учётные записи SCRAM, ACL), `pkg/kmsg` 1.15.0 — клиент брокера testkit и шага 6 набора изоляции (R2.2.1), адаптер шины `internal/platform/msgbus/kafka` (R2.2.2) |
| Avro | `github.com/hamba/avro/v2` (MIT; эталон — 2.31.0) — разбор схем, отпечаток и дерево типов (`internal/platform/msgbus/avro`, R2.2.3); кодирование JSON ↔ Avro binary с проекцией на схему читателя — собственное: тела событий в коде — JSON (раздел 11.1), а кодек библиотеки работает со структурами Go. Реестр схем — собственный клиент API ccompat v7 Apicurio (`internal/platform/schemareg`) |
| Объектное хранилище S3 | `github.com/minio/minio-go/v7` (Apache 2.0; эталон — **7.1.0**: ветка 7.2+ объявляет в своём `go.mod` инструментальные зависимости и поднимает `gofumpt`, что меняет порождённые модели Bob) — `internal/platform/objectstore` (образы прошивки, R1.2.1) |
| RabbitMQ | `github.com/rabbitmq/amqp091-go` (BSD-2-Clause; эталон — 1.16.0): очереди уведомлений `notifications.critical` и `notifications.default`, публикация с подтверждениями издателя, лестница повторов на TTL+DLX (решение Р-12, R2.4.1); `go.yaml.in/yaml/v3` — разбор манифеста топологии в тесте сверки (R2.4.1) |

Добавление библиотеки вне этого списка — решение задачи с обоснованием в
её разделе 1.

### 3.3 Окружение

| Компонент | Образ dev / testcontainers | Источник версии |
|---|---|---|
| PostgreSQL | `postgres:17-alpine` | `13a`, раздел 2.2 |
| ClickHouse | `clickhouse/clickhouse-server:25.3` | 25.3 LTS |
| Redis | `redis:8-alpine` | 8.x |
| EMQX | `emqx/emqx:5.8.6` | Решение ОВ-8 (`01-decisions.md`) |
| Keycloak | `quay.io/keycloak/keycloak:26.3` | 26.x |
| SMTP-заглушка | `axllent/mailpit:latest` | Только dev и тесты |
| Движок авторизации | `ghcr.io/permify/permify:v1.7.4` (AGPL-3.0 с 1.3.9: сервер — немодифицированный отдельный процесс, клиент приложения — собственный по HTTP API; в тестах — хранилище в памяти, арендатор на тест) | `13a`, раздел 6.2 (R1.3.1); тот же образ — в `deploy/staging/permify.yaml` |
| Объектное хранилище S3 | `rustfs/rustfs:1.0.1` — dev (`deploy/compose`, сервис `objectstore`) и тесты (`testkit.ObjectStore`); в staging и prod — Selectel | R0.10.4 (учебное восстановление), R1.2.1 |
| Служба признаков функциональности | `ghcr.io/open-feature/flagd:v0.16.3` — dev (`deploy/compose`, сервис `flagd`, файл `deploy/flagd/flags.json`), тесты (`testkit.Flagd`), кластер (`templates/flagd.yaml` чарта, ConfigMap `flagd-flags`) | `13a`, раздел 11.2 (R1.8.3; ветка 0.11 таблицы 13a устарела) |
| Kafka | `apache/kafka:4.3.1` — тесты (`testkit.Kafka`: KRaft на одном узле, слушатель без аутентификации для подготовки и слушатель SCRAM-SHA-512 с ACL); в кластере — образ Strimzi `quay.io/strimzi/kafka:1.3.0-kafka-4.3.1` | Версия Kafka оператора Strimzi 1.3.0 (R2.2.1; ветка 4.0.x таблицы 13a устарела). `apache/kafka-native` не подходит: в native-сборке не работает SASL |
| Удостоверяющий центр устройств | `smallstep/step-ca:0.30.2` | `13a`, раздел 11.1 (R1.1.1); тот же образ — в `deploy/staging/step-ca.yaml` |
| Реестр схем | `apicurio/apicurio-registry:3.0.15` — dev (`deploy/compose`, сервис `schema-registry` профиля `kafka`, хранилище в памяти), тесты и шаг 5 CI (`testkit.Apicurio`), кластер (`deploy/staging/schema-registry.yaml`, хранилище KafkaSQL); глобальные правила — `FULL_TRANSITIVE` и `VALIDITY=FULL` | `13a`, раздел 2 (3.0.x; 3.0.15 — последний выпуск ветки), R2.2.3 |
| step CLI (процедура PKI) | `smallstep/step-cli:0.31.0` | Только `deploy/pki/pki.sh`, если step CLI не установлен (R1.1.1) |
| ESP-IDF (прошивка, поток П) | `espressif/idf:v5.5.5` — сборка `firmware/alveola-device` и проба защиты в QEMU; станция подготовки устройств — `esptool==4.12.*` (версия из этого образа) | Решение ОВ-10, R1.0.3 (R0.3.10 собирался на 5.5.1 — та же ветка 5.5) |
| Node.js | 22 LTS и новее, не ниже 22.22 (требование react-router 8); pnpm 10, эталон — 10.34.6, закреплён полем `packageManager` корневого `package.json` и включается `corepack enable` (R0.9.1) | `13a`, раздел 9.1 |
| RabbitMQ | `rabbitmq:4.3.7-management` — dev (`deploy/compose`, сервис `rabbitmq`), тесты (`testkit.RabbitMQ`: виртуальный хост на тест), кластер (`RabbitmqCluster` в `deploy/staging/rabbitmq.yaml`) | `13a`, раздел 4.1 (R2.4.1; ветка 4.1.x таблицы 13a устарела: 4.3 — актуальная поддерживаемая ветка, кворумные очереди с `x-delivery-limit` и `x-dead-letter-strategy: at-least-once`) |

### 3.4 Порты локального окружения

| Сервис | Порт на хосте |
|---|---|
| Приложение, HTTP (клиентский API и BFF) | 8000 |
| Приложение, HTTP консоли поддержки (`/support/**`) | 8001 |
| Приложение, служебный (метрики, `healthz`, `readyz`; hook брокера `/broker/authz`, вебхук присутствия `/broker/presence` — R1.2.5) | 9090 |
| Приложение, точка входа устройств (HTTPS с взаимной аутентификацией, `provisioning.addr`) | 8443 (R1.1.2) |
| PostgreSQL | 5432 |
| ClickHouse HTTP / native | 8123 / 9000 |
| Redis | 6379 |
| EMQX MQTT устройств (mTLS) / MQTT сервисов / панель | 8883 / 1884 / 18083 (слушатель сервисов — R0.3.3; 1883 без TLS удалён в R1.1.4) |
| Keycloak | 8180 |
| Mailpit SMTP / веб-интерфейс | 1025 / 8025 |
| step-ca (API) | 9443 (внутри контейнера 9000: на хосте 9000 занят ClickHouse; R1.1.1) |
| Permify, HTTP API | 3476 (R1.3.1; gRPC 3478 не публикуется) |
| Объектное хранилище S3 (RustFS) | 9100 (внутри контейнера 9000: на хосте 9000 занят ClickHouse; R1.2.1) |
| flagd, OFREP (признаки функциональности) | 8016 (R1.8.3; gRPC 8013, синхронизация 8015 и служебный 8014 не публикуются) |
| Kafka dev / реестр схем dev (профиль `kafka`) | 9092 (R2.2.2) / 8085 (R2.2.3) |
| Prometheus dev (профиль `observability`) / Grafana dev | 9091 (9090 занят служебным слушателем) / 3000 (R1.7.1) |
| Веб-клиент (Vite dev server) | 5173 |
| RabbitMQ AMQP / панель управления | 5672 / 15672 (R2.4.1; `DEV_RABBITMQ_PORT`, `DEV_RABBITMQ_UI_PORT`) |
| gRPC выделенных сервисов и монолита (`grpc.addr`) | 8090 в поде у всех; на хосте адрес задаётся значением, пустой — gRPC выключен (R2.5.1) |

Порт на хосте любого сервиса `deploy/compose` переопределяется
переменной `DEV_*_PORT` в `.env` (`DEV_PG_PORT=55432`), если он занят
другим процессом (R0.1.4). Переменные контейнеров имеют префикс `DEV_`,
а не `ALVEOLA_`: пространство `ALVEOLA_*` читает приложение (раздел 5).

### 3.5 Кластерные компоненты

Ставит администратор (`deploy/staging/install.sh`), а не конвейер: у
учётной записи конвейера нет прав на CRD и кластерные ресурсы (R0.0.4).

| Компонент | Эталон | Назначение |
|---|---|---|
| CloudNativePG | 1.30.1 | PostgreSQL 17 (`ghcr.io/cloudnative-pg/postgresql:17.11-minimal-trixie`), R0.3.9 |
| Altinity ClickHouse Operator | 0.27.4 | ClickHouse 25.3, R0.3.9 |
| cert-manager | 1.21.2 | Сертификаты Barman Cloud Plugin (R0.10.4) |
| Barman Cloud Plugin | 0.15.1 | Резервные копии и архив журнала предзаписи PostgreSQL в S3 (`ObjectStore`, `ScheduledBackup`); встроенный в оператор `barmanObjectStore` не используется — удаляется в CloudNativePG 1.31 (R0.10.4) |
| clickhouse-backup | 2.8.1 (`altinity/clickhouse-backup`) | Копии ClickHouse в S3: контейнер в поде ClickHouse, REST API для задания суточной копии (R0.10.4) |
| AWS CLI | 2.37.9 (`amazon/aws-cli`) | Уборка неактуальных версий бакета копий старше 35 дней (R0.10.4) |
| step-ca | 0.30.2 (`smallstep/step-ca`) | Удостоверяющий центр устройств: промежуточный центр 1 год, база — PostgreSQL `stepca` кластера `alveola-pg`; материал — из офлайн-процедуры `deploy/pki/pki.sh` (`PKI_DIR`), R1.1.1 |
| Kyverno | чарт `kyverno/kyverno` 3.9.1 (Kyverno 1.19.1), значения `deploy/policy/kyverno-values.yaml` | Политика допуска: `ImageValidatingPolicy` подписи образов платформы, `ValidatingPolicy` прав выката конвейера (`deploy/policy`, `policies.kyverno.io/v1`; устаревшие `kyverno.io/v1` не используются), R1.8.1 |
| Strimzi | 1.3.0 (чарт `oci://quay.io/strimzi-helm/strimzi-kafka-operator`, CRD — отдельным файлом выпуска; Kafka 4.3.1, только API `kafka.strimzi.io/v1`; ветка 0.4x таблицы 13a устарела) | Кластер Kafka `alveola` в `telemetry`: три узла с ролями контроллера и брокера по зонам, RF=3, топики — `KafkaTopic`, принципалы и ACL — `KafkaUser` (`deploy/staging/kafka*.yaml`), R2.2.1 |
| Istio | 1.31.3, режим ambient: чарты `base`, `istiod` (`profile=ambient`), `cni`, `ztunnel` из архива выпуска (sha256 в `install.sh`; на k3d — `ISTIO_PLATFORM=k3d`); Gateway API 1.6.0 (CRD `standard-install.yaml`) | Сервисная сетка: mTLS, `PeerAuthentication` STRICT в namespace сервисов, waypoint `identity` и политики движка прав (`deploy/staging/mesh.yaml`), R2.1.4 |
| OpenBao | 2.7.1 (`quay.io/openbao/openbao`; в тестах — тот же образ, сервер `-dev`, `testkit.OpenBao`) | Секреты окружения (хранилище `alveola`) и ключи организаций (`alveola-keys`): три узла raft, seal `static`, снимок каждые 5 минут (`deploy/staging/openbao.yaml`), R2.1.4 |
| External Secrets Operator | чарт `external-secrets/external-secrets` 2.14.0 | Копии записей OpenBao в Secret: `SecretStore` на namespace, `ExternalSecret` создаёт `install.sh` (`put_secret`), R2.1.4 |
| Traefik | чарт `traefik/traefik` 41.6.1 (Traefik 3.7) | Ingress-контроллер prod, класс `traefik`; сертификаты — cert-manager, `ClusterIssuer letsencrypt` (R0.10.5); провайдер CRD — для `IngressRouteTCP` и `ServersTransportTCP` точки входа устройств (пропуск TLS, PROXY v2; сертификат сервера — `Issuer server-ca` от центра серверов PKI устройств, R1.1.2) |
| Argo Rollouts | 1.10.1 (`quay.io/argoproj/argo-rollouts`, манифест выпуска) | Объект `Rollout` шаблона сервиса, `spec.template` без `workloadRef` (R2.5.1, R2.0.5); стратегии с шагами и анализ метрик — R2.5.7 |
| RabbitMQ Cluster Operator и Messaging Topology Operator | 2.23.1 (`ghcr.io/rabbitmq/cluster-operator`) и 1.20.4 (`ghcr.io/rabbitmq/messaging-topology-operator`, требует cert-manager) — манифесты выпусков | Брокер очереди уведомлений (решение Р-12, R2.4.1): `RabbitmqCluster` из трёх узлов в разных зонах, TLS от `ClusterIssuer server-ca`; топология (`Vhost`, `Exchange`, `Queue`, `Binding`, `User`, `Permission`) — `deploy/staging/rabbitmq-topology.yaml`, сверяется с `internal/notification/adapter/amqp/topology.go` тестом `TestTopology_MatchesManifest` |

### 3.6 Новые бюллетени уязвимостей

Документы задач сняты в определённый день; бюллетени уязвимостей выходят
после. Поэтому `make vuln` (govulncheck, osv-scanner) может упасть на
задаче, код которой не менялся, — например, GO-2026-6617 (вышел после
R1.0) требует `golang.org/x/net` ≥ 0.60.0 и Go ≥ 1.27.2. Это не дефект
задачи: обновите затронутую зависимость (`go get <модуль>@<исправленная
версия>`) и при необходимости инструментарий Go (`go get
toolchain@go1.27.x` либо установка новой версии), прогоните `make test
test-integration` и продолжайте. Плановое обновление зависимостей —
задача R1.8.1 (цепочка поставки). В эталоне обновление сделано в R1.8.1
по бюллетеням на 2026-10-25: GO-2026-6599…6617 и GO-2026-6809 —
`golang.org/x/net` v0.60.0 и строка `toolchain go1.27.3` в `go.mod`
(`go 1.27` остаётся), образ сборки `Dockerfile` — `golang:1.27.3` (у
образа `GOTOOLCHAIN=local`, строку `toolchain` он не читает); npm —
`vite` 8.3.4 (каталог `pnpm-workspace.yaml`), `undici` 8.12.3 и `zod`
4.6.7 (`pnpm update -r --depth Infinity` — только `pnpm-lock.yaml`).
`make vuln` после него чист. Задачи до R1.8.1 в эталоне собраны на
go1.27.1, `x/net` v0.59.0 и `vite` 8.3.2 — их `make vuln` по бюллетеням
после R1.0 падает ожидаемо.

Смена выпуска Go задевает инструменты анализа: go1.27.2 и новее пишут
данные экспорта пакетов версии 5, а `golang.org/x/tools` до 0.50 их не
читает («export data version 5 is greater than maximum supported version
4»). Поэтому вместе с Go обновляются golangci-lint (2.14.0, раздел 3.1)
и `golang.org/x/tools` в `go.mod` (v0.50.0 — по нему собирается mockery
из блока `tool`; без него `make gen-check` удаляет каталоги `mocks` и
падает).

## 4. Команды (Makefile)

Каждая команда, упомянутая в задачах, — цель `Makefile`. Набор целей
появляется постепенно; задача, вводящая цель, указана в скобках.

| Цель | Что делает |
|---|---|
| `make up` / `make down` | Поднять / остановить `deploy/compose` (R0.1.4); `make up` сначала выполняет `make dev-pki` (R1.1.1) |
| `make dev-pki` | PKI устройств dev в `deploy/compose/pki` (вне git) процедурой `deploy/pki/pki.sh dev`, если её ещё нет; `make down` её не удаляет (R1.1.1) |
| `make gen` | Вся кодогенерация: `gen-api`, `gen-proto`, `gen-ts`, `gen-wire`, `gen-db`, `gen-mocks`, `gen-monitoring` (R0.1.3, далее дополняется), `gen-avro` (R2.2.3) |
| `make gen-avro` | Avro-схемы топиков из `06-data-contracts.md`, раздел 3 (первый блок `json` под заголовком топика, версия — из таблицы раздела 3) → `gen/avro/<топик>.avsc` и `gen/avro/avro.go` (`embed.FS` каталога шины) скриптом `scripts/gen-avro.py`; выполняется после `gen-proto` (та удаляет `gen/`); входит в `make gen` и `gen-check` (R2.2.3) |
| `make schema-check` | Шаг 5 CI: совместимость каждой схемы `gen/avro` со всеми её версиями из истории git в режиме `FULL_TRANSITIVE` и правила `06`, раздел 6.1, против реестра в контейнере (`go test -tags=schema ./test/schema/...`; нужны Docker и полная история — `fetch-depth: 0`), R2.2.3 |
| `make lint` | golangci-lint с depguard, `gen-depguard.sh --check` и самопроверка правил (R0.1.2); `buf lint`, spectral, скрипты `scripts/check-*.py`, диаграммы, actionlint (R0.1.5); `lint-helm` (R0.3.9); `lint-alerts` (R0.6.4); `lint-dashboards` (R1.7.1); `lint-policy` (R1.8.1); `lint-localization` (R1.8.4) |
| `make lint-alerts` | Правила Prometheus `deploy/monitoring/prometheus`: `promtool check rules`, `promtool test rules` и `scripts/check-alerts.py` — оповещение есть в реестре (`07-slo-catalog.md`, раздел 2.3), у него есть плейбук (`13-runbook.md`, раздел 3.1), аннотация `runbook` называет номер плейбука; входит в `make lint` (R0.6.4). С R1.7.3 — и обратная полнота: у каждого идентификатора реестра правило, кроме закрытых перечней `TARGET_ONLY` (компоненты вне R0–R1) и `DEFERRED` (с причиной); `severity` = уровень реестра; таблица 3.1 ↔ реестр; каждый плейбук — в таблице 3.1. Метки страницы состояния — `status_page`, `incident_severity`, аннотация `public_summary` (R1.7.2). С R2.6.2 — перечень `deploy/monitoring/slo/catalog.yaml` совпадает с таблицей `07-slo-catalog.md`, раздел 2.4 (пункт 10 `check-alerts.py`), и `amtool check-config` с `amtool config routes test` маршрутов `deploy/monitoring/alertmanager/alveola.yaml` (`make tool-amtool`) |
| `make lint-dashboards` | Дашборды Grafana `deploy/monitoring/grafana/*.json`: `scripts/check-dashboards.py` — устройство (переменная `datasource`, сетка, уникальные панели, аннотация выпусков), синтаксис запросов (`promtool check rules`), каждый ряд запроса есть в коде Go (инструмент OpenTelemetry), в otelhttp, в `target_info` или в записях правил, и несёт метки отбора; входит в `make lint` (R1.7.1) |
| `make lint-policy` | Политики допуска Kyverno: `deploy/policy/render.py` с реестром `cr.selcloud.ru/alveola` и личностью подписи проверок → `dist/policy`, `kyverno test` по `deploy/policy/tests` (учётная запись конвейера и администратор); входит в `make lint` (R1.8.1) |
| `make lint-localization` | Локализация ПДн (152-ФЗ, ч. 5 ст. 18): `scripts/check-localization.py --self-test`, затем отрисовка `helm template` (staging, prod с обоими слотами) и `kubectl kustomize` (`deploy/staging`, `deploy/prod`) в `dist/localization` и поиск адресов (URL и `узел:порт`) в строковых значениях — допустимы адреса внутри кластера и домены `ALLOWED_DOMAINS` (`alveola.ru`, `selcloud.ru`); имена образов, метки и аннотации не проверяются; PyYAML; входит в `make lint` (R1.8.4) |
| `make sign` / `make attest-sbom` / `make verify-image` | Шаг 9: подпись образа `$(IMAGE)@$(IMAGE_DIGEST)` cosign keyless (OIDC-токен задания GitHub Actions) / подписанный перечень состава CycloneDX `$(SBOM)` (по умолчанию `dist/sbom.cdx.json`) / проверка обеих подписей от рабочего процесса `ci.yml` ветки `main` репозитория `GITHUB_REPOSITORY`; `COSIGN_FLAGS` — ключ вместо keyless (учебный кластер) (R1.8.1) |
| `make test-observability` | Стек наблюдаемости `deploy/observability/install.sh` на учебном кластере k3d (`scripts/test-observability.sh`, источник запросов `test/observability/emitter`): exemplar → трасса в Tempo → журнал в Loki, tail sampling, вырезание ПДн, источники данных Grafana, сетевые политики; нужны Docker и сеть, в CI не входит; `OBS_KEEP=1`/`OBS_REUSE=1` — оставить кластер / проверить повторно (R2.6.1) |
| `make test-admission` | Шаг 9: учебный кластер k3d с Kyverno и политиками `deploy/policy` (`scripts/test-admission.sh`, TC-NFR-SEC8-01): неподписанный образ и образ без перечня состава не запускаются, тег заменяется дайджестом, конвейер (OIDC-токен издателя-заглушки `test/admission/fakeoidc`) запускает только образы и Secret чарта, без Kyverno не запускаются только поды платформы; нужны Docker и сеть (образ k3s, чарт Kyverno, журнал Rekor; `ADMISSION_TLOG=0` — без Rekor) (R1.8.1) |
| `make gen-monitoring` | Записи Prometheus HTTP по модулям ядра и по клиентскому API из путей OpenAPI → `deploy/monitoring/prometheus/modules.rules.yaml` (`scripts/gen-module-rules.py`; путь без правила отнесения к модулю — отказ); входит в `make gen` и `gen-check` (R1.7.1). С R2.6.2 — и `scripts/gen-slo-rules.py`: записи доли нарушений и скорости расходования бюджета ошибок по Каталогу SLO и оповещения по ним → `deploy/monitoring/prometheus/slo.rules.yaml` из `deploy/monitoring/slo/catalog.yaml` |
| `make observability-up` | Стенд наблюдаемости dev — профиль `observability` `deploy/compose`: Prometheus (:9091) с правилами `deploy/monitoring/prometheus` и Grafana (:3000) с дашбордами `deploy/monitoring/grafana`; приложение — `make run`; `make down` останавливает и их (R1.7.1) |
| `make test` | Модульные тесты: `go test -race ./...` (R0.1.5) |
| `make test-integration` | `go test -race -tags=integration -timeout $(TEST_INTEGRATION_TIMEOUT) ./...` (R0.1.6); предел на пакет — 20 минут (`TEST_INTEGRATION_TIMEOUT`, R2.6.1: `cmd/alveola` при `-p 6` идёт 500–600 с) |
| `make fuzz` | Fuzz-тесты (`testing.F`) пакетов `FUZZ_PKGS`, каждая цель — `FUZZTIME` (по умолчанию 10 с; в CI — 30 с, шаг 3); начальный набор целей выполняется и в `make test` (R0.6.2) |
| `make firmware-test` | Хостовый тест логики прошивки (`firmware/alveola-device/components/alveola_core/test`, системный `cc`); шаг 3 CI (R0.3.10) |
| `make firmware-build FIRMWARE_IDF_ARGS=…` | Дополнительные параметры `idf.py` обеих сборок прошивки — испытательные образы OTA на плате (`-D PROJECT_VER=0.3.1`, свой `SDKCONFIG_DEFAULTS`); версия прошивки — `PROJECT_VER` корневого `CMakeLists.txt` (R1.2.2) |
| `make dev-firmware-keys` / `make firmware-sign` | Ключ подписи прошивки стенда dev (RSA-3072, `deploy/compose/firmware`, вне git) и файл открытых ключей `firmware.signing_keys_file` / подпись образа `FIRMWARE_IMAGE` (по умолчанию `build-dev`) ключом `FIRMWARE_SIGN_KEY` через `espsecure.py` образа ESP-IDF → `dist/firmware/app-signed.bin`; образы партии подписываются офлайн (R1.0.3), а не этой целью (R1.2.1) |
| `make test-isolation` | `go test -race -tags=isolation ./test/isolation/...` (R0.2.6) |
| `make test-e2e` | Сквозной набор `test/e2e` (тег `e2e`) против развёрнутого стенда: устройство → показание → тревога → письмо; адреса — `E2E_BASE_URL`, `E2E_KEYCLOAK_URL`, `E2E_MAILPIT_URL`, `E2E_MQTT_URL` (`mqtts://`), `E2E_DEVICE_URL` (точка входа устройств), `E2E_PKI_DIR` (корень серверов и заводской центр стенда; локально — `deploy/compose/pki`), необязательные `E2E_MQTT_SERVER_NAME`/`E2E_DEVICE_SERVER_NAME` (имена сертификатов при port-forward), `E2E_CLI` (по умолчанию — `make up` и приложение на :8000, `bin/alveola`; в кластере с сервисом `devices` — `kubectl -n devices exec -i svc/devices -c devices -- /service`, R2.5.5); в CI — задание `e2e-staging` после выката (R0.10.2) |
| `make restore-drill` | Учебное восстановление против staging (`KUBECONFIG` — административный, адреса — `E2E_*`): синтетическая организация (`test/e2e/restore_test.go`, теги `e2e,restore`) → копия PostgreSQL и ClickHouse (`deploy/staging/restore.sh backup`) → изменения после копии → уничтожение хранилищ (`destroy`, только `BACKUP_ENV=staging`) → восстановление на момент копии (`RESTORE_TARGET=backup restore`) → проверка (вход паролем, расшифровка адреса участника, данные до копии на месте, после — нет, приём работает) → `restore.sh status` (RPO 24 ч) (R0.10.4) |
| `make pitr-drill` | Учебное восстановление на момент времени против staging (те же переменные): синтетическая организация → копия → правило до момента (`TestPITRDrill_Before`) → закрытие файла журнала (`restore.sh archive-now`) → правило после → уничтожение → восстановление PostgreSQL на момент (`RESTORE_TARGET=time`, момент — из `E2E_RESTORE_STATE`) → правило «до» на месте, «после» нет (`TestPITRDrill_Verify`) → `restore.sh status` (RPO 1 ч) (R1.8.2) |
| `make verify-isolation` | Запросы шага 5 набора изоляции к каталогу развёрнутой базы по `ISOLATION_VERIFY_DSN` (`TestVerify_DeployedCatalog`, тег `isolation`): `ENABLE`/`FORCE ROW LEVEL SECURITY` и политика `alveola_app` у таблиц с `tenant_id`, нет ролей с `BYPASSRLS`, экспортёру метрик CloudNativePG не доступна ни одна таблица; без DSN — отказ, в `make test-isolation` тест пропускается; `restore.sh restore` вызывает её до запуска приложения (R1.8.2) |
| `make load-seed` / `make load-mqtt` / `make load-api` / `make load-test` | Нагрузочное испытание `test/load` (тег `load`) против развёрнутого стенда по профилю соответствия NFR-PERF-4: подготовка (организации, 500 устройств, правила, сессии — `dist/load/seed.json`), MQTT-нагрузка устройств с отчётом по NFR-PERF-1 и NFR-PERF-3 (`dist/load/report.md`), интерфейс — k6 `grafana/k6:1.8.0` в контейнере, оба профиля одновременно; адреса — `LOAD_*` (R0.10.3; с R1.1.4 `LOAD_MQTT_URL` — `mqtts://`, доверие — `LOAD_SERVER_ROOT`, имя сертификата брокера — `LOAD_MQTT_SERVER_NAME`, сертификаты устройств подготовка выпускает модулем выпуска по `provisioning.ca_*`) |
| `make contracts-check` | `buf breaking` против `main` и сверка сгенерированного кода с контрактом (R0.1.5) |
| `make lint-helm` | `helm lint` чарта и проверка схем Kubernetes (kubeconform) чарта (значения staging и prod) и `deploy/staging`, `deploy/prod`; входит в `make lint` (R0.3.9, R0.10.5) |
| `make deploy-prod` | Выкат в prod синим-зелёным развёртыванием (`scripts/blue-green.sh`, `values-prod.yaml`): `deploy` — миграции хуком и новая версия в неактивном слоте, `smoke` — проверка через `alveola-preview`, `switch` — трафик в новый слот; образ — `$(IMAGE):$(IMAGE_TAG)` по дайджесту `$(IMAGE_DIGEST)` из staging; в CI — `.github/workflows/deploy-prod.yml` (R0.10.5) |
| `make prod-status` / `make prod-rollback` / `make prod-finalize` | prod: состояние слотов / трафик в прежний слот (включает его, если выключен) / выключить неактивный слот после окна наблюдения (R0.10.5) |
| `make deploy-staging` | `helm upgrade --install` чарта в `staging` образом `$(IMAGE):$(IMAGE_TAG)` с откатом при отказе; в CI — задание `deploy-staging` (R0.3.9) |
| `make test-contract` | `go test -race -tags=contract ./test/contract/...`: Schemathesis против реализации Gateway, шаг 4 (R0.3.7) |
| `make migrate` | Применить миграции PostgreSQL и ClickHouse к локальному окружению: `alveola migrate up` и `alveola migrate clickhouse up` (R0.2.4, R0.3.4); схема отношений движка авторизации — `alveola migrate permify` (R1.3.1; в кластере — контейнер `migrate-permify` хука миграций) |
| `make mutate-isolation` | Мутации `ENABLE`/`FORCE`/`NULLIF` и расширение предикатов служебных ролей до `USING (true)` (И-1, И-5, И-8) во временной копии миграций обязаны ронять набор изоляции (шаг 12, R0.2.6, R0.4.7, R0.5.2, R0.5.5); мутации кода Go в остальных трёх точках шага 7 — сверка `{orgId}` в Gateway, движок авторизации, предикат `tenant_id` в ClickHouse; `scripts/mutate-isolation.sh <имя>` — одна мутация (R0.10.1) |
| `make gen-wire` | Граф Wire → `cmd/alveola/wire_gen.go`; входит в `make gen` (R0.2.3) |
| `make gen-db` | Модели Bob из схемы после `alveola migrate up` во временном PostgreSQL (нужен Docker); для каждого `bobgen.yaml` в `internal/`; входит в `make gen` (R0.2.5) |
| `make gen-mocks` | Моки портов из `.mockery.yaml` → `mocks/` рядом с интерфейсом (каталоги `mocks` перед этим удаляются); входит в `make gen` и `gen-check` (R0.2.12) |
| `make run` | Собрать и запустить `cmd/alveola serve` с `.env` (R0.2.3) |
| `make build` | Собрать образ (R0.1.5) |
| `make help` | Перечень целей с описаниями (R0.1.1) |
| `make bin` / `make vet` / `make clean` | Собрать `bin/alveola` / `go vet ./...` / удалить `bin/` и `dist/` (R0.1.1) |
| `make depguard` | Перепорождить блоки depguard после изменения раскладки `internal/` (R0.1.2) |
| `make gen-api` / `make gen-proto` / `make gen-check` | Генерация `api/` (и `internal/gateway/adapter/httpin/unimplemented.gen.go` скриптом `scripts/gen-unimplemented.sh`, R0.3.7) / `gen/`; проверка, что `make gen` не даёт диффа (R0.1.3) |
| `make ps` | Состояние сервисов `deploy/compose` (R0.1.4) |
| `make tools` / `make tool-<имя>` | Установить линтеры и сканеры закреплённых версий (R0.1.5); с R1.8.1 — cosign, k3d, Kyverno CLI (`tool-kyverno`) |
| `make secrets` | gitleaks по истории (шаг 2, R0.1.5) |
| `make proto-breaking` | `buf breaking` против `BASE_REF` (часть `contracts-check`, R0.1.5) |
| `make migrations-lint` | squawk по разделу Up миграций; применённые миграции не изменены (шаг 6, R0.1.5) |
| `make vuln` | govulncheck и osv-scanner с порогом CVSS 7.0 (шаг 7, R0.1.5) |
| `make sbom` | Перечень состава образа CycloneDX в `dist/` (шаг 8, R0.1.5); с R1.8.1 подписывается и прикладывается к образу `make attest-sbom` |
| `make sec` | gosec, Trivy по образу и по описаниям инфраструктуры (шаг 10, R0.1.5) |
| `make push` | Опубликовать образ (R0.1.5; в CI — только после слияния в `main`) |
| `make ci` | Все шаги конвейера локально (R0.1.5, дополняется) |
| `make changelog` / `make commits-check` | Перепорождить `CHANGELOG.md`; проверить формат сообщений коммитов (R0.1.7) |
| `make gen-ts` | TS-типы клиента из OpenAPI → `packages/api-client/src/schema.gen.ts` (openapi-typescript); входит в `make gen` и `gen-check` (R0.9.1) |
| `make web-install` | `pnpm install --frozen-lockfile`; остальные `web-*` и `gen-ts` вызывают её сами (R0.9.1) |
| `make web-lint` / `make web-test` / `make web-build` | eslint и `tsc --noEmit` во всех пакетах клиента / vitest, с R2.7.2 и jest приложения / сборка `apps/web/dist` (R0.9.1) |
| `make web-dev` | Vite dev server на 5173, `/api` проксируется на приложение (:8000) (R0.9.1) |
| `make clients` | Шаг 13: `gen-ts`, `web-lint`, `web-test`, `web-build`, с R2.7.2 — `mobile-export`; входит в `make ci` (R0.9.1) |
| `make mobile-export` | Пакет JavaScript приложения для Android (Metro, байт-код Hermes) → `apps/mobile/dist` (`expo export`); Android SDK не нужен (R2.7.2) |
| `make mobile-android` | APK приложения локально: `expo prebuild` → `apps/mobile/android`, затем `gradlew $(MOBILE_GRADLE_TASK)` (по умолчанию `assembleRelease`); нужны `ANDROID_HOME` и `JAVA_HOME` (JDK 17); облачная сборка EAS не используется (R2.7.2). С R2.7.4 выпускная сборка подписывается только ключом из `ALVEOLA_SIGNING_STORE_FILE`, `…_STORE_PASSWORD`, `…_KEY_ALIAS`, `…_KEY_PASSWORD`, без них останавливается |
| `make mobile-release` | Подписанные APK (ключ подписи приложения: RuStore, MDM) и AAB (ключ загрузки: Google Play) → `apps/mobile/release` с `SHA256SUMS`; ключи — `ALVEOLA_APP_*`, `ALVEOLA_UPLOAD_*` со сверкой отпечатков `ALVEOLA_*_CERT_SHA256`, версия — `ALVEOLA_VERSION_NAME`, `ALVEOLA_VERSION_CODE`; в CI — только задание `mobile-release` (R2.7.4) |

Ревизия сравнения для `contracts-check`, `migrations-lint` и
`commits-check` задаётся переменной `BASE_REF` (по умолчанию `main`; в
CI — базовая ветка запроса на слияние).

## 5. Конфигурация

Механизм — `13a`, раздел 3.4: значения по умолчанию в коде → файл
(`ALVEOLA_CONFIG_FILE`, необязательный) → переменные окружения.

**Имена переменных.** Префикс `ALVEOLA_`, разделитель уровней — двойное
подчёркивание: `ALVEOLA_PG__DSN` → ключ `pg.dsn`. Одинарное
подчёркивание остаётся частью имени ключа: `ALVEOLA_HTTP__READ_HEADER_TIMEOUT`
→ `http.read_header_timeout`.

**Секреты** имеют тип `config.Secret` (`13a`, раздел 3.4) и в dev
задаются в `.env`, в кластере — из Secret Kubernetes (R0–R1) либо
OpenBao (R2). Кроме четырёх интерфейсов из `13a` тип реализует
`fmt.Formatter`: без него глагол, неприменимый к строке (`%d`), выводит
значение в обход `String()` (R0.2.1).

**Неизвестный ключ — ошибка загрузки** (`ErrorUnused`): переменную
`ALVEOLA_*` нового раздела нельзя задать раньше, чем раздел появится в
структуре.

Разделы конфигурации и задачи, их вводящие:

| Раздел | Ключевые поля | Вводит |
|---|---|---|
| `app` | `env` (`dev`/`staging`/`prod`), `instance_id` | R0.2.1 |
| `http` | `addr`, `support_addr`, `ops_addr`, `read_header_timeout`, `write_timeout`, `shutdown_timeout`, `public_base_url`; `trusted_proxies` (CIDR через запятую — сети балансировщиков, которым доверяется `X-Forwarded-For`, R0.2.2); `web_dir` — каталог сборки веб-клиента, который раздаёт клиентский слушатель (`GET /`, кроме `/api/`; в образе — `/web`, в dev пусто — Vite; каталог без `index.html` — отказ запуска, R0.10.5) | R0.2.1 |
| `log` | `level`, `format` (`json`/`text`) | R0.2.1 |
| `otel` | `endpoint` (пусто — экспорт выключен), `service_name`, `sample_ratio` | R0.2.2 |
| `pg` | `dsn` (Secret), `max_conns`, `migrate_dsn` (Secret, роль владельца) | R0.2.4 |
| `ch` | `addr`, `database`, `user`, `password` (Secret) | R0.3.4 |
| `redis` | `addr`, `password` (Secret), `db`; `master_name`, `sentinel_addrs` (host:port через запятую) — Sentinel: задаются вместе (иначе отказ загрузки), тогда `addr` не используется, клиент — `redis.NewFailoverClient`, пароль Sentinel — тот же `password` (в кластере `alveola`, `redis.data.svc:26379`) | R0.4.2, R2.1.4 |
| `mqtt` | `broker_url` (слушатель сервисов брокера, `mqtt://…:1884`), `client_id` (пусто — `alveola-ingestion-<app.instance_id>`), `username`, `password` (Secret) — подписчик конвейера приёма (R0.3.4); ключи токенов устройств `device_token_secret`, `device_token_ttl` (R0.3.3) удалены в R1.1.4 и отвергаются как неизвестные | R0.3.3, R0.3.4, R1.1.4 |
| `smtp` | `addr`, `from`, `username`, `password` (Secret), `tls` (`none`/`starttls`/`tls`; `none` в `prod` отвергается при загрузке); `alert_recipient` скелета (R0.3.6) удалён задачей R0.8.3 — адресаты оповещений — участники организации, ключ при загрузке отвергается как неизвестный | R0.3.6, R0.8.3 |
| `oidc` | `issuer_url`, `client_id`, `platform_issuer_url`, `platform_client_id` (R0.2.13: проверка токенов обеих областей; хотя бы одна область обязательна процессу `serve` с R0.3.7); `client_secret` (Secret), `redirect_url`, `platform_client_secret` (Secret) (R0.4.1, R0.4.2: вход через BFF). Реализованы `client_secret` и `redirect_url` (R0.4.2; пустой `redirect_url` — вход через BFF выключен, остаётся токен в заголовке; `client_secret` обязателен вместе с ним); `platform_client_secret` (Secret) и `platform_redirect_url` — вход в консоль поддержки через BFF на её слушателе (R1.4.1; `http://localhost:8001/api/v1/auth/callback` во всех окружениях — консоль открывается через `kubectl port-forward`; пустой адрес — только токен сотрудника в заголовке; секрет обязателен вместе с адресом) | R0.2.13, R0.4.1, R1.4.1 |
| `keycloak_admin` | `base_url`, `realm`, `client_id`, `client_secret` (Secret) — административный API области клиентов от сервисной учётной записи `alveola-admin` (`manage-users`, `view-users`); умолчания `http://localhost:8180`, `alveola`, `alveola-admin` | R0.4.3 |
| `session` | `cookie_name` (`__Host-sid`), `ttl` (`8h`, не больше 10 ч — `ssoSessionMaxLifespan` области), `secure` (`true`; `false` допустимо только в `dev` и только с именем без префикса `__Host-` — проверяется при загрузке; кука CSRF тогда `csrf` вместо `__Host-csrf`) | R0.4.2 |
| `crypto` | `master_key` (Secret, 32 байта base64; формат проверяет валидатор `aes256key`, обязательность — сборка `serve`, R0.2.10; он же оборачивает ключи организаций `crypto.TenantKeys`, R0.8.1 — смена мастер-ключа без перешифровки строк `platform.tenant_keys` делает данные организаций нечитаемыми), `hmac_key` (Secret, не меньше 32 байт base64, валидатор `hmac256key`; имитовставка HMAC-SHA256 кодов привязки устройств — `crypto.MACFromConfig`, обязателен процессу `serve` и подкоманде `device import`; смена ключа делает недействительными выпущенные коды, R0.5.1, и ломает поиск дубликатов контактных каналов и проверку кодов подтверждения, R0.8.1) ; `keystore` (`postgres` по умолчанию / `openbao`) — хранилище обёрнутых ключей организаций (порт `crypto.KeyStore`): `platform.tenant_keys` либо OpenBao (раздел `openbao`, G5-19); при `openbao` ключи, ещё не перенесённые из базы, читаются из неё (`alveola data migrate-keys` переносит их) | R0.2.10, R0.5.1, R0.8.1, R2.1.4 |
| `openbao` | `addr` (правило `http_url`; обязателен при `crypto.keystore=openbao`), `role` (роль входа `kubernetes`, в кластере `alveola-app`), `auth_mount` (`kubernetes`), `jwt_path` (токен ServiceAccount с аудиторией `openbao`; в кластере `/var/run/secrets/openbao/token` — проецируемый том шаблона Deployment, `openbao.audience`), `token` (Secret; статический токен вместо входа — только `dev`), `keys_mount` (`alveola-keys`), `timeout` (5s, не больше 30s). Нужен `role` либо `token` | R2.1.4 |
| `webpush` | `vapid_public_key`, `vapid_private_key` (Secret), `subject` (`mailto:` или `https:`) — пара ключей VAPID P-256 в base64url без дополнения (`alveola webpush keys`); три значения задаются вместе (иначе отказ загрузки), все пусты — канал push выключен; пара проверяется при запуске `serve`. В кластере все три — в Secret приложения, не в `config` чарта: задача миграций получает `config` без закрытого ключа | R0.8.6 |
| `rustore_push` | `project_id`, `service_token` (Secret) — проект RuStore Push и его сервисный токен; задаются вместе (иначе отказ загрузки), оба пусты — провайдер выключен (токен RuStore добавить нельзя); `base_url` (`https://vkpns.rustore.ru`, правило `url`; переопределяется только в тестах — поддельный сервер `testkit.NewRuStorePush`). В кластере оба значения — в Secret приложения | R2.7.3 |
| `fcm` | `service_account` (Secret) — ключ сервисного аккаунта Firebase, JSON целиком (`project_id`, `client_email`, `private_key`, `token_uri`); проверяется при запуске `serve`, пусто — провайдер выключен; `base_url` (`https://fcm.googleapis.com`, правило `url`; в тестах — `testkit.NewFCMPush`). Токен OAuth 2.0 (RFC 7523) запрашивается по `token_uri` ключа | R2.7.3 |
| `provisioning` | Точка входа устройств `device.<домен>` (R1.1.2): `addr` (пусто — выключена; в dev `:8443`), `cert_file`, `key_file` (сертификат сервера; перечитываются при изменении), `factory_ca_file`, `device_ca_file` (наборы доверия заводской иерархии и иерархии устройств), `proxy_protocol` (заголовок PROXY обязателен от `http.trusted_proxies`, иначе отказ загрузки); выпуск сертификатов (R1.1.3): `ca_url` (API step-ca, имя — в его `dnsNames`), `ca_root_file` (корень устройств), `ca_provisioner` (`alveola-provisioning`), `ca_provisioner_key_file` (ключ JWK провизионера — файлом: Secret `step-ca-provisioner`, в dev — `make dev-pki`), `certificate_ttl` (2160 ч, не больше), `mqtt_url` (слушатель устройств брокера в ответе bootstrap); отзыв (R1.1.5): `broker_api_url` (HTTP API EMQX, `http://emqx:18083`; в dev — `http://localhost:18083`; с R1.2.3 им же Device Runtime публикует команды устройствам — без адреса команды принимаются и ждут), `broker_api_key`, `broker_api_secret` (ключ API из bootstrap-файла брокера: dev — `deploy/emqx/api-keys.bootstrap`, кластер — Secret `emqx`, ключ `api-keys`; в Secret приложения их дописывает `install.sh`) — обязательны при `addr`; `revocation_ban_ttl` (срок запрета идентификатора клиента при отзыве, по умолчанию 5m, не меньше 90s); ротация (R1.1.6): `rotation_overlap` (окно перекрытия прежнего сертификата, по умолчанию 72h, от 1h до 336h). Пути при загрузке не проверяются — их читает `serve` (задача миграций файлов не монтирует); в кластере переменные задаёт шаблон Deployment чарта, а не `values.config` | R1.1.2, R1.1.3, R1.1.5, R1.1.6 |
| `permify` | `url` (HTTP API, `http://localhost:3476`; правило `http_url`), `token` (Secret, заранее выданный ключ Permify: в кластере у `serve` и задачи миграций — ключ `app`, у публикаторов отношений — `publisher`), `tenant` (`t1` — арендатор Permify один на окружение, изоляция организаций — отношениями схемы), `timeout` (2 с, не больше 30 с: превышение — отказ движка, а не «нет доступа») | R1.3.1 |
| `authz` | `engine` (`embedded` по умолчанию / `permify`; вне dev с `permify` обязателен `permify.token`) — реализация порта авторизации; настройки «разрешать при отказе» нет (10a/06) | R1.3.3 |
| `ratelimit` | `enabled` (`true`) — ограничение частоты клиентского API Gateway: предел организации по тарифу (Trial 50, Basic 100, Pro и Enterprise 300 запросов/с), общее ведро анонимных путей (10 запросов/мин с адреса, 30 с подсети /24, у IPv6 /64), суточный предел дорогих операций (Trial 2, Basic 5, Pro и Enterprise 20); маршруты без организации (`/me/**`, выход) — по пользователю из сессии с пределами Trial (ключ `api:user:<id>`); пределы — таблица тарифов в коде (`internal/gateway/app/ratelimit`), класс операции — `httpin.RateClass`; `replicas` (2, 1–100) — делитель процессного предела реплики при отказе Redis (10a/08) | R1.3.11 |
| `objectstore` | S3-совместимое хранилище (R1.2.1): `endpoint` (host:port; пусто — не настроено; dev `localhost:9100`), `region`, `access_key`, `secret_key` (Secret), `tls` (по умолчанию `true`; `false` — только dev). В кластере адрес задаёт шаблон Deployment (`firmware.objectStore`), ключ — Secret приложения (`install.sh`, `FIRMWARE_S3_*`) | R1.2.1 |
| `firmware` | Обновление прошивки по воздуху (R1.2.1): `bucket` (бакет образов; пусто — сервер OTA выключен, проверка обновления отвечает 204; требует `objectstore.endpoint`), `signing_keys_file` (открытые ключи подписи выпусков `sb-pub-0.pem` + `sb-pub-1.pem` в PEM — только `alveola firmware publish`), `max_attempts` (3, 1–10: предложений образа после неудачной загрузки) | R1.2.1 |
| `datalifecycle` | Выгрузка и удаление данных организации и субъекта (R1.5.2–R1.5.5): `bucket` (бакет архивов выгрузки и журнала уничтожений ключей `key-destructions/`; пусто — выгрузка переходит в FAILED, шаг `tenant_keys` саги удаления отказывает; требует `objectstore.endpoint`; в кластере — `dataLifecycle.bucket` чарта), `export_ttl` (168h, 1h–720h: срок хранения архива), `link_ttl` (15m, 1m–24h: срок подписанной ссылки, которую Gateway выдаёт при чтении заявки), `quiet_period` (2m, 1s–1h: тишина приёма показаний после отвязки устройств удаляемой организации перед удалением показаний) | R1.5.2, R1.5.3 |
| `status` | Сводка состояния платформы (R1.7.2): `webhook_token` (Secret, не короче 32 символов; ключ вебхука Alertmanager `POST /alertmanager/webhook` служебного слушателя, заголовок `Authorization: Bearer`; пусто — вебхук не регистрируется, инциденты объявляет дежурный `alveola status incident open`; в кластере — Secret `alveola-app`, `install.sh`), `dashboard_url` (ссылка на дашборд показателей в ответе `GET /status`; пусто — нет) | R1.7.2 |
| `flags` | `ofrep_url` (OFREP flagd: `http://localhost:8016` в dev, `http://alveola-flagd:8016` в кластере; пусто — все признаки выключены), `timeout` (2s, не больше 10s: превышение — отказ службы, а не «выключено»). Признак вычисляется для организации (`flags.Flags.Enabled(ctx, flag, tenantID)`), признак `corporate-sso` — вход через корпоративный SSO | R1.8.3 |
| `bus` | `max_workers` (50) — одновременно выполняемых доставок внутрипроцессной шины событий (R0.2.9); 10 прежнего умолчания не выдерживали профиль NFR-PERF-4 (P95 «приём → тревога» 29 с при пике 150 показаний/с), 50 — меньше секунды; соединений из пула `pg.max_conns` обработчик ждёт, а не держит; `driver` (`inproc` по умолчанию — dev, тесты модулей, R0–R1 / `kafka` — шина на Kafka, раздел `kafka`; R2.2.2) | R0.10.3, R2.2.2 |
| `kafka` | Шина на Kafka при `bus.driver=kafka` (R2.2.2): `brokers` (host:port через запятую; обязательно при `kafka`), `ca_file` (CA кластера Strimzi в PEM, может содержать несколько сертификатов; перечитывается при изменении), `credentials_dir` (каталог паролей SCRAM-SHA-512: файл `<принципал>`, читается при каждой аутентификации) — оба обязательны вне dev; `auto_create_topics` (только dev: брокер профиля `kafka` compose); `schema_registry_url` (`http://host:port` реестра схем, R2.2.3; обязательно вне dev: тело события в Kafka — Avro в формате Confluent с заголовком `schema_id`; пусто в dev — тело JSON). В кластере все значения задаёт шаблон Deployment чарта (`kafka.enabled`, Secret `alveola-kafka` от `install.sh`), а не `values.config`: `config` получают задача миграций и публикаторы отношений | R2.2.2 |
| `rabbitmq` | Очередь уведомлений на RabbitMQ (R2.4.1): `url` (`amqp://` только в `dev`, иначе `amqps://`; пусто — очередь river, как до R2.4), `username` (обязателен при `url`), `password` (Secret), `ca_file` (корень центра серверов, PEM), `declare_topology` (объявить топологию при подключении: dev и тесты; в `prod` отвергается — топологию ведёт Messaging Topology Operator), `critical_workers` (5), `default_workers` (10) | R2.4.1 |
| `grpc` | `addr` (пусто — gRPC выключен), `shutdown_timeout` (20s), `call_timeout` (5s, срок вызова без своего срока в контексте) — gRPC процесса: монолит обслуживает Tenant, сервис — свой порт (R2.5.1) |
| `services` | `notifications`, `tenant` — адреса выделенных сервисов (`host:port`). Пусто — реализация порта в процессе; задано — gRPC-клиент того же порта. Переключение модуля — одно значение (R2.5.1): оно же выключает потоки модуля в монолите и управляет его правами на схему (`alveola migrate service-access`, R2.5.2); при заданном `notifications` обязательна шина Kafka |

Новый раздел добавляется задачей, которой он нужен, — в структуру
`internal/platform/config/config.go`, в `.env.example` и в эту таблицу.

## 6. Типы и идентификаторы

- **Идентификаторы** — `uuid.UUID` (`github.com/google/uuid`), версия 7
  (`uuid.NewV7()`): упорядоченность по времени снижает фрагментацию
  индексов. В `port`, `domain`, `app` — только `uuid.UUID`; строки
  появляются лишь в адаптерах (HTTP, protobuf, JSON событий).
- **Время** — `time.Time` в UTC. В БД — `timestamptz`, в ClickHouse —
  `DateTime64(3, 'UTC')`.
- **Деньги** (R3) — целые копейки `int64`.
- **Перечисления** — строковые типы с константами в `domain`
  (`type TenantStatus string`), значения — в точности как в
  `06-data-contracts.md` и `.proto` (`ACTIVE`, `PENDING_VERIFICATION`, …).

## 7. Время в бизнес-логике

Вся логика, зависящая от текущего момента (пробный период,
`for_duration`, порог живости, срок приглашения), получает время из
`clock.Clock`, а не вызывает `time.Now()` напрямую:

```go
package clock

type Clock interface{ Now() time.Time }
```

Реализации: `clock.System` и `clock.Fake` (для тестов, с методом
`Advance`). Вводится в R0.2.1. Прямой `time.Now()` допустим только в
`platform/*` для метрик и журналов.

## 8. Ошибки

- Модуль объявляет доменные ошибки в `domain` как значения-сигналы
  (`var ErrTenantNotFound = errors.New(...)`). Адаптеры оборачивают
  ошибки библиотек в доменные (`go-module-structure.md`, раздел 2.2).
- На границе модуля ошибка получает **вид** из `platform/apperr`:

  | Вид | HTTP | gRPC | Когда |
  |---|---|---|---|
  | `NotFound` | 404 | `NotFound` | Ресурса нет **или он вне области действия** (FR-51) |
  | `Invalid` | 422 | `InvalidArgument` | Нарушена валидация входа |
  | `Conflict` | 409 | `FailedPrecondition` | Нарушен инвариант (последний Owner, площадка со ссылками) |
  | `Forbidden` | 403 | `PermissionDenied` | Ресурс в области действия, операция не разрешена |
  | `TenantSuspended` | 403 | `PermissionDenied` | Организация приостановлена или ожидает удаления: изменяющая операция недоступна, чтение доступно (`type` `tenant-suspended`; `tenantctx.CheckStatus`, R0.4.2) |
  | `TenantBlocked` | 403 | `PermissionDenied` | Организация заблокирована администратором либо в неизвестном статусе: доступна только выгрузка данных (`type` `tenant-blocked`, R0.4.2) |
  | `Unauthenticated` | 401 | `Unauthenticated` | Нет сессии или токена |
  | `StepUpRequired` | 401 | `Unauthenticated` | Нужно (повторное) подтверждение второго фактора (FR-2a) |
  | `QuotaExceeded` | 429 | `ResourceExhausted` | Исчерпан лимит тарифа (FR-11a) |
  | `RateLimited` | 429 | `ResourceExhausted` | Ограничение частоты (`apperr.Limited` с состоянием окна: Gateway пишет `Retry-After` и `X-RateLimit-*`, R0.5.3). Заблокированная попытка привязки устройства (FR-14a) — не 429, а `NotFound`, неотличимый от несуществующего устройства |
  | `Unavailable` | 503 | `Unavailable` | Недоступна зависимость, в том числе движок авторизации (R-7) |
  | `BadRequest` | 400 | `InvalidArgument` | Запрос синтаксически некорректен: неверный формат параметра, неразбираемое тело (ответ `BadRequest` контракта, R0.3.7) |
  | `PreconditionFailed` | 412 | `Aborted` | Версия ресурса не совпала с `If-Match`: ресурс изменён другим запросом (`type` `precondition-failed`; изменение правила, R0.7.1) |
  | `PreconditionRequired` | 428 | `FailedPrecondition` | Изменение с обязательным `If-Match` пришло без него (`type` `precondition-required`, R1.3.5) |
  | `PlanFeatureUnavailable` | 403 | `PermissionDenied` | Функция недоступна организации: нет в тарифе либо не включена признаком функциональности (`type` `plan-feature-unavailable`; федерация SSO, R1.8.3). Права у пользователя есть — нет возможности у организации |
  | `Internal` | 500 | `Internal` | Всё остальное |

- Тело HTTP-ошибки — RFC 9457; значения `type` и `title` — из закрытого
  каталога схемы `Problem` в OpenAPI. Отображение вида в тело —
  единственное место, `internal/gateway/adapter/httpin/problem`
  (реализует интерфейс `httpx.ProblemWriter`).
- Ответ `NotFound` для чужого и для несуществующего ресурса **обязан
  совпадать** по `type`, `title`, `status`, `detail`
  (`tenant-isolation.md`, раздел 6). Поэтому `detail` для `NotFound`
  никогда не содержит идентификатор или имя ресурса.
- Причина отказа, которую клиент показывает человеку, — пояснение
  `apperr.Explained(kind, err, detail)`: `problem.Mapper` подставляет его
  в `detail` вместо общего текста вида; у `NotFound` пояснение не
  выводится никогда (R0.4.9). Различает случаи клиент по `type`, а не по
  тексту `detail`.
- Исчерпанный предел тарифа — `apperr.OverQuota(apperr.Quota{Resource,
  Current, Limit}, err, detail)`: 429 `quota-exceeded` с полем `quota`
  (ресурс `devices`, `users` или `sites`, занято, предел; схема
  `QuotaProblem` контракта), а не 409 (FR-11a, R0.4.11). Пределы,
  которые считает модуль tenant, проверяет `quota.Service` в транзакции
  создания объекта под консультативной блокировкой ресурса организации.
- Удаление, которое удерживают ссылки (FR-59), —
  `apperr.Blocked([]apperr.Reference{{Type, ID}}, err, detail)`: вид
  `Conflict` с перечнем удерживающих ресурсов (`Type` — значение перечня
  контракта: `device`, `rule`); `problem.Mapper` отдаёт 409
  `site-not-empty` с полем `blockingReferences` (R1.3.5). Ссылки
  опрашиваются после архивации объекта, а не до неё (`06-data-contracts.md`,
  раздел 4.1.1, п. 2).

## 9. Контекст запроса

- Субъект запроса — `authn.Principal` (`internal/platform/authn`,
  R0.2.13): `UserID`, `TenantID`, `PlatformRole`, `ACR`,
  `AMR`, `AuthTime`, а также `Realm` (область Keycloak: `RealmClient`
  либо `RealmPlatform`), `Subject` (сырой `sub`) и `ExpiresAt`.
  Помещается в `context.Context` middleware Gateway (`authn.WithPrincipal`)
  и читается `authn.FromContext(ctx)`. `UserID` — `sub` токена как UUID:
  идентификатор пользователя платформы совпадает с идентификатором
  учётной записи Keycloak. Роли организации в субъекте нет (поле
  `OrgRole` удалено в R1.3.3: утверждения `role` Keycloak не
  выпускает): права проверяет `platform/authz`, роль для отображения —
  `orgRole` ответа `GET /me`. `PlatformRole` читается только из токена области
  `alveola-platform`, `TenantID` — только из токена клиентской области.
  Утверждения `email`, `email_verified`, `name` — поля `Email`,
  `EmailVerified`, `Name` (R0.4.2). `IdpAlias` — псевдоним корпоративного
  провайдера федерированного входа (утверждение `identity_provider`,
  только область клиентов; пусто — вход через управляемую область,
  R1.8.3). Утверждение `tenant_id` токена
  клиентской области выпускается из атрибута учётной записи Keycloak,
  который видит и меняет только администратор; выставляет его модуль
  identity при добавлении участника (R0.4.1, R0.4.3). Роль организации
  для решений — из `tenants.users` (`authz.RoleSource` модуля tenant,
  R0.4.3); в токен она не выпускается.
- Реализация порта `authz.Authorizer` — по `authz.engine` (R1.3.3):
  `embedded` (`authz.NewEmbedded`, роли — из таблиц модулей на каждый
  запрос) либо `permify` (`permify.NewAuthorizer` под
  `scope.NewCached`: положительные решения `Check` — в Redis на
  `cache.AllowTTL` = 25 с, отказы не кэшируются; сброс по субъекту —
  `gateway.members` при `ROLE_CHANGED`/`REMOVED`, по устройству —
  `gateway.bindings`). Отказ движка — `apperr.Unavailable` (503
  `authz-unavailable`, `Retry-After: 5`). Обработчики Gateway от
  реализации не зависят (`authz.Require`).
- Клиентский API принимает обе схемы контракта (`session.Middleware`,
  R0.4.2): заголовок `Authorization` — токен доступа; иначе — кука
  сессии BFF `__Host-sid`, по которой Gateway разрешает серверную сессию
  (токены в Redis, зашифрованные) и кладёт в контекст субъекта и сессию
  (`session.FromContext`). Контекст организации маршрута с `{orgId}` —
  `tenantctx.Require(ctx)` (`TenantID`, `UserID`, `Status`, `Plan`).
- **Единственный источник `tenant_id`** — субъект, разобранный из
  сессии или токена. Параметр пути `{orgId}` сверяется с ним; при
  несовпадении — `NotFound`, а не `Forbidden` (`tenant-isolation.md`,
  раздел 7).
- Сквозные значения журналов (`trace_id`, `tenant_id`, `user_id`,
  `device_id`) добавляются в `slog` через контекст — `platform/otel`
  (R0.2.2).

## 10. База данных

### 10.1 Схемы, роли, политики

- Одна база `alveola`, схема на контекст (`06-data-contracts.md`,
  раздел 4.2; `13a`, раздел 3.7). Имена таблиц и колонок — в точности как
  в `06-data-contracts.md`, раздел 4.1, в нижнем регистре
  (`TENANTS` → `tenants.tenants`).
- **Групповые роли** (`NOLOGIN`) создаются миграциями: `alveola_app` —
  рабочая роль приложения; служебные роли — по реестру
  `tenant-isolation.md`, раздел 5 (`alveola_binder`,
  `alveola_platform_admin`, `alveola_outbox_publisher`,
  `alveola_validator`, `alveola_invitation_reader`,
  `alveola_tenant_scanner`, `alveola_dlq_writer`,
  `alveola_liveness_seeder`, `alveola_audit_reader`; с R1.1.3 —
  `alveola_provisioner`, строка И-10: выпуск сертификатов устройств, роль
  создаёт миграция `1010301_devices_certificates.sql`; с R1.4.4 —
  `alveola_dlq_reader`, строка И-11: четыре столбца
  `platform.failed_messages` для карточки устройства консоли, миграция
  `1040402_platform_dlq_reader.sql`; с R1.5 — `alveola_outbox_cleaner`
  (R1.5.1: удаление опубликованных записей исходящих таблиц по сроку,
  права выдаёт и `platform.create_outbox`), `alveola_data_eraser`
  (R1.5.3: удаление строк организации из контекста `InSystemTenantTx`
  сагой удаления, только колонка `tenant_id`), `alveola_key_shredder`
  (R1.5.4: удаление версий ключа организации из `platform.tenant_keys` в
  одной транзакции с записью журнала аудита, `pg.EnterAuditWriter`);
  номера строк реестра — по `tenant-isolation.md`), а также
  `alveola_audit_writer` (только `INSERT` в `audit.audit_log`).
- **Пользователи входа** создаются вне миграций —
  `deploy/postgres/bootstrap.sql` (dev, testcontainers) и манифестом
  CloudNativePG `deploy/staging/postgres.yaml` (кластер):
  `alveola_owner` (владелец схем, выполняет миграции) и `alveola`
  (процесс приложения, `NOINHERIT` — умолчание для членства без явного
  `WITH INHERIT`). В кластере `alveola_owner` — владелец initdb, его
  пароль согласует оператор, а в `managed.roles` его нет; у `alveola` в
  `managed.roles` перечислены `inRoles` — все роли, которые ему выдают
  миграции (R1.8.6). **Новая служебная роль добавляется в `inRoles`** в
  той же задаче, что и миграция, иначе оператор отзывает её в каждом
  цикле согласования; сверку делает `TestStep9_ManagedRolesManifest`.
- **Пользователь входа сервиса** (R2.5.1, G1-43): `alveola_<схема>`,
  `NOINHERIT`, с групповой ролью `alveola_svc_<схема>` **с наследованием**
  (своя схема) и служебными ролями **без наследования** — те же правила,
  что у `alveola`. Роль сервиса не входит в `alveola_app`: права и политики
  схемы выдаются группе отдельно, а равенство с `alveola_app` на момент
  выделения сверяет `TestStep13_*`. Пароль — Secret
  `alveola-pg-<схема>`, строка в `managed.roles` — вместе с миграцией.
  Служебная работа сервиса — **свои** служебные роли
  (`alveola_notifications_eraser`, строка И-16; публикатор
  `alveola_ingestion_publisher`, строка И-17, R2.5.3; публикаторы и роли
  удаления Monitoring & Rules и Device Runtime, И-18…И-21, R2.5.4; засев команд
  Device Runtime И-22 и публикатор `devices.outbox` И-23, R2.5.5; публикатор
  `tenants.outbox` И-24 и роли удаления схем `tenants` и `profiles` И-25 и И-26,
  R2.5.6): общие роли монолита
  дали бы сервису права на все схемы. Исключение — `alveola_dlq_writer`
  (И-7, R2.5.2): запись отказа шины одна на всех потребителей, и таблица —
  только на вставку. Публикатор шины сервиса получает свою роль через
  `PublisherOptions.Role`. Если схема модуля переходит к сервису целиком
  (R2.5.4: `rules`, `runtime`), политики удаления И-13 на её таблицах
  снимаются в той же миграции и выдаются роли удаления сервиса.
  Служебная роль, которая читает схему другого сервиса, при выделении
  заменяется вызовом контракта (R2.5.5: засев И-8 — `ListBoundDevices`).
  Задания планировщика по всем схемам (И-12, И-13, И-15) остаются общими
  ролями и с R2.5.6 выдаются только пользователю `alveola_scheduler`;
  у Gateway схемы нет — только журнал доставок своих подписок
  (`alveola_svc_gateway`) и И-7.
- **Схема выделенного модуля** (R2.5.2): права на неё у группы
  `alveola_svc_<схема>`, а не у `alveola_app`; новая таблица такой схемы
  выдаётся группе. Пользователь `alveola` входит в группу с наследованием,
  пока модуль работает в процессе. Членством в ней и в служебной роли модуля
  управляет `alveola migrate service-access` по `services.<модуль>`
  (у конвейера приёма — `services.telemetry_ingestion`, R2.5.3: у него нет
  входящего контракта, и значение — признак, а не адрес), поэтому
  в `inRoles` пользователя `alveola` этих ролей **нет** (`pg.ServiceAccessRoles`):
  оператор вернул бы отозванное. Журнал `platform.bus_deliveries` виден
  сервису только по своим потребителям (политика по префиксу, тому же, что у
  групп Kafka).
- `alveola` входит в `alveola_app` **с наследованием**, а в служебные
  роли — **без наследования**: `GRANT alveola_binder TO alveola WITH
  INHERIT FALSE, SET TRUE` (PostgreSQL 16+). `InSystemTx` переключается
  на служебную роль `SET LOCAL ROLE` внутри транзакции. Если бы
  служебные роли наследовались, их разрешительные политики (например,
  `USING (tenant_id IS NULL)` у `alveola_binder`) объединялись бы через
  `OR` с общей политикой **на каждом** запросе приложения, и рабочая
  роль видела бы все непривязанные устройства.
- Ни одна роль не имеет `BYPASSRLS`; каждая таблица под RLS имеет
  `ENABLE` и `FORCE ROW LEVEL SECURITY` (`tenant-isolation.md`, раздел 3).

### 10.2 Миграции

- PostgreSQL: `migrations/postgres/*.sql`, формат goose
  (`-- +goose Up` / `-- +goose Down`), встроены через `embed.FS`.
  ClickHouse: `migrations/clickhouse/*.sql`, отдельная таблица версий.
- **Номер миграции выводится из идентификатора задачи**, чтобы задачи
  разных этапов не конфликтовали и порядок применения совпадал с порядком
  задач: `R.SS.TT` → `RSSTTNN`, где `NN` — номер миграции внутри задачи.
  Задача R0.2.4, первая миграция → `0020401`; R0.5.2 → `0050201`;
  R1.3.5 → `1030501`. Имя файла:
  `0020401_platform_roles.sql` (номер, схема, суть).
  Исключение (R2.5.1): goose без `AllowMissing` отвергает версию ниже уже
  применённой, а этапы R2 идут не по порядку номеров. Миграция задачи,
  вливаемой после задачи с большим номером, получает номер выше
  применённых: последний применённый этап и `TT = 99` —
  `2079901_notifications_service_user.sql` (R2.5.1, выше `2070302` R2.7),
  `2079902_notifications_service_access.sql` (R2.5.2).
  Идентификатор задачи остаётся в первой строке тела.
- Первая строка тела миграции — комментарий с идентификатором задачи,
  сразу после `-- +goose Up`.
- Раздел Up, содержащий DDL таблиц и схем, начинается с
  `SET LOCAL lock_timeout = '5s';` и `SET LOCAL statement_timeout = '30s';`:
  squawk 2.66 (шаг 6) требует их правилами `require-lock-timeout` и
  `require-statement-timeout` (R0.2.4).
- Роли общие для кластера, поэтому создаются условно (`IF NOT EXISTS` в
  блоке `DO`); функции не получают `EXECUTE` у `PUBLIC` по умолчанию —
  право выдаётся явно (R0.2.4). Миграция журнала аудита откат отвергает
  (R0.2.7).
- Изменение существующей таблицы — только новой миграцией по схеме
  «расширение — сжатие» (`11-cicd-and-environments.md`, раздел 3.1).
  Применённая миграция не редактируется.
- **Изменение существующей таблицы с R1** (в `prod` — данные пилота;
  R1.0.2): расширение и сжатие одного изменения — в разных выпусках
  (выпуск — выкат в `prod`); миграция сжатия начинается строкой
  `-- сжатие: расширение <номер миграции>` после идентификатора задачи и
  несёт `-- squawk-ignore <правило>` с обоснованием; перенос данных —
  Go-миграцией пакетами; индекс по таблице с данными — `CREATE INDEX
  CONCURRENTLY` в файле с `-- +goose NO TRANSACTION` и
  `-- squawk-ignore-file ban-concurrent-index-creation-in-transaction`;
  ограничение — `NOT VALID`, а `VALIDATE CONSTRAINT` — отдельной
  миграцией. Правила и слепые зоны squawk — `11-cicd-and-environments.md`, раздел
  3.1. Пример: задача R1.4.3 добавляет `tenants.tenants.status_reason`
  (G2-9) колонкой без `NOT NULL` — это расширение; `NOT NULL` или
  удаление колонки, если понадобятся, — только задачей следующего
  выпуска.
- Запуск: подкоманда `alveola migrate up|down|status` (R0.2.4) и
  `make migrate`. В кластере — задача Kubernetes до выката (R0.3.9).
- Таблицы очереди river создаются **Go-миграцией** goose, а не
  SQL-файлом: строка `riverMigration(<номер>, "<номер>_<схема>_river.go",
  "<схема>", 0, riverSchemaVersion)` в `goMigrations`
  (`migrations/postgres/river.go`, R0.2.9). Номер — по тому же правилу,
  что у SQL-файлов; целевая версия river закреплена (обновление river —
  новая Go-миграция). Схема и `GRANT USAGE … TO alveola_app` создаются
  SQL-миграцией раньше. Go-миграция river выполняется без общей
  транзакции (river сам применяет каждую свою миграцию в отдельной);
  squawk её не проверяет. Права рабочей роли — поимённо на объекты
  `river_*`. Проверка шага 6 «применённая миграция не редактируется»
  допускает в `river.go` только добавленные строки (новая Go-миграция);
  удалённая или изменённая строка реестра — ошибка. Локально проверка
  выполняется с базой запроса: `make migrations-lint BASE_REF=<база>`
  (с базой, равной текущей ветке, она проходит всегда; R0.4.4).
- Миграции ClickHouse — `migrations/clickhouse` (goose, диалект
  ClickHouse, таблица версий в базе `ch.database`); каждый файл
  начинается с `-- +goose NO TRANSACTION`, имена таблиц — без имени базы
  (тесты получают собственную базу). Запуск —
  `alveola migrate clickhouse up|down|status`; база создаётся, если её
  нет. `make migrate` применяет оба хранилища (R0.3.4).
- Исходящая таблица модуля создаётся вызовом
  `SELECT platform.create_outbox('<схема>')` в миграции модуля
  (`tenant_nullable => true` — у `devices`), а не копией DDL (R0.2.8).

### 10.3 Доступ из кода

- Служебные таблицы платформы без `tenant_id` (журнал доставок шины
  `platform.bus_deliveries`) — через `pg.Pool.InPlatformTx`: рабочая
  роль без контекста организации, таблицы под RLS в ней пусты (R0.2.9).
  Клиенту river пул отдаёт `pg.Pool.RiverDriver()`.
- Таблицы под RLS — только через `pg.Pool.InTenantTx`. Служебные
  операции — `InSystemTx(ctx, role, fn)` с комментарием-ссылкой на
  строку реестра (`// И-1 tenant-isolation.md`); строкам, политика
  которых сверяет контекст (И-1), — `InSystemTenantTx(ctx, role,
  tenantID, fn)`. Роли — константы `pg.Role*` (`pg.SystemRoles`).
  Журнал аудита — только `pg.(*Pool).AuditPool().InTx` (R0.2.4, R0.2.7).
- Политика служебной роли, которой нужно изменять строки с условием
  `WHERE`, разбивается на `FOR SELECT` и `FOR UPDATE`: `UPDATE … WHERE`
  проверяет новую строку и по `USING` политик чтения (R0.2.4, И-1).
- Служебная операция и запись события в исходящую таблицу модуля — одна
  транзакция: после служебной части `pg.LeaveSystemRole(ctx, tx)` (`SET
  LOCAL ROLE NONE`) возвращает `InSystemTenantTx` к рабочей роли с тем же
  контекстом организации, и событие пишется общей политикой; прав на
  исходящую таблицу служебная роль не получает (R0.5.2). Вторая
  служебная роль в той же транзакции — `pg.EnterSystemRole(ctx, tx,
  role)` (`SET LOCAL ROLE`, затем снова `LeaveSystemRole`): так
  перепривязка проверяет квоту под `alveola_binder` с контекстом целевой
  организации и вызывает `devices.rebind` от `alveola_platform_admin`
  (R1.4.5).
- Функция `SECURITY DEFINER` (И-2, `devices.unbind`) выполняется от
  владельца схемы, а таблица под `FORCE ROW LEVEL SECURITY` подчиняет
  политикам и владельца: функции нужны собственные политики для
  `alveola_owner`, ограниченные её операцией; `SET search_path =
  pg_catalog, pg_temp` обязателен (R0.5.4).
- Персональные данные организации в колонках (адреса контактных
  каналов, R0.8.1; далее — журнал аудита, R1.4.2) — шифротекст
  `crypto.TenantKeys`: ключ организации (формат 2, номер версии в
  заголовке) обёрнут мастер-ключом и хранится в `platform.tenant_keys`
  (`crypto/pgkeys`); в связанные данные входят организация и
  идентификатор строки. `TenantKeys` открывает собственную транзакцию —
  шифровать до транзакции модуля, сохранять в ней. Поиск по такому
  значению — имитовставка `crypto.MAC` с меткой области, организацией и
  видом значения в сообщении, а не хеш (FR-28c). Уничтожение ключа
  организации (FR-47a) — R1.5.4.
- Обобщение для колонок персональных данных — `crypto.Field` (R0.10.8):
  метка поля, `Seal`/`Open` (связанные данные — метка и идентификатор
  строки), `Lookup` (имитовставка метки, организации и значения),
  `Equal`. Адрес учётной записи — `tenants.users`, `tenants.invitations`
  (`email_ciphertext`, `email_hmac`; метка
  `tenantdomain.AccountEmailField`) и `profiles.profiles`
  (`email_ciphertext`; `identitydomain.EmailField`); открытых колонок
  адреса нет. Перенос существующих строк в шифротекст — Go-миграция с
  ключами `pgmigrations.Run(…, pgmigrations.WithFieldKeys(master, hmac))`
  (`alveola migrate` передаёт их из `crypto.*`; задаче миграций в
  кластере нужны `ALVEOLA_CRYPTO__MASTER_KEY` и `ALVEOLA_CRYPTO__HMAC_KEY`).
  Миграция данных от имени владельца схем снимает `FORCE ROW LEVEL
  SECURITY` и возвращает его в той же транзакции (R0.10.8).
- Запросы — через сгенерированные модели и построитель Bob; сложные
  запросы допускается писать SQL-строкой через `pgx.Tx`, если она видна
  на ревью целиком.
- Модели Bob порождаются в `internal/<модуль>/adapter/repo/models` (и
  `dberrors`) командой `make gen-db` по схеме после `goose up` (R0.2.5).
  Конфигурация — `bobgen.yaml` рядом с `models`, одна схема на файл:
  `driver: github.com/jackc/pgx/v5/stdlib`, `shared_schema: public`
  (иначе запросы без имени схемы), `aliases` без префикса схемы,
  `type_system: database/sql`. Запросы моделей — через `pg.Bob(tx)`
  внутри единицы работы.

## 11. События

### 11.1 Имена и формат

- Топики и состав полей — `06-data-contracts.md`, раздел 3, без
  изменений: на R0–R1 тот же поток идёт через внутреннюю шину, на R2 —
  через Kafka (`16-roadmap-backlog.md`, раздел 2.1).
- Тип события в Go — структура в `port/events.go` производителя;
  JSON-теги полей совпадают с именами полей Avro-схемы (`snake_case`).
  Время (`timestamp-millis`) — тип `msgbus.Millis`: число миллисекунд UTC
  в JSON, необязательное — `*msgbus.Millis` (`null`); идентификаторы —
  `uuid.UUID`, необязательные поля Avro (`["null", …]`) — указатели без
  `omitempty`, чтобы `null` присутствовал явно (R0.3.2).
- Служебная подкоманда, пишущая события вне процесса `serve`, получает
  публикатор `inproc.OutboxPublisher(outbox.Table("<схема>"), clk)`: он
  только записывает событие в outbox, а передаёт его подписчикам шина
  процесса `serve`, в котором публикатор той же таблицы зарегистрирован
  (`bus.Publisher`, R0.3.2).
  На R0–R1 тело хранится в outbox как `jsonb`; на R2 тот же набор полей
  кодируется Avro.
  С R2.2.3 outbox по-прежнему хранит JSON, а Avro-кодирование выполняет
  адаптер Kafka на границе: запись — схемой топика из каталога бинаря
  (`gen/avro`) с идентификатором из реестра (байт `0x00`, int32 BE,
  Avro binary; заголовок `schema_id`), чтение — схемой записавшего с
  проекцией на схему каталога; тело не в формате Confluent читается как
  JSON. Шина регистрирует схемы не сама: регистрирует задача миграций
  (`alveola migrate schemas`). Тело, не проходящее схему топика, — отказ
  записи и остановка outbox таблицы (`TestEventBodiesMatchAvroSchemas`
  в `cmd/alveola` сверяет типы событий со схемами).
- Исключение из «без `omitempty`»: поля структуры, представляющей
  объединение записей Avro (`Recipient` = `RecipientUser |
  RecipientAddress`, `06`, раздел 3.7), — указатели с `omitempty`:
  вариант объединения выбирается по составу полей, и `null` полей
  другого варианта сделал бы тело непригодным ни для одного (R2.2.3).
- Заголовки конверта (`06-data-contracts.md`, раздел 3.0) — колонки
  outbox: `event_id`, `event_type`, `tenant_id`, `partition_key`,
  `traceparent`, `occurred_at`. В таблице `*.outbox` (`06`, раздел
  4.1.2) `event_id` — колонка `id`, `partition_key` — `relation_key`,
  `occurred_at` — `created_at`; `event_type`, `topic` и `traceparent` —
  собственные колонки (R0.2.8).
- Ключ партиционирования — «организация + устройство» (NFR-SCAL-1):
  `tenant_id:device_id`, для событий без устройства — `tenant_id`;
  формирует `msgbus.PartitionKey(tenantID, deviceID)` (R0.2.9).
- Событие, у которого `06-data-contracts.md` задаёт топик, ключ и
  потребителей, но не поля, получает поля в `port/events.go`
  производителя с обоснованием в комментарии; расхождение передаётся в
  R0.10.6 (`tenant.member.changed.v1`, R0.4.3; `tenant.status.changed.v1`,
  R0.4.4).

### 11.2 Доставка

- Публикация только через outbox в той же транзакции, что и доменное
  изменение (`transactional-outbox.puml`). Прямой вызов потребителя из
  обработчика запрещён. Модуль публикует через `msgbus.Publisher`,
  полученный из шины для своей схемы (`bus.Publisher(outbox.Table("rules"))`),
  и подписывается `bus.Subscribe(msgbus.Subscription{Topic, Consumer,
  Handler})` до запуска приложения (R0.2.9).
- Отношения движка авторизации — записи вида `RELATION` той же
  исходящей таблицы модуля-владельца (`tenants`, `devices`),
  `relation.Writer` (`internal/platform/authz/relation`) в транзакции
  доменного изменения: тело — изменение `{delete, write}` в терминах
  Zanzibar, ключ — «ячейка» однозначного отношения
  (`organization:T#role@user:U`, `device:D#organization`,
  `device:D#site`). Шина `serve` берёт из таблиц только `DOMAIN_EVENT`
  (`outbox.PublisherOptions.Kinds`), записи `RELATION` переносит в
  Permify отдельный процесс `alveola outbox-publisher tenant|device`
  (Deployment `alveola-<вид>-outbox-publisher`, секрет
  `alveola-publisher`); запись, не соответствующая схеме, — в
  `platform.failed_messages` (`authz.relations`, `SCHEMA_INVALID`) с
  отметкой опубликованной (R1.3.2). Тот же процесс сверяет таблицы
  своего владельца данных с движком (`outbox.Check` `authz_relation`:
  `internal/tenant/app/relations`, `internal/device/identity/app/relations`)
  при запуске и раз в 15 минут; новый тип отношений модуль добавляет и
  в запись, и в сверку (R1.3.4).
- Потребитель идемпотентен по `event_id`: повтор доставки не меняет
  результат (river даёт at-least-once, `13a`, раздел 5). Шина отсекает
  повтор по `(consumer, event_id)`, но падение между эффектом
  обработчика и отметкой доставки даёт повтор — эффект обработчика
  обязан быть идемпотентным.
- Отказ из-за дефекта данных — в `platform.failed_messages`
  (NFR-REL-2); транзиентный — повтор с отсрочкой. Обработчик помечает
  дефект `msgbus.Defect(class, err)` (разбор тела — `msgbus.Decode[T]`,
  ошибка вида `apperr.Invalid` — тоже дефект); прочие ошибки
  повторяются, по исчерпании попыток — в DLQ с `replayable = true`.
  Потоки вне шины (приём телеметрии) пишут DLQ через
  `msgbus.DeadLetterSink` (R0.2.10).
- Шина на Kafka (R2.2.2, `internal/platform/msgbus/kafka`) — та же
  пара портов: подписка — группа потребителей с именем `Consumer`
  (префикс имени — принципал Kafka контекста: `notification.` →
  `notifications`, `monitoring.` → `monitoring-rules`, …,
  `cmd/alveola/bus.go`; права на группы в `kafka-users.yaml` — тем же
  префиксом), публикатор исходящей таблицы — принципал её владельца.
  Новый потребитель берёт имя с префиксом своего контекста, новый
  топик — ресурс `KafkaTopic` и права в `kafka-users.yaml`, иначе
  `serve` с `bus.driver=kafka` не запускается (проверка прав подписок).
  Сброс процессного кэша на каждой реплике — подписка с
  `Broadcast: true` (без группы, чтение с конца; внутрипроцессная шина
  доставляет её один раз).
- Очереди неразобранных на Kafka (R2.2.4) — топики `<топик>.dlq.vN`
  рядом со строкой `platform.failed_messages`; обе записи делает
  `DeadLetterSink` шины (`bus.DeadLetters()`, конвейеру приёма — тоже он).
  Новый топик получает очередь и строку таблицы `06`, раздел 3.8, ресурс
  `KafkaTopic` очереди и право записи читателям топика в
  `kafka-users.yaml`, читать очередь может только `dlq-replay`
  (`alveola dlq replay`, `13-runbook.md`, раздел 4.10). Сверка —
  `TestDeadLetterManifests`.

## 12. Тесты

| Вид | Где | Тег сборки | Команда |
|---|---|---|---|
| Модульные | `*_test.go` рядом с кодом | — | `make test` |
| Интеграционные | `*_integration_test.go` рядом с кодом | `integration` | `make test-integration` |
| Изоляционные | `test/isolation/` | `isolation` | `make test-isolation` |
| Контрактные (Schemathesis) | `test/contract/` | `contract` | `make test-contract` (R0.3.7) |
| Сквозные | `test/e2e/` | `e2e` | `make test-e2e` (R0.10.2) |
| Нагрузочные | `test/load/` | `load` | `make load-seed`, `make load-test` (R0.10.3); расчёты отчёта без тега — в `make test` |
| Учебное восстановление | `test/e2e/restore_test.go` | `e2e` и `restore` | `make restore-drill` (R0.10.4), `make pitr-drill` (R1.8.2); `make test-e2e` эти шаги не запускает |

- Утверждения — `testify/require` (прерывает тест) и `testify/assert`.
- Контейнеры поднимает `internal/platform/testkit` (R0.1.6):
  `testkit.Postgres(t)`, `testkit.ClickHouse(t)`, `testkit.Redis(t)` и
  т. д. Один контейнер на пакет через `TestMain`; каждый тест получает
  свою базу из шаблона, поэтому тесты не влияют друг на друга.
  Пакет с интеграционными тестами объявляет
  `func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }`.
  Функции: `Postgres(t) string` — DSN пользователя `alveola` к свежей
  базе; `PostgresDatabase(t) PostgresDB` — та же база со всеми DSN
  (`AppDSN`, `OwnerDSN` для миграций, `AdminDSN` суперпользователя для
  проверок); `ClickHouse(t) ClickHouseDB` (`Addr`, `Database`, `User`,
  `Password`, `Options()`); `Redis(t) RedisDB` (`Addr`, `DB`,
  `Options()`; пул из 16 логических баз); `EMQX(t) EMQXBroker`
  (`BrokerURL` — `mqtts://localhost:…`, `Addr` — слушатель устройств с
  mTLS; `InternalURL`, `InternalAddr` — слушатель сервисов;
  `DashboardURL`; `ServiceUsername`, `ServicePassword` — брокер запущен с
  конфигурацией `deploy/emqx`, R0.3.3; устройство — сертификатом `PKI`:
  `DeviceTLS(t, deviceID)` — конфигурация TLS, `DialDevice(t, deviceID)`
  — соединение, `ClientTLS(cert...)` — с произвольным сертификатом,
  R1.1.4; `Authorize(t, h)` —
  обработчик авторизационного hook брокера до конца теста, без него hook
  отвечает `ignore`; тесты с `Authorize` не параллельны, R0.6.1;
  `Presence(t, h)` — обработчик вебхука присутствия `POST
  /broker/presence` (правило `device_presence`), без него вебхук отвечает
  204; тесты с `Presence` не параллельны, R1.2.5); `Keycloak(t) KeycloakServer`
  (`BaseURL`, `AdminUser`, `AdminPassword`); `Mailpit(t) MailpitServer`
  (`SMTPAddr`, `APIURL`; `Search(ctx, "to:<адрес>")`, `Text(ctx, id)`,
  `WaitFor(t, адрес, n, срок)` — у каждого теста свой адрес получателя,
  R0.3.6); `OIDC(t) *OIDCProvider` — поставщик идентичности в httptest
  с областями dev (`Config()` — раздел `oidc`, `Token(t, user, tenant)` —
  токен доступа области клиентов, `Sign(t, claims)` — произвольный),
  R0.3.7; `StaffToken(t, sub)` — токен сотрудника поддержки области
  `alveola-platform` с ролью `platform:support` и вторым фактором,
  подтверждённым сейчас (R1.4.1). `PKI(t) *TestPKI` — PKI устройств теста той же структуры, что
  `deploy/pki/pki.sh` (корень и промежуточный центр устройств, корень и
  центр серверов, отдельные заводской корень и промежуточный центр; файлы
  `PKIFile*` в `Dir`, ключ провизионера `ProvisionerKey`;
  `DeviceCert(t, deviceID)` — операционный сертификат напрямую центром,
  `ServerTLS`, `ServerPool` — корень серверов, `DevicePool` — корень
  устройств; заводские сертификаты —
  `domain.SignFactoryCertificate` модуля provisioning заводским центром
  PKI); `StepCA(t) StepCAServer` (`URL`, `RootFile`, `Provisioner`,
  `ProvisionerKey`, `PKI`) — step-ca с `deploy/step-ca`, R1.1.1.
  `ObjectStore(t) ObjectStoreBucket` — новый бакет в общем на пакет
  RustFS (`Endpoint`, `Bucket`, `AccessKey`, `SecretKey`; `Config()` —
  раздел `objectstore`); `FirmwareImage{Version, SecureVersion, …}.Build()`
  и `SignFirmware(t, img, keys...)` — синтетический образ приложения
  ESP32-S3 с подписью Secure Boot v2, `FirmwareSigningKey(t, i)`,
  `FirmwarePublicPEM` — ключи подписи выпусков теста, R1.2.1 (с R1.8.5
  блок подписи несёт R⁻¹ и M′, как у espsecure: дайджест ключа блока равен
  `domain.KeyDigest` ключа — тому, что прожигается в eFuse). Эмуляция
  устройства партии для обновления по воздуху — `sim.Update`
  (`test/devicesim/sim`: логика прошивки, выжженные дайджесты, eFuse
  `SECURE_VERSION`, неисправность `sim.FaultSelfTest`; исход в отчёте —
  значение контракта, `sim.WireOutcome`), R1.8.5.
  `Flagd(t, flags) FlagdServer` — flagd на тест с файлом признаков
  `flags` (`OFREPURL`, `Config()` — раздел `flags`, `SetFlags(t, flags)` —
  замена файла без перезапуска); `TenantFlags(t, flag, tenants...)` —
  файл, где логический признак включён перечисленным организациям;
  `KeycloakServer.CorporateIdP(t, claims)` — корпоративный провайдер
  организации отдельной областью того же Keycloak (`MetadataURL`,
  `SAMLMetadataURL` — по внутреннему адресу `KeycloakInternalURL`,
  `AddUser`, пароль `CorpUserPassword`; `claims` — фиксированные
  утверждения провайдера), браузер теста переводит запросы на внутренний
  адрес Keycloak на адрес хоста; `KeycloakAdmin.Request` — произвольный
  запрос административного API (R1.8.3).
  `Permify(t) PermifyTenant` — новый арендатор Permify со схемой
  отношений в общем на пакет контейнере (`URL`, `Token`, `Tenant`,
  `SchemaVersion`; `Config()` — раздел `permify`, `Client(t)` — клиент
  `authz/permify`), R1.3.1.
  `OIDCProvider.MFAToken(t, user, tenant)` — токен со вторым фактором
  (`acr: mfa`, `amr: [pwd, otp]`) для операций с повышенной
  аутентификацией (FR-2a), R1.5.3; `KeycloakAdmin.RequireUserDeleted(t,
  realm, id)` — учётной записи нет (404), R1.5.3; `BackupPostgres(t, db)
  (restore func())` — «резервная копия» базы теста клоном `CREATE
  DATABASE … TEMPLATE` (приложение теста на время копии остановлено) и
  её восстановление на место базы — учение восстановления, R1.5.4.
  Keycloak с R0.4.1 импортирует области `deploy/keycloak` (имена —
  константы `KeycloakClientRealm`, `KeycloakPlatformRealm`,
  `KeycloakBFFClient`, `KeycloakSupportClient`, `KeycloakAdminClient`) с
  тестовыми секретами клиентов (`BFFClientSecret`, `SupportClientSecret`,
  `AdminClientSecret`) и письмами в свой Mailpit (`KeycloakServer.Mailpit`;
  адрес SMTP в сети Docker — `MailpitServer.InternalSMTPAddr`);
  `Issuer(realm)`, `Token(t, realm, form)`, `Exchange(…)` — обмен кода,
  `AuthorizeURL(…)`; `Admin()` — административный API: `CreateUser(t,
  realm, KeycloakUser{…, OTPSecret, RealmRoles, Attributes})`,
  `User`, `AllowRedirect`, `CreateClient` (R0.4.6);
  `KeycloakRequest(t, …)` — произвольный запрос. `NewBrowser(t)` —
  HTTP-клиент с кукой без автоматических перенаправлений: `Get`,
  `PostForm`, `Do`, `Login`/`Register` проходят формы Keycloak (пароль,
  код TOTP, регистрация); `TOTP(secret, at)`, `PKCE()`. Куки `Secure`
  Keycloak и BFF банка браузера отдаёт и по `http://`. `OIDC(t)` с
  R0.4.2: `BFFConfig(redirectURL)` — раздел `oidc` с входом через BFF;
  токен содержит `email`, `email_verified`, `name`.
  Шаблон базы PostgreSQL содержит все миграции, служебную
  таблицу-образец `testkit.tenant_probe` (R0.2.4) и исходящую
  таблицу-образец `testkit.outbox`, созданную `platform.create_outbox`
  (R0.2.8); новые файлы `testkit/sql/*.sql` выполняются в шаблоне в
  порядке имён (как в `scripts/gen-db.sh`). Таблицы river в отдельной
  схеме базы теста — `postgres.MigrateRiverSchema(ctx, db.OwnerDSN,
  "<схема>")` (R0.2.11).
- Фикстура двух организаций — `testkit.TwoTenants(t, db PostgresDB)
  Tenants` (R0.2.6): `tenant-A` и `tenant-B` (`Tenant{ID, Name, Probes,
  AuditIDs, OutboxIDs, DeviceIDs, RuleIDs, AlertIDs}`: строка
  `tenants.tenants` — R0.3.1, привязанное устройство — R0.3.2, правило,
  открытая тревога и состояние оценки — R0.3.5; владелец — строка
  `tenants.users` и профиль `profiles.profiles`, `UserIDs` — R0.4.3;
  ключ организации `platform.tenant_keys` и подтверждённый канал EMAIL
  владельца `notifications.contact_channels` с настоящим шифротекстом —
  `KeyVersions`, `ChannelIDs`, R0.8.1: мастер-ключ и ключ имитовставки
  фикстуры и тестов — `testkit.TestMasterKey`, `testkit.TestHMACKey`;
  пустая площадка `tenants.sites` — `SiteIDs`, R1.3.5: устройство
  фикстуры не закреплено; принятая команда смены интервала устройства в
  `runtime.device_commands` — `CommandIDs`, R1.2.3), далее — с пользователями
  (`10-test-strategy.md`, раздел 5, шаг 1). Каждая задача,
  добавляющая ресурс организации, дополняет фикстуру; задача, создающая
  объекты строки реестра служебных доступов, добавляет её проверку в
  `test/isolation/step9_registry_test.go`. Строка реестра считается
  существующей, когда у её роли есть права или политика на таблицах
  строки, а не когда существует таблица: одна таблица обслуживает
  несколько строк (`devices.devices` — И-1, И-4, И-8; R0.3.1).
- Тесты, записывающие показания в ClickHouse, задают время от текущего
  момента, а не фиксированной датой: у таблиц показаний и агрегатов TTL по
  `retention_days` строки (R0.6.5), и строка с давней датой удаляется при
  слиянии частей — тест, проходивший в день написания, падает через две
  недели.
- Моки портов — mockery, в `mocks/` рядом с интерфейсом; ручные моки не
  пишутся. Порт добавляется в `.mockery.yaml`, моки порождает
  `make gen-mocks`; тесты с моками — во внешнем пакете `<пакет>_test`
  (пакет `mocks` импортирует пакет порта, R0.2.12).
- Имена тест-кейсов из документов комплекта (`TC-NFR-REL2-01`,
  `TC-FR14-03`) указываются в имени теста:
  `func TestBinder_TC_FR14_03(t *testing.T)`.

## 13. Наблюдаемость

- Журналы — `log/slog`, JSON в `staging`/`prod`, текст в dev.
  Сообщения на русском, ключи — `snake_case` на английском.
- Метрики — `alveola_<модуль>_<имя>_<единица>`
  (`alveola_ingestion_messages_total`,
  `alveola_pipeline_alert_latency_seconds`). Метки — только с
  ограниченным числом значений: никаких `device_id` и `tenant_id` в
  метках (`13a`, раздел 7).
- Имя спана HTTP — из `r.Pattern` (`13a`, раздел 3.1).
- Оповещения — правила Prometheus в `deploy/monitoring/prometheus/<область>.rules.yaml`
  с тестами `<область>.rules.test.yaml` рядом. Имя оповещения —
  идентификатор реестра (`alert: AL-INGEST-LOSS`, Prometheus 3 допускает
  дефис), метка `severity` (`critical`/`warning` — уровень реестра),
  аннотации `summary`, `description`, `runbook` (номер и название
  плейбука `13-runbook.md`). Записи (`record`) — `alveola:<показатель>:<окно>`
  (R0.6.4).
- Ряды HTTP — только otelhttp (`httpx.Trace`): гистограмма
  `http_server_request_duration_seconds` с метками `http_route` (шаблон пути
  без метода), `http_request_method`, `http_response_status_code`;
  отдельного счётчика запросов нет — `_count` гистограммы. Модуль ядра
  операции — по `http_route` из путей контракта: записи
  `alveola:http_*{module}` и `alveola:api_*` (клиентский API без консоли
  поддержки и точки входа устройств) порождает `make gen-monitoring`;
  новый путь, не подошедший ни под одно правило `scripts/gen-module-rules.py`,
  — отказ генератора (R1.7.1).
- Дашборды Grafana — код: `deploy/monitoring/grafana/<имя>.json` (модель
  Grafana 12, без `id`, источник — переменная `datasource`), в интерфейсе не
  правятся. Запрос панели — по записям правил либо по рядам, которые
  действительно отдаёт приложение; это проверяет `make lint-dashboards`
  (имена рядов из кода — по правилам экспортёра: единица `s` →
  `_seconds`, счётчик → `_total`; правила закреплены
  `TestMetricsHandler_PrometheusNames`). Отметки выпусков — аннотация по
  записи `alveola:release_started:5m` (новая `service_version` в
  `target_info`), а не вызов API Grafana из конвейера (R1.7.1).
- Новое оповещение — правило в `deploy/monitoring/prometheus` с тестом
  promtool «тихо» и «срабатывает» (аннотации — целиком, как в выводе),
  строка реестра 07 и таблицы 3.1 `13-runbook.md`; ряды выражения обязаны
  существовать (`make lint-dashboards` проверяет и правила, R1.7.3). Если
  `$value` берётся из записи другой группы правил — левым операндом `and`
  ставится запись короткого окна (группы вычисляются независимо).
  Показатели R1.7.3: `alveola_dependency_up{dependency}` (проверки
  готовности, `httpx.Health.Instrument`), `alveola_device_ca_expiry_timestamp_seconds{ca}`,
  `alveola_device_certificates_active`/`_expiring`
  (`provisioning/adapter/expiry`), `alveola_runtime_offline_detection_seconds`
  (`liveness.Sweeper.WithMetrics`, только `HEARTBEAT_TIMEOUT`),
  `alveola_audit_write_failures_total` (`AuditRepo.WithMetrics`).
- Трассы и журнал — OTLP в OTel Collector пространства имён
  `observability` (`config.otel.endpoint`, `deploy/observability`); метрики
  в Collector не идут — их опрашивает Prometheus. Exemplar гистограмм
  (`trace_id`, `span_id`) отдаются только в формате OpenMetrics, Prometheus
  опрашивает в нём. ПДн (почта, телефон, push-токены, значения телеметрии)
  в атрибутах спанов и журнала не пишутся; Collector дополнительно удаляет
  ключи по шаблону имени и маскирует похожие значения — это страховка, а не
  разрешение. Цель опроса приложения несёт метки `namespace`, `pod` и
  `rollouts_pod_template_hash` (анализ выката по ревизии); в выражениях
  правил и дашбордов допустимы (`TARGET_LABELS` `scripts/check-dashboards.py`)
  (R2.6.1).
- Показатель Каталога SLO с целью за 30 суток — строка
  `deploy/monitoring/slo/catalog.yaml` и таблицы `07-slo-catalog.md`,
  раздел 2.4, а не ручное правило: записи
  `alveola:slo_errors:ratio_rate<W>{slo}`, `alveola:slo_burn_rate:<W>{slo}`
  (W — 5m, 30m, 1h, 2h, 6h, 1d, 3d) и оповещения порождает `make
  gen-monitoring`. Вид — `events` (шаблоны `errors`/`total` с `{window}`)
  либо `time` (выражение `bad` 0…1; отсутствие опроса доступности
  заменяется единицей явно: `or on () vector(0)`; первые 2 минуты работы
  Prometheus показатель вида `time` не пишется — условие генератора
  `WARMUP`, в тестах `promtool` нужен ряд
  `process_start_time_seconds{job="prometheus"}`). Критический уровень —
  поле `page` (идентификатор реестра 07, раздел 2.3; несколько показателей
  с одним `page` — одно правило), иначе только `AL-SLO-BUDGET`. Метка `le`
  классических гистограмм в Prometheus 3 — `"30.0"`, а не `"30"`: в
  выражениях — `le=~"30(\\.0)?"` (R2.6.2).
- Маршруты Alertmanager — по `severity`: `critical` — вызов дежурного в
  часы реакции R2 и мессенджер, `warning` — задача; `status_page` — сводка
  состояния поверх уровня. Новый получатель — вебхук с `url_file` из
  Secret `alveola-oncall` и проверка `amtool config routes test` в
  `make lint-alerts` (R2.6.2).

## 14. HTTP

- Сервер генерируется oapi-codegen в режиме `std-http-server` со
  `strict-server`: обработчики получают типизированный запрос и
  возвращают типизированный ответ, что делает их проверяемыми без
  `httptest`.
- Префикс пути — `/api/v1` (из `servers` OpenAPI). Клиентские пути и
  `/support/**` обслуживаются **разными слушателями** (`http.addr` и
  `http.support_addr`): отдельный периметр консоли (T-71) задаётся
  с первого релиза, а не на R1.
- Middleware в порядке применения: `Recoverer` → `RequestID` → `otelhttp`
  → журнал запроса → аутентификация → контекст организации → обработчик.
- **Нереализованные операции.** Строгий интерфейс требует реализации
  всех операций контракта, а реализуются они по задаче на операцию.
  Сервер Gateway (`httpin.Server`) встраивает `httpin.Unimplemented` —
  порождённый `scripts/gen-unimplemented.sh` при `make gen-api` тип с
  методом каждой операции, отвечающим `apperr.NotFound` (404
  `not-found`: каталог `Problem` закрыт, типа и ответа 501 в контракте
  нет; в журнал — предупреждение с `operationId`). Задача, реализующая
  операцию, объявляет её метод у `httpin.Server` — он затеняет
  встроенный, — и добавляет блок операции в `test/contract/schemathesis.toml`
  (R0.3.7).
- Операция, реализация которой отложена, а запрет по роли уже требуется
  историей (изменение подписки до оплаты R3, US-209), объявляется
  методом `httpin.Server`, который сначала проверяет право
  `x-required-permission` (`authorize`: вне области действия — 404, без
  права — 403) и только потом возвращает `notImplemented` (404). Иначе
  роль без права получала бы «операции нет» вместо отказа, и запрет не
  проверялся бы (R0.4.10).
- Маршруты операций регистрирует `httpin.Register` прямо в mux
  слушателя (шаблон маршрута — имя спана); аутентификация оборачивает
  каждый маршрут **до** разбора параметров. Неразбираемый параметр —
  `apperr.BadRequest`; пустое значение параметра запроса равно его
  отсутствию (R0.3.7).
- Изменяющие операции принимают заголовок `Idempotency-Key`
  (правило 5 OpenAPI); реализация — в задаче, где появляется первая
  такая операция (R0.4.3). Реализация — `idem.Guard`
  (`internal/gateway/adapter/idem`, Redis), подключённый
  `Options.Idempotency` ко всем аутентифицированным операциям, кроме
  `GET`/`HEAD`: ключ записи — организация, пользователь и ключ клиента;
  метод, путь и SHA-256 тела — в значении. Повтор — сохранённый ответ
  с заголовком `Idempotent-Replayed: true`; тот же ключ с другим
  запросом и повтор, пока первая попытка выполняется (60 с), — 409;
  ответ 5xx ключ освобождает, 2xx и 4xx хранятся 24 часа. Ключи
  денежных операций (R3) — та же `idem.Store` в PostgreSQL.
- Регистрация маршрутов — `httpin.Register(mux, si, pw, logger,
  httpin.Options{…})` (R0.4.2–R0.4.6): `Auth` — аутентификация операций
  с `security` контракта; `Tenant` — контекст организации маршрутов с
  `{orgId}` (`tenantctx.Binder.Middleware`: сверка с субъектом и
  состояние организации до прав, кэш 5 минут); `Idempotency`;
  `Public` — собственные обработчики операций с `security: []` (вход
  BFF, восстановление доступа), без аутентификации; `Custom` —
  собственные обработчики аутентифицированных операций, которым строгий
  ответ не подходит (кука в ответе); `StepUp` — шаблон маршрута →
  `authn.RequireStepUp` для операций с необратимыми последствиями
  (FR-2a); `Include` — какие операции регистрировать на слушателе
  (клиентский — всё, кроме `httpin.IsSupport`, слушатель консоли —
  только они). Порядок обёрток: `Auth` → `StepUp` → `Tenant` →
  `Idempotency` → обработчик.
- Ограничение частоты прикладного уровня — `platform/ratelimit`
  (Redis, фиксированное окно с блокировкой по времени, несколько ключей
  одним Lua-сценарием; время — `clock.Clock`): попытки привязки
  устройства по пользователю, организации и адресу (счётчик по
  устройству — в `devices.device_claims`), восстановление доступа по
  адресу и подсети обратившегося. Отказ Redis — проверка без его
  измерений и запись в журнал (13a, раздел 11.5). Предел вызовов API
  организацией по тарифу (middleware Gateway, 10a/08) на R0 не
  реализован (R0.5.3).
- Изменение с обязательным `If-Match` (правила, R0.7.1): версия ресурса
  отдаётся заголовком `ETag` карточки и ответа изменения; несовпадение —
  `apperr.PreconditionFailed` (412). Версия — хеш изменяемых полей, а не
  время изменения: два изменения в одну микросекунду (и при поддельных
  часах теста) дали бы одну версию. Поле версии и ожидаемая версия
  передаются портом модуля (`ThresholdRule.etag`,
  `UpdateRuleRequest.if_match`; площадки — `Site.etag`,
  `RenameSiteRequest.if_match`, R1.3.5). Отсутствие заголовка —
  `apperr.PreconditionRequired` (428, а не 400): `paramError` в
  `httpin/handler.go` отображает `api.RequiredHeaderError` для
  `If-Match`; у операции в `test/contract/schemathesis.toml` —
  `checks.missing_required_header.expected-statuses = [400, 428]`
  (R1.3.5).
- Числа контракта без `format` oapi-codegen отображает в `float32`;
  пороги и значения, которые сравниваются или хранятся в `float64`,
  получают в `api/overlay.yaml` `x-go-type: float64` (R0.7.1). Поля
  частичного изменения, где `null` и отсутствие различаются, —
  `x-go-type: json.RawMessage` с `x-go-type-skip-optional-pointer`
  (указатель декодер JSON при `null` обнуляет).
- Служебный слушатель (`http.ops_addr`) кроме зондов и `/metrics`
  обслуживает авторизационный hook брокера MQTT `POST /broker/authz`
  (R0.6.1) и список отзыва сертификатов устройств `GET /pki/device.crl`
  (R1.1.5; его адрес — в `crlDistributionPoints` каждого операционного
  сертификата): их спрашивает только брокер изнутри кластера, наружу порт
  не публикуется (NetworkPolicy чарта: Prometheus и поды EMQX). С R1.7.2
  там же — вебхук Alertmanager `POST /alertmanager/webhook` (оповещения с
  меткой `status_page` → инциденты сводки состояния платформы; ключ
  `status.webhook_token`).
- Сводка состояния платформы `GET /status` (R1.7.2) — операция без
  аутентификации (`Options.Public`, `httpin.NewPlatformStatus`), порт
  `adminport.PlatformHealth` модуля admin; инциденты и окна обслуживания —
  таблицы `audit.platform_incidents`, `audit.maintenance_windows`
  (`InPlatformTx`), а не запрос к Prometheus. Оповещение для страницы
  состояния — метка `status_page` (`outage`/`degraded`), необязательная
  `incident_severity` и аннотация `public_summary` (проверяет
  `scripts/check-alerts.py`).
- Путь контракта, совпадающий с шаблоном соседней операции
  (`…/devices/status` и `…/devices/{deviceId}`), получает явные маршруты
  405 для необъявленных методов (`httpin.shadowedPaths`, R0.5.5).
- Вход через корпоративный SSO (R1.8.3): `startLogin` с `idpAlias` и
  возврат с токеном, несущим `identity_provider`, допускает
  `session.Federation` (`session.WithFederation`;
  `onboarding.Federation` → `IdentityService.CheckFederatedLogin`): до
  перенаправления — признак `corporate-sso`, тариф Enterprise, провайдер
  включён; после возврата — ещё организация учётной записи = организация
  псевдонима `sso-<tenant_id>` и домен адреса; при каждом обновлении
  токенов федерированной сессии — повторно. Отказ — перенаправление на
  страницу входа веб-клиента `/login?error=sso_unavailable` (до) либо
  `sso_denied` (после; сессия Keycloak завершается), а не тело
  problem+json. Настройки федерации (`/organizations/{orgId}/sso`) — право
  `organization.manage_billing`, порт `identityport.Identity`
  (`Deps.Identity`).
- Изменяющий запрос с кукой сессии BFF обязан нести `Origin` из
  разрешённых (`http.public_base_url`, источник `oidc.redirect_url`) и
  заголовок `X-CSRF-Token`, равный значению куки `__Host-csrf` (её
  читает веб-клиент; двойная отправка, `session.CheckCSRF`); иначе 403.
  Запрос с токеном в заголовке проверки CSRF не проходит (R0.4.2).
- Операции сервера device контракта (`bootstrapDevice`,
  `rotateDeviceCertificate`) — на отдельном слушателе `provisioning.addr`
  (пакет `internal/device/provisioning/adapter/httpin`, R1.1.2): TLS
  терминирует приложение (`httpx.WithTLS`), сертификат клиента обязателен,
  иерархию (заводская — выпуск, устройств — ротация) определяет
  `Trust.Classify`, идентичность — `httpin.PeerFromContext`; клиентский
  слушатель их не регистрирует (`httpin.IsDevice` Gateway). Перед TLS —
  протокол PROXY от Traefik (`httpx.WithListener`, `ProxyListener`).
  Обновление прошивки (`checkFirmwareUpdate`, `downloadFirmwareImage`,
  `reportFirmwareUpdate`, R1.2.1) — там же, по операционному сертификату,
  действующему по реестру (`CertificateInUse` по MD5); `httpin.IsDevice`
  Gateway узнаёт все пути `/api/v1/devices/…`.
- Операции консоли поддержки (`/support/**`, слушатель
  `http.support_addr`) — только с токеном области `alveola-platform`,
  вторым фактором не старше 15 минут (`authn.StaffPolicy`; иначе 401 с
  параметрами повторной аутентификации) и ролью `platform:support`
  (`staff.Middleware`, R0.4.6). С R1.4.1 — и с сессией консоли после
  входа через BFF на том же слушателе (`staff.WithSessions`; пути
  `/api/v1/auth/login|callback|logout`, `httpin.IsConsole`; менеджер
  `session.WithRealm(authn.RealmPlatform)`, куки
  `session.NewConsoleCookies` — `__Host-support-sid`,
  `__Host-support-csrf`; каждый вход — `prompt=login`, `acr_values=mfa`,
  `oidcclient.NewConsole`); выход — без проверки второго фактора.
  Операции консоли — методы `httpin.Server` над `support.Console`
  (`internal/gateway/app/support`, `Deps.Support` только у сервера
  слушателя консоли); оператор — `support.OperatorFrom(ctx)`. Страница
  консоли — `internal/gateway/adapter/consoleui` («GET /» слушателя
  консоли, статические файлы без сборки). Новая операция консоли — метод
  `httpin.Server`, блок в `test/contract/schemathesis.toml` и строка в
  `supportOperations` (`test/contract/contract_test.go` и
  `test/isolation/step7_layers_test.go`).
- Журнал действий сотрудника (R1.4.2) — порт
  `adminport.PlatformAdmin` (`internal/admin/port`): чтение клиентских
  данных записывается `RecordAdminAction` (`CLIENT_DATA_VIEWED`) **до**
  выдачи ответа, сбой записи — `503` без данных; изменение —
  `BeginAdminAction` до вызова модуля, `CompleteAdminAction` с исходом
  после (и при ошибке — `FAILED`); запись — в организации, чьи данные
  затронуты (перепривязка — в прежней). Отказ проверок периметра
  (`MFA_REQUIRED`, `PERMISSION_DENIED`) записывает `staff.WithRefusals`;
  отказ самой операции — её запись `COMPLETE`. Коды оснований закрыты
  перечнем `adminport.ReasonCode`; свободный текст основания, состояния
  до и после — внутри `before_state`/`after_state`, шифротекстом ключа
  организации. Запись уровня платформы (`tenant_id` пуст) персональных
  данных не содержит (`audit.ErrPlatformPII`).

## 15. Клиентская часть

- Монорепозиторий pnpm + Turborepo (`13a`, раздел 9.1).
- `packages/api-client` — типы `openapi-typescript` и клиент
  `openapi-fetch`, порождаются из того же `alveola-api.yaml`.
- Веб-клиент обращается только к BFF на том же источнике (`/api/v1`),
  с сессионной кукой; токены в браузер не попадают (US-103).
- Версии зависимостей клиента — каталог `catalog:` в
  `pnpm-workspace.yaml`, точные версии; `package.json` пакетов ссылаются
  на него (R0.9.1). Эталон: TypeScript 5.9.3 (typescript-eslint 8 и
  openapi-typescript 7 не поддерживают 6.1+), React 19.3, Vite 8.3,
  Mantine 9.6, react-router 8.4, TanStack Query 5, openapi-typescript
  7.13, openapi-fetch 0.17, vitest 5, ESLint 10, Turborepo 2.11,
  uPlot 1.6.32, @testing-library/user-event 14.6 (R0.9.2, R0.9.4),
  @types/node 22.20.5 — типы для плагина сборки `apps/web/pwa.ts`
  (R0.9.7).
- Пакеты `packages/*` — исходники TypeScript без сборки (`exports` на
  `src/index.ts`); их собирает Vite приложения.
- Вызов API — только через экземпляр `api` (`apps/web/src/api.ts`) внутри
  `queryFn`/`mutationFn` TanStack Query, ответ разворачивает `unwrap(...)`:
  успех — данные, иначе исключение `ApiError` (`status`, `problem` —
  тело RFC 9457, сравнение по `error.is(type)`). `Idempotency-Key` и
  `X-CSRF-Token` (из куки `__Host-csrf`) клиент добавляет к изменяющим
  методам сам. `{orgId}` берётся из `useOrganizationId()` (R0.9.2):
  экраны организации — дети `RequireOrganization`, пользователь без
  организации уводится на `/register`.
- Участник организации — `isMember(user)` (`session.ts`): роль
  организации либо роли на площадках. Учётная запись входа через
  корпоративный SSO привязана к организации с первого входа
  (`organizationId` есть) и до принятия приглашения ролей не имеет —
  `RequireOrganization` показывает «Доступ не выдан», приём приглашения
  ей доступен (R1.8.3). Вход через SSO — `loginUrl(returnTo, idpAlias)`;
  провайдер организации — из ссылки `/login?sso=<idpAlias>` (`sso.ts`,
  запоминается в `localStorage` `alveola.sso.alias`).
- Ответ 401 любого запроса сбрасывает сессию (`createQueryClient`), и
  защищённый маршрут `RequireAuth` переводит на `/login`; экраны 401 не
  обрабатывают.
- Адреса экранов — константы `PATHS` (`apps/web/src/paths.ts`); новый
  экран встаёт в `routes.tsx` на место заглушки.
- Интерфейс только на русском: библиотека интернационализации не
  подключается, строки пишутся в компонентах (рынок РФ,
  `01-vision-and-scope.md`). Категории AQI, подписи и цвета —
  `@alveola/domain` (`classifyAqi`, `aqiCategoryInfo`).
- Ошибки на экране (R0.9.2): нарушения 422 — под полями формы по
  `fieldErrors(error)` (`@alveola/api-client`, ключ — JSON Pointer без
  «/»), остальное — `ErrorAlert` с текстом `errorMessage(error)`
  (`detail` ответа). Числа и время — `apps/web/src/format.ts` (русская
  локаль, пояс браузера; значения показаний — float32, только через
  `formatNumber`).
- Тесты экранов (R0.9.2): `renderAt(path)` и подмена API
  `mockApi({'МЕТОД /путь': handler})` (`apps/web/src/test/api.ts`, запись
  запросов, 501 на запрос без обработчика), ввод —
  `@testing-library/user-event`; пояс тестов — UTC (`vite.config.ts`).
- Экран с тяжёлой библиотекой загружается лениво (`lazy` маршрута), а
  библиотека — своей группой `codeSplitting` в `vite.config.ts` с
  приоритетом выше `vendor`; предупреждение сборки о 500 кБ — ошибка
  (R0.9.3, R0.9.4). Графики — uPlot 1.6 (`13a`, раздел 9.2).
- Группа `vendor` берёт только библиотеки, нужные при старте (тег
  `$initial`); экраны, кроме входа и дашборда, загружаются лениво — их
  компоненты Mantine уходят в общие файлы ленивых экранов (R0.9.5).
- Действия на экране — по роли в организации и роли на площадке
  ресурса: `useCan(action, siteId?)` / `can(access, action, siteId?)`,
  `access` — `useAccess()` из `orgRole` и `siteGrants` сессии
  (`apps/web/src/permissions.ts`, копия схемы отношений для отображения:
  таблицы `ORG_ALLOWED` и `SITE_ALLOWED`); недоступная кнопка не
  показывается, а 403 всё равно обрабатывается — `orgRole` и
  `siteGrants` только для отображения (R0.9.5, R1.3.12). Площадка
  ресурса — `Device.siteId`, `ThresholdRule.effectiveSiteId`,
  `Alert.siteId`; без площадки (нераспределённое устройство) решают
  только роли организации (FR-10a). Столбец действий над перечнем —
  `canSomewhere(access, action)`, кнопка строки — `can` с площадкой строки.
  Разделы и запросы, которые сервер отдаёт только ролям организации
  (`organization.view`: участники, использование, свои каналы), — по
  действию `viewOrganization`: пользователю только с ролями на площадках
  они не показываются и не запрашиваются (R1.3.12).
- Исчерпанный предел тарифа (429 `quota-exceeded`) показывается по полю
  `quota` — `quotaOf(error)` (`@alveola/api-client`); `errorMessage`
  делает это сам (R0.9.5).
- Изменение с `If-Match`: версия — заголовок `ETag` ответа чтения или
  предыдущего изменения (`response.headers`, `unwrap` его не отдаёт);
  карточка в форме не обновляется в фоне; на 412 — перечитать и показать,
  что изменилось. В теле PATCH — только изменённые поля; `null` —
  «вернуть значение по умолчанию» (R0.9.5).
- Порождённый тип схемы с `allOf` и дискриминатором (`ThresholdRule`)
  искажён openapi-typescript 7 — такие ответы описываются своим типом по
  схеме (`apps/web/src/rules.ts`) с одним приведением (R0.9.5).
- Тесты (R0.9.5): `json(status, body, headers)` — ответ с заголовками
  (ETag), `member(role)` — пользователь с ролью в организации;
  `siteMember(grants)` — участник без роли организации с ролями на
  площадках, `SITES`, `siteA`, `siteB`, `sitesList(…)` — площадки
  «Корпус А» и «Корпус Б» (R1.3.12). Экран, читающий площадки
  (`useSites`), в тесте получает обработчик `GET …/sites`.
- Площадки (R1.3.12): перечень — `useSites` (`apps/web/src/sites.ts`,
  все страницы; сервер сужает его до области действия), подписи —
  `siteNames`/`siteLabel`; подписи ролей организации и площадки —
  `apps/web/src/roles.ts` (не из модулей экранов: их показывает макет
  начальной загрузки). Перечень ссылок отказа удаления площадки (`409
  site-not-empty`) — `blockingReferencesOf(error)`
  (`@alveola/api-client`). Отбор по площадке на перечнях — одна площадка,
  `siteIds: [id]`: для одного элемента сериализация openapi-fetch
  совпадает с `explode: false` контракта; множественный отбор требует
  `querySerializer`. `includeUnassigned` сервер учитывает только вместе с
  `siteIds`.
- Постраничные перечни (R0.9.6): то, что экран показывает и ищет целиком
  (участники, приглашения, свои каналы), читается всеми страницами —
  `collectPages` (`apps/web/src/pagination.ts`, `limit` 200); журналы —
  `useInfiniteQuery` с `getNextPageParam: nextPageParam` и «Показать
  ещё».
- Экраны пользователя без организации (`/register`, приём приглашения
  `/invitations/:token`) — дети `RequireAuth` вне `RequireOrganization`;
  путь приглашения задаёт сервер (ссылка письма), меняется только вместе
  с ним (R0.9.6).
- Предупреждения о пределах тарифа — поле `warnings` ответа `getUsage`
  (80 % и `exhausted`); порог клиент не пересчитывает (R0.9.6).
- PWA (R0.9.7): манифест и иконки — `apps/web/public` (иконки рисует
  `scripts/icons.mjs`); сервис-воркер — `apps/web/src/sw` (окружение
  WebWorker, свой `tsconfig.json`, тесты в окружении node), собирается
  своим плагином `apps/web/pwa.ts` в `dist/sw.js` со списком всех файлов
  сборки (vite-plugin-pwa/workbox не подключаются). Воркер не кэширует
  `/api/**` никогда, `skipWaiting` не вызывает (новая версия — после
  закрытия всех окон), ищет в кэше с `ignoreVary`. Регистрация — только в
  собранном приложении; push проверяется через `vite preview`, в Chrome —
  не в инкогнито. Подписка Web Push — `apps/web/src/pwa/push.ts`
  (предупреждение `crossBorderNotice` до разрешения и подписки,
  `consentVersion` в `createContactChannel`), сообщения воркера странице
  — `pwa/messages.ts` в `AppLayout`. Подписку, сменённую браузером
  (`pushsubscriptionchange`), воркер оформляет заново и оставляет
  отметку в кэше `alveola-push-state` (вне `CACHE_PREFIX`); канал
  перерегистрирует страница своей сессией — `pwa/resubscribe.ts`, при
  открытии и по сообщению `push_subscription_changed`, только при той же
  версии предупреждения (`localStorage` `alveola.push.consent`) (R1.6.6).
- Раздача собранного клиента в кластере (R0.10.5) — клиентский слушатель
  приложения (`http.web_dir`, пакет `internal/gateway/adapter/webui`):
  сборка `apps/web/dist` входит в образ (стадия `web` `Dockerfile`), SPA,
  API и BFF — на одном источнике; `sw.js` и всё вне `assets/` —
  `Cache-Control: no-cache`, `assets/` — на год `immutable`, манифест —
  `application/manifest+json`, CSP — `webui.CSP` (новый внешний источник
  скриптов, стилей или запросов требует правки CSP).
- Мобильное приложение (R2.7.2) — `apps/mobile`, Expo SDK 58 (React
  Native 0.88, React 19.3), только Android: iOS не собирается до решения
  ОВ-5 (`platforms: ['android']`). Нативный проект не хранится — его
  порождает `expo prebuild` из `app.config.ts` (CNG); настройка нативной
  части — только через `app.config.ts` и плагины конфигурации. Сборка —
  локальная (`make mobile-android`), облачная EAS не используется.
  Версии Expo-модулей — в `catalog:` (точные, а не `~` из `expo install`).
- Ключи подписи приложения (R2.7.4) — только в секретах окружения GitHub
  `mobile-release` и в офлайн-копии владельца; в репозитории их нет
  (`apps/mobile/.gitignore`: `*.jks`, `*.keystore`, `*.p12`, `*.pepk`).
  APK для RuStore и прямой установки — ключом подписи приложения, AAB
  для Google Play — отдельным ключом загрузки; магазинам задание ничего
  не отправляет (`.github/workflows/mobile-release.yml`). Карточки
  магазинов — `apps/mobile/store/listing.json`, графика —
  `scripts/icons.mjs`.
- Вход приложения — публичный клиент Keycloak `alveola-mobile`: код с
  PKCE (S256) в системном браузере (`expo-auth-session`,
  `expo-web-browser`), адрес возврата `ru.alveola.mobile:/oauth2redirect`
  (`apps/mobile/src/auth/oidc.ts`). Токен обновления и токен личности —
  `expo-secure-store` (Android Keystore), токен доступа — только в
  памяти; запрос несёт `Authorization: Bearer` (`createMobileApi`,
  `apps/mobile/src/api.ts`), куки и CSRF нет. Токен обновляется заранее,
  за `REFRESH_MARGIN_MS` до истечения, одним запросом на все
  параллельные (`AuthManager.accessToken`); 401 (кроме
  `insufficient_user_authentication`) — экран входа «Сеанс завершён».
  Сервер проверяет токен приложения тем же проверяющим, что токен BFF
  (адресат `alveola-bff` — преобразователь клиента); токен
  федерированного входа проходит допуск федерации на каждом запросе
  (`session.federated`).
- Логика, общая с веб-клиентом, — в `@alveola/domain` (`METRICS`,
  `formatMetric`, `mergeDashboard`, категории AQI); вызовы API —
  `@alveola/api-client` через `unwrap`. Приложение покрывает функции
  дежурного (`13a`, раздел 9.3): показания, история за сутки, открытые
  тревоги и подтверждение, профиль и выход; управление организацией —
  в веб-клиенте. Навигация — своя (`apps/mobile/src/navigation.tsx`:
  вкладки и стек, кнопка «Назад» Android), без React Navigation.
- Тесты приложения — jest (`jest-expo`) и
  `@testing-library/react-native` 14 (`render`, `fireEvent` — с `await`):
  `renderApp(routes, {signedIn})` (`apps/mobile/src/test/render.tsx`) —
  настоящие `OidcClient`, `AuthManager` и клиент API, подделки входа
  (`fakeBackend`) и хранилища (`memoryStorage`), сервер —
  `mockFetch({'МЕТОД /путь': handler})` (`src/test/api.ts`, 501 на
  запрос без обработчика); ответы организации — `orgRoutes()`
  (`src/test/fixtures.ts`); пояс — UTC (`TZ=UTC` скрипта `test`).

## 16. Ветки и коммиты

- Ветка на задачу: `task/<ID>-<slug>`, например `task/R0.2.4-pg-rls`.
- Conventional commits с областью — модулем и идентификатором задачи в
  конце: `feat(tenant): invitations with role [R0.4.7]`. Из них
  порождается `CHANGELOG.md` (R0.1.7).
- Типы: `feat`, `fix`, `perf`, `refactor`, `docs`, `test`, `build`, `ci`,
  `chore`, `style`, `revert`, `breaking`; несовместимое изменение — тип
  `breaking` либо `!` после области. Область обязательна (`repo` — для
  изменений всего репозитория). Формат коммитов и заголовка запроса на
  слияние проверяет CI (`make commits-check`, R0.1.7).
- Сгенерированные каталоги (`api/`, `gen/`, `models/`, `mocks/`,
  `wire_gen.go`, `packages/api-client/src/schema.gen.ts`) коммитятся (`go-module-structure.md`, раздел 5), но не
  редактируются вручную; CI проверяет, что `make gen` не даёт диффа.
