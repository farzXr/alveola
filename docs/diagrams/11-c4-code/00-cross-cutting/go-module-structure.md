# C4 Level 4 — Структура Go-модулей

**Компоненты уровня 3:** все
**Требования:** NFR-MAINT-1 (модульность, допускающая выделение в сервисы без изменения контрактов)
**Смежные документы:** `tenant-isolation.md`, `authorization-model.md`, `transactional-outbox.puml`

NFR-MAINT-1 — единственное требование комплекта, которое **нельзя
проверить ни тестом поведения, ни нагрузочным профилем**. Модульность
не наблюдаема снаружи: монолит с перепутанными зависимостями работает
ровно так же, как монолит с чистыми границами, — до момента, когда его
нужно распилить. Поэтому структура пакетов вынесена на уровень 4: это
артефакт, которым требование проверяется, а не декларируется.

Имя модуля — `alveola` (`go.mod: module alveola`), поэтому все пути
импорта в этом документе и на диаграммах уровня 4 начинаются с
`alveola/`.

---

## 1. Раскладка

```
alveola/
├── cmd/
│   ├── alveola/              # R0–R1: один бинарь, все модули
│   ├── gateway/              # R2+: точка входа на сервис
│   ├── tenant/
│   ├── device-provisioning/
│   ├── device-identity/
│   ├── device-runtime/
│   ├── telemetry-ingestion/
│   ├── telemetry-aggregation/
│   ├── monitoring/
│   ├── notification/
│   ├── admin/
│   ├── scheduler/
│   ├── tenant-outbox-publisher/   # отдельный Deployment: единственный, кому
│   └── device-outbox-publisher/   # разрешена запись отношений (authorization-model.md)
│
├── api/                      # api.gen.go СГЕНЕРИРОВАН из alveola-api.yaml;
│                             # oapi-codegen.yaml и overlay.yaml пишутся вручную
├── gen/                      # СГЕНЕРИРОВАНО из proto (buf)
│
├── internal/
│   ├── platform/             # инфраструктура, НЕ домен
│   │   ├── config/           # koanf + валидация при старте
│   │   ├── pg/               # пул, InTenantTx, InSystemTx (tenant-isolation.md)
│   │   ├── ch/               # клиент ClickHouse
│   │   ├── otel/             # трассировка, метрики, slog-мост
│   │   ├── outbox/           # writer + publisher (transactional-outbox.puml)
│   │   ├── authz/            # порт Authorizer (authorization-model.md)
│   │   ├── msgbus/           # порт publish/subscribe
│   │   ├── jobs/             # обёртка river: клиент, PeriodicJob, выбор лидера
│   │   ├── authn/            # разбор токена, проверка acr/amr (MFA)
│   │   ├── httpx/            # сцепление middleware, RequestID, Recoverer
│   │   ├── apperr/           # виды ошибок на границе модуля → коды HTTP и gRPC
│   │   ├── clock/            # источник времени: System в работе, Fake в тестах
│   │   ├── crypto/           # шифрование хранимых значений, имитовставки
│   │   ├── ratelimit/        # ограничение частоты попыток на Redis
│   │   └── testkit/          # контейнеры интеграционных тестов; в бинарь не входит
│   │
│   ├── gateway/              # BFF, middleware, REST-обработчики, gRPC-клиенты
│   ├── identity/
│   ├── tenant/
│   ├── device/
│   │   ├── provisioning/     # сертификаты, отзыв
│   │   ├── identity/         # реестр устройств, коды привязки, привязка, площадка
│   │   └── runtime/          # присутствие, статус, команды
│   ├── telemetry/
│   │   ├── ingestion/
│   │   └── aggregation/
│   ├── monitoring/
│   ├── notification/
│   ├── admin/
│   └── scheduler/
│
├── migrations/               # goose: DDL + политики RLS
│   ├── postgres/
│   └── clickhouse/
├── test/                     # наборы вне модулей: isolation, contract, e2e, load, devicesim
├── scripts/
└── deploy/                   # Helm-чарты, манифесты
```

Вложенные модули (`device/*`, `telemetry/*`) — полноправные модули:
правило зависимостей раздела 2 действует между ними так же, как между
модулями верхнего уровня. `internal/device` и `internal/telemetry` сами
пакетов с кодом не содержат — это только каталоги группировки.

Каждый модуль домена устроен одинаково:

```
internal/monitoring/
├── port/          # ЕДИНСТВЕННЫЙ экспортируемый наружу пакет:
│   └── monitoring.go        # ВХОДЯЩИЕ интерфейсы, повторяющие .proto
├── domain/        # сущности, инварианты, чистые функции
├── app/           # сценарии использования; ЗДЕСЬ объявлены ИСХОДЯЩИЕ порты
└── adapter/
    ├── grpcin/    # входящий: реализация сервера из gen/
    ├── repo/      # исходящий: Bob + pg — реализует порты из app
    └── bus/       # исходящий: consumer/producer — реализует порты из app
```

## 2. Правило зависимостей

### 2.1 Между модулями

**Модуль домена может импортировать только `port` другого модуля.**
Обращение к `domain`, `app` или `adapter` чужого модуля запрещено.

```go
// можно
import "alveola/internal/monitoring/port"

// нельзя — компилируется, но ломает NFR-MAINT-1
import "alveola/internal/monitoring/domain"
import "alveola/internal/monitoring/adapter/repo"
```

Сигнатуры в `port` **повторяют соответствующий `.proto`**. Это и есть
механизм, делающий распил на R2 операцией развёртывания: реализация
`port` подменяется с внутрипроцессной на gRPC-клиент, вызывающий код
не меняется.

```go
// internal/tenant/port/tenant.go
type SiteReader interface {
    GetSite(ctx context.Context, tenantID, siteID string) (Site, error)
}

// R0–R1: internal/tenant/app.Service реализует SiteReader напрямую
// R2+:   adapter/grpcclient.Client реализует тот же интерфейс
// Вызывающий (internal/device/identity/app) не знает разницы
```

### 2.2 Внутри модуля: где объявляется исходящий порт

**Исходящий порт объявляется в пакете-потребителе (`app`), а не в
пакете-реализации (`adapter`).** Это не вопрос вкуса: объявление
интерфейса в адаптере при том, что он использует типы из `app` или
`domain`, даёт **цикл импорта**, и такая раскладка физически не
компилируется.

```
НЕПРАВИЛЬНО (цикл):
  adapter/repo объявляет ProfileRepository, в сигнатурах — domain.Profile
  app держит поле repo ProfileRepository
  → app импортирует adapter/repo, adapter/repo импортирует domain и app

ПРАВИЛЬНО:
  app объявляет интерфейс ProfileRepository
  adapter/repo его реализует и импортирует app (или domain) — в одну сторону
  Wire связывает их в cmd/
```

```go
// internal/identity/app/profiles/service.go
package profiles

type Repository interface {                     // порт объявлен ЗДЕСЬ
    Get(ctx context.Context, userID string) (Profile, error)
    Upsert(ctx context.Context, p Profile) error
}

type Service struct{ repo Repository }

// internal/identity/adapter/repo/profile.go
package repo

type ProfileRepo struct{ pool *pg.Pool }        // реализация, без объявления
var _ profiles.Repository = (*ProfileRepo)(nil) // проверка на этапе компиляции
```

Три следствия, каждое из которых устраняет конкретный дефект раскладки:

1. **`domain` не импортирует ни `adapter`, ни внешние библиотеки.**
   Классификатор отказов не может распознавать `avro.ErrSchemaInvalid`,
   коды gRPC или `chwriter.ErrWriteFailed`: адаптеры оборачивают свои
   ошибки в доменные sentinel-значения (`domain.ErrSchemaInvalid`,
   `domain.ErrDownstreamUnavailable`), а классификатор работает только с
   ними через `errors.Is`.
2. **`domain` не принимает транзакцию.** `pgx.Tx` в сигнатуре доменной
   функции означает, что домен знает о СУБД. Единица работы
   (`InTenantTx`) живёт в `app`, домен получает уже прочитанные данные и
   возвращает решение.
3. **DTO генераторов не проникают в `app` и `domain`.** `avro.TelemetryRaw`,
   типы из `gen/` и из `api/` разбираются в адаптере и преобразуются во
   внутренние типы. Иначе смена кодека или регенерация контракта меняет
   сигнатуры прикладного кода.

### 2.3 Общая инфраструктура

`internal/platform/*` доступен всем модулям и **не импортирует ни один
из них**. Нарушение этого правила (например, `platform/httpx`,
импортирующий `gateway/adapter/httpin/problem`) превращает общую
инфраструктуру в зависимость от конкретного сервиса. Формирование тела
ошибки RFC 9457 поэтому объявлено в `platform/httpx` как интерфейс
`ProblemWriter`, а его реализация живёт в Gateway.

Обратное направление тоже ограничено: пакеты `domain` любого модуля не
импортируют `platform/pg`, `platform/msgbus` и `platform/authz` —
доменный слой не знает ни о базе, ни о шине, ни о движке прав.

## 3. Как правило становится проверяемым

Соглашение, которое нельзя нарушить незаметно, — не соглашение.
Запрет закрывается линтером в блокирующем шаге CI (`11-cicd`, шаг 1).

**Запись с глоб-шаблоном в `deny.pkg` не работает.** В depguard v2
значение `pkg` сопоставляется как **префикс пути**, шаблон `*` не
раскрывается, поэтому правило `alveola/internal/*/domain` не запрещает
ничего. Даже если бы шаблон раскрывался, правило запрещало бы модулю
импортировать **собственный** `domain` — то есть ломало бы сборку. Рабочая
форма — по одному правилу на модуль, с ограничением области действия
через `files`:

```yaml
# .golangci.yml (формат golangci-lint v2: настройки — внутри linters)
version: "2"
linters:
  enable:
    - depguard
  settings:
    depguard:
      rules:
        # Никому, кроме самого monitoring, нельзя внутрь monitoring.
        monitoring-internals:
          files:
            - '**/internal/**'
            - '!**/internal/monitoring/**'
          deny:
            - pkg: alveola/internal/monitoring/app
              desc: >
                Внутренности модуля monitoring недоступны извне. Разрешён только
                alveola/internal/monitoring/port.
            - pkg: alveola/internal/monitoring/domain
              desc: >
                То же для доменного слоя monitoring.
            - pkg: alveola/internal/monitoring/adapter
              desc: >
                То же для адаптеров monitoring. Подстановка реализации
                выполняется в cmd/, а не импортом адаптера потребителем.

        # Вложенный контекст — свой блок: префикс alveola/internal/device/app
        # не совпадает с alveola/internal/device/provisioning/app.
        device-provisioning-internals:
          files:
            - '**/internal/**'
            - '!**/internal/device/provisioning/**'
          deny:
            - pkg: alveola/internal/device/provisioning/app
              desc: >
                Внутренности модуля device/provisioning недоступны извне. Разрешён только
                alveola/internal/device/provisioning/port.
            - pkg: alveola/internal/device/provisioning/domain
              desc: >
                То же для доменного слоя device/provisioning.
            - pkg: alveola/internal/device/provisioning/adapter
              desc: >
                То же для адаптеров device/provisioning. Подстановка реализации
                выполняется в cmd/, а не импортом адаптера потребителем.

        # Домен не знает об инфраструктуре — одно правило на все модули.
        domain-purity:
          files:
            - '**/internal/*/domain/**'
            - '**/internal/*/*/domain/**'
          deny:
            - pkg: alveola/internal/platform/pg
              desc: Доменный слой не знает о базе данных.
            - pkg: alveola/internal/platform/ch
              desc: Доменный слой не знает об аналитическом хранилище.
            - pkg: alveola/internal/platform/msgbus
              desc: Доменный слой не знает о шине сообщений.
            - pkg: alveola/internal/platform/authz
              desc: Доменный слой не знает о движке прав. Проверка прав — в app.
            - pkg: github.com/jackc/pgx
              desc: Транзакция не передаётся в домен. Единица работы — в app.
            - pkg: github.com/twmb/franz-go
              desc: Доменный слой не знает о брокере сообщений.
            - pkg: github.com/redis/go-redis
              desc: Доменный слой не знает о кэше.

        # platform не зависит от модулей. Режим lax и allow нужны потому,
        # что префикс alveola/internal/ совпадает и с самим platform:
        # без allow запрещён был бы импорт platform/config из platform/pg.
        # При совпадении с allow и deny побеждает более длинный префикс.
        platform-purity:
          list-mode: lax
          files:
            - '**/internal/platform/**'
          allow:
            - alveola/internal/platform
          deny:
            - pkg: alveola/internal/
              desc: >
                Общая инфраструктура не импортирует модули. Требуется
                интерфейс в platform и реализация в модуле.

        # Порождённые из контрактов типы — только в адаптерах
        # (раздел 2.2, следствие 3).
        generated-in-adapters-only:
          files:
            - '**/internal/*/app/**'
            - '**/internal/*/domain/**'
            - '**/internal/*/*/app/**'
            - '**/internal/*/*/domain/**'
          deny:
            - pkg: alveola/gen/
              desc: Порождённые из .proto типы используются только в адаптерах.
            - pkg: alveola/api
              desc: То же для типов из alveola-api.yaml — их разбирает адаптер Gateway.
```

Блок `monitoring-internals` порождается для каждого модуля скриптом
[`scripts/gen-depguard.sh`](../../../../scripts/gen-depguard.sh) из
раскладки каталогов `internal/`: модулем считается каталог
`internal/<m>` или `internal/<группа>/<m>`, в котором есть хотя бы один
из слоёв `port`, `domain`, `app`, `adapter`. Исключены `platform`
(общая инфраструктура, раздел 2.3) и `gateway` (он импортирует порты
всех модулей по построению и собственного `port` не имеет). На R0 это
одиннадцать почти одинаковых блоков, и ручное их поддержание
разойдётся с раскладкой при первом же новом модуле. Скрипт запускается
в CI (шаг 1, `make lint-boundaries`) в режиме `--check` — расхождение
[`.golangci.yml`](../../../../.golangci.yml) с раскладкой каталогов
блокирует слияние. Там же `scripts/test-depguard.sh` кладёт в
`internal/` временные файлы с запрещёнными и разрешёнными импортами и
сверяет замечания depguard с ожидаемыми: «0 issues» одинаково выглядит
и при чистом коде, и при правилах, которые линтер не прочитал.

**Модулем для depguard является bounded context, а не каталог первого
уровня.** Контексты Device Provisioning, Device Identity & Registry,
Device Runtime, Telemetry Ingestion и Telemetry Aggregation лежат во
вложенных каталогах (`internal/device/provisioning`,
`internal/device/identity`, `internal/device/runtime`,
`internal/telemetry/ingestion`, `internal/telemetry/aggregation`), и
блок на каталог `device` с запретом `alveola/internal/device/app` не
запрещает ничего: такого пакета нет, а префикс
`alveola/internal/device/provisioning/app` с ним не совпадает. Поэтому
скрипт порождает блок на каждый вложенный контекст
(`device-provisioning-internals`, `device-identity-internals`,
`device-runtime-internals`, `telemetry-ingestion-internals`,
`telemetry-aggregation-internals`); этим же запрещается и обращение
соседних контекстов одного каталога к внутренностям друг друга.

Расхождение опасно именно молчаливостью: отсутствующий блок не является
ошибкой конфигурации — линтер не жалуется, сборка проходит, и новый
модуль просто оказывается без границы. Обнаруживается это тогда, когда
кто-то уже импортировал его внутренности, и правка стоит переписывания
вызывающего кода.

Порождаемые блоки в `.golangci.yml` ограничены маркерами
`BEGIN/END GENERATED`; всё остальное в файле правится вручную. Правила
`domain-purity`, `platform-purity` и `generated-in-adapters-only` не
порождаются: они одни на все модули и от раскладки не зависят.

**Средство проверки — depguard** (решение R0.0.5, основание —
[`implementation/01-decisions.md`](../../../phases/phase-f-project-management/implementation/01-decisions.md),
раздел «Проверка границ модулей»). go-arch-lint, задающий правила на
уровне слоёв декларативно, отвергнут: правила уже выражены в
`.golangci.yml` и порождаются `gen-depguard.sh`, а второй инструмент
потребовал бы второй конфигурации тех же правил, расходящейся с первой
так же молча, как отсутствующий блок. depguard входит в golangci-lint и
выполняется в шаге 1 конвейера без отдельной установки. Схема
конфигурации проверяется `golangci-lint config verify` в том же шаге:
golangci-lint v2 при `run` молча пропускает ключи формата v1
(`linters-settings`), и правила, записанные под ними, не действуют.

## 4. Композиция и жизненный цикл

Выбран Wire, а не fx (`13a-technology-stack.md`, раздел 3.3), поэтому
граф зависимостей виден в коде, а жизненный цикл пишется явно.

`wire.Build` вызывается **только внутри функции-инжектора в файле с
тегом сборки `wireinject`** — в обычной сборке участвует
сгенерированный `wire_gen.go`. Вызов `wire.Build` в `main` не
компилируется:

```go
//go:build wireinject

// cmd/alveola/wire.go
func InitializeApp(ctx context.Context, cfg config.Config) (*App, func(), error) {
    wire.Build(
        newTelemetry, newLogger, newPool, newClickHouse, newBus,
        newTenantModule, newMonitoring, newAuthorizer,
        newPublicServer, newSupportServer, newOpsServer,
        wire.Struct(new(App), "*"),
    )
    return nil, nil, nil // тело заменяется генератором
}
```

Инжектор находится в `cmd/alveola`, а не в пакете под `internal/`:
правила depguard `<модуль>-internals` (раздел 3) запрещают любому пакету
`internal/` вне модуля импортировать его `app` и `adapter`, а инжектор
связывает именно их (сервисы из `app`, репозитории из `adapter/repo`).
Все модули видит только `cmd/` — это и есть «Wire связывает их в `cmd/`»
из раздела 2.2. Провайдеры — функции `new…` в `cmd/alveola/providers.go`;
их перечень записан прямо в `wire.Build`, без `wire.NewSet`, поэтому
пакет `github.com/google/wire` в бинарь не попадает.

Точка входа отделяет `main` от `run`, чтобы `os.Exit` не выполнялся в
области видимости отложенных вызовов: `os.Exit` их не запускает, и
`cleanup()` в этом случае не срабатывает — соединения и клиент river
остаются незакрытыми при аварийной остановке.

```go
// cmd/alveola/main.go — R0–R1
func main() {
    if err := run(); err != nil && !errors.Is(err, context.Canceled) {
        slog.Error("остановка с ошибкой", "err", err)
        os.Exit(1) // здесь все defer из run уже отработали
    }
}

func run() error {
    ctx, stop := signal.NotifyContext(context.Background(),
        syscall.SIGINT, syscall.SIGTERM)
    defer stop()

    cfg, err := config.Load() // fail-fast при невалидной конфигурации
    if err != nil {
        return err
    }

    app, cleanup, err := InitializeApp(ctx, cfg)
    if err != nil {
        return err // cleanup не регистрируем: он не был получен
    }
    defer cleanup()

    // App.Run запускает компоненты под errgroup и задаёт порядок
    // остановки: готовность (/readyz → 503) снимается первой, клиентский
    // слушатель и слушатель поддержки дожидаются запросов в полёте,
    // служебный (зонды и метрики) останавливается последним; отказ любого
    // компонента останавливает остальные (cmd/alveola/app.go)
    return app.Run(ctx)
}
```

Сгенерированный `wire_gen.go` — машинно-проверяемая карта границ
модулей: отсутствующая зависимость даёт ошибку сборки, а не панику при
старте.

Graceful shutdown обязателен: без него rolling update теряет запросы в
полёте, а при canary-выкате с автооткатом по burn-rate это даёт
ложные срабатывания (`13a-technology-stack.md`, раздел 3.1).

## 5. Что порождается генераторами

| Каталог | Генератор | Источник истины |
|---|---|---|
| `api/api.gen.go` | oapi-codegen (`std-http-server` + `strict-server`; настройки `api/oapi-codegen.yaml` и `api/overlay.yaml` пишутся вручную) | `alveola-api.yaml` |
| `internal/gateway/adapter/httpin/unimplemented.gen.go` | `scripts/gen-unimplemented.sh` (заглушки нереализованных операций Gateway) | `api/api.gen.go` |
| `gen/` | buf + protoc-gen-go / go-grpc (локальные плагины через `go tool`) | `proto/*.proto` |
| `cmd/alveola/wire_gen.go` | Wire (`make gen-wire`) | инжектор `cmd/alveola/wire.go` (тег сборки `wireinject`) |
| `internal/<модуль>/adapter/repo/models`, `…/dberrors`; `internal/platform/testkit/models`, `…/dberrors` | Bob (`scripts/gen-db.sh`, `make gen-db`) | схема БД после `alveola migrate up` во временном PostgreSQL и `bobgen.yaml` рядом с каталогом |
| `mocks/` рядом с интерфейсом порта (пакет `mocks`) | mockery (`make gen-mocks`, конфигурация `.mockery.yaml`) | интерфейсы портов |
| `packages/api-client/src/schema.gen.ts` | openapi-typescript | `alveola-api.yaml` |
| `.golangci.yml`, блоки depguard | `scripts/gen-depguard.sh` | раскладка `internal/` |

Эти файлы **не редактируются вручную** и находятся под контролем
версий только для воспроизводимости сборки. Правка сгенерированного
файла переживёт до первой регенерации — и именно поэтому такой правки
не должно быть в принципе. Шаг 4 конвейера (`make gen-check`)
перепорождает весь перечень и блокирует слияние, если результат
расходится с закоммиченным, поэтому ручная правка обнаруживается в том
же запросе на слияние; блоки depguard сверяет `gen-depguard.sh --check`
в шаге 1.

Имена, порождаемые генераторами, обязаны совпадать с диаграммами уровня 4.
Два места, где расхождение уже возникало и закрыто явным правилом:

- у **каждой** операции OpenAPI задан `operationId`, потому что имя
  метода в сгенерированном `ServerInterface` берётся именно из него; без
  `operationId` oapi-codegen порождает имена вида
  `GetOrganizationsOrgIdDevices`, которых нет ни на одной диаграмме;
- `option go_package` в `.proto` задаёт путь
  `alveola/gen/alveola/<пакет>/v1;<пакет>v1` (например,
  `alveola/gen/alveola/tenant/v1`, пакет Go `tenantv1`): каталог
  повторяет путь пакета protobuf `alveola.<пакет>.v1`, а `buf.gen.yaml`
  в режиме managed задаёт тот же префикс `go_package_prefix:
  alveola/gen`. На диаграммах используется тот же путь (не
  `gen/tenantv1` и не `alveola/gen/<пакет>/v1`).

## 6. Переход R0–R1 → R2

Что меняется при выделении модуля в отдельный сервис:

| Меняется | Не меняется |
|---|---|
| Появляется `cmd/<service>/` (`serve`, `version`, своя сборка Wire) | Пакеты `domain`, `app`, `adapter/repo` |
| Реализация чужих `port` подменяется на gRPC-клиенты (`adapter/grpcclient`), сервер — `adapter/grpcin`, преобразования — `adapter/grpcconv` | Сигнатуры `port` |
| Схема БД остаётся в общем кластере (ОВ-9), сервису — свой пользователь и свой пул (`00-conventions.md`, раздел 10.1) | Миграции модуля |
| Helm-чарт на сервис поверх библиотеки `deploy/helm/alveola-service` | Внешние контракты (`.proto`, OpenAPI) |
| Порты `msgbus` получают реализацию на Kafka вместо таблицы outbox | Объявления портов в `app` |

Последняя строка правого столбца и есть содержание NFR-MAINT-1.
Проверяется она не описанием, а фактом: `buf breaking` при распиле
обязан пройти без изменений в контрактах.

**Шаблон выделения (R2.5.1).** Переключение модуля — одно значение
конфигурации: `services.<модуль>` пусто — реализация порта в процессе,
задано — gRPC-клиент той же реализации порта (`cmd/alveola/providers.go`,
`newNotificationPort`). Импорт `adapter/grpcclient` чужого модуля разрешён
только `cmd/` (depguard, раздел 3): вызывающий модуль видит только `port`.
Общая часть — `internal/platform/grpcx`: перехватчики (организация запроса
в метаданных `x-tenant-id`, срок вызова, восстановление после паники,
телеметрия), перевод `apperr` ↔ статус gRPC с деталями, повтор только
идемпотентных методов; `Handle` и `Invoke` — один шаблон сервера и клиента
для всех методов порта. Сервис вызывает Tenant по gRPC обратно в монолит,
пока Tenant не выделен (R2.5.6); готовность сервиса от этого вызова не
зависит, готовность монолита от сервиса — тоже: отказ зависимости — ответ
503 по затронутым операциям, а не вывод пода из балансировки.

**Перенос потоков (R2.5.2).** Подписки, очередь и отправители собираются
одним кодом — `internal/notification/adapter/assembly`; `cmd/` решает, какой
процесс его запускает. При заданном `services.<модуль>` провайдеры монолита
возвращают `nil` и потоков модуля в нём нет, пустое значение возвращает их:
модуль остаётся в бинаре монолита до R2.5.6, потому что `dev` работает на
внутрипроцессной шине, а `prod` выделяется отдельным выкатом. Сервис требует
шину Kafka и движок Permify и отказывает в запуске без них. Данные модуля,
которые Gateway отдавал сам (константы и конфигурация), становятся ответом
контракта: при независимых выпусках копия в Gateway разошлась бы с проверкой
в сервисе (`GetPushConfig`, `PushPolicy.owner_notice`).

**Сервисы телеметрии (R2.5.3).** Тот же приём: потоки конвейера приёма —
`internal/telemetry/ingestion/adapter/assembly`, порт агрегации —
`internal/telemetry/aggregation/adapter/assembly`; процессы
`cmd/telemetry-ingestion` и `cmd/telemetry-aggregation`. У конвейера нет
входящего контракта, и `services.telemetry_ingestion` — признак, а не адрес.
Зависимости агрегации сужены до используемых методов (`ListDevices`,
`ListAlerts`, `GetPlanLimits`), поэтому их реализует и прикладной сервис в
процессе, и gRPC-клиент. Методы без организации (`ResolveDevice`,
`ResolveDevices`: устройство ещё не разрешено) — `grpcx.HandleSystem` и
`InvokeSystem`; потоковый `ExportHistory` идёт через перехватчики потоков
`grpcx` с той же проверкой заголовка организации, что у унарных. Кэш разрешения устройства в
сервисе двухуровневый: процессный (`cache.Local`, 5 с) перед Redis, а
процессный уровень каждой реплики сбрасывает широковещательная подписка
`device.binding.changed`.

**Monitoring & Rules и Device Runtime (R2.5.4).** Сборка —
`internal/monitoring/adapter/assembly` (задания `rules`, жизненный цикл
тревог, подписки) и `internal/device/runtime/adapter/assembly` (команды,
циклы `Loops`: признаки живости, подтверждения команд, обход, вебхук
присутствия); процессы `cmd/monitoring` и `cmd/device-runtime`. Один
gRPC-клиент Monitoring & Rules в монолите обслуживает и порт Gateway, и
реестр правил Tenant (`RuleRegistry`): отдельные провайдеры одного порта
дали бы Wire цикл. Отчёт об использовании Tenant считает правила по
проекции `tenants.rule_usage` (подписчик `rules.changed`), а не вызовом
сервиса. Device Runtime в нескольких репликах делит 16 шардов индекса
присутствия координатором (`liveness.Coordinator`): состав участников и
эпоха — в Redis, эпоха же служит отметкой ограждения шага обхода, поэтому
реплика с устаревшим составом шаг не записывает. Вебхук присутствия брокера
принимает служебный слушатель сервиса (`svc.NewOpsWith`).

**Device Identity и Device Provisioning (R2.5.5).** Один процесс
`cmd/devices` на оба модуля общей схемы `devices` (Shared Kernel). Сборка —
`internal/device/identity/adapter/assembly` (реестр, привязка, подписки на
команды и статус организации) и `internal/device/provisioning/adapter/assembly`
(выпуск и отзыв сертификатов, точка входа устройств, прошивка, повтор
отзывов). Служебные подкоманды `device` и `firmware` — пакеты
`internal/device/identity/adapter/cli` и `internal/device/provisioning/adapter/cli`:
их запускают и монолит, и сервис, у каждого свой источник организаций.
Засев индекса обхода Device Runtime получает привязанные устройства через
порт `BoundDevices` (`ListBoundDevices`), а не чтением `devices.devices`.
Число устройств организации и площадки Tenant считает по проекции
`tenants.device_usage` (подписчик `device.binding.changed`), поэтому
`GetSite` не вызывает Device Identity обратно.

**Tenant, Identity, Admin, Scheduler и Gateway (R2.5.6).** Монолит
больше не развёртывается: каждый оставшийся модуль — свой процесс
`cmd/tenant`, `cmd/identity`, `cmd/admin`, `cmd/scheduler`, `cmd/gateway`.
Сборка — пакеты `adapter/assembly` модулей (`internal/tenant`,
`internal/identity`, `internal/admin`, `internal/scheduler`,
`internal/gateway`); `cmd/alveola` собирает те же функции с модулями в
процессе и остаётся для dev, тестов и задач без данных модулей (миграции,
`migrate service-access`). Переключателей «модуль в процессе или
клиент сервиса» у этих модулей нет: процесс serve с `services.tenant`,
`services.identity`, `services.admin` или `services.scheduler` не
запускается. Служебные подкоманды — пакеты `adapter/cli` (`tenant
create|show`, `status`, `data retry|replay-deletions`). Публикатор
отношений — `internal/platform/authz/permify/relpub`: спецификация таблицы
(`RelationPublisher` в сборке владельца) и общий запуск, подкоманда
`outbox-publisher` сервиса-владельца и монолита. Gateway — BFF без схемы
домена: все порты — gRPC-клиенты, решения о доступе — только Permify,
клиентский API и консоль поддержки — слушатели `svc.App.Listeners`.
Планировщик выбирает активную реплику Kubernetes Lease
(`internal/platform/leader`, client-go `leaderelection`): river работает
только у лидера.
