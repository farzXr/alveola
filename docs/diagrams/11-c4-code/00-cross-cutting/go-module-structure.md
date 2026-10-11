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
├── api/                      # СГЕНЕРИРОВАНО из alveola-api.yaml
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
│   │   └── httpx/            # сцепление middleware, RequestID, Recoverer
│   │
│   ├── gateway/              # BFF, middleware, REST-обработчики, gRPC-клиенты
│   ├── identity/
│   ├── tenant/
│   ├── device/
│   │   ├── provisioning/     # сертификаты, коды привязки, отзыв
│   │   ├── identity/         # реестр устройств, привязка, площадка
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
# .golangci.yml
linters-settings:
  depguard:
    rules:
      # Никому, кроме самого monitoring, нельзя внутрь monitoring.
      monitoring-internals:
        files:
          - "**/internal/**"
          - "!**/internal/monitoring/**"
        deny:
          - pkg: alveola/internal/monitoring/domain
            desc: >
              Домен другого модуля недоступен. Используйте
              alveola/internal/monitoring/port — иначе выделение модуля в
              сервис на R2 станет breaking change (NFR-MAINT-1).
          - pkg: alveola/internal/monitoring/app
            desc: Сценарии другого модуля недоступны. Только port.
          - pkg: alveola/internal/monitoring/adapter
            desc: Адаптеры другого модуля недоступны. Только port.

      # Домен не знает об инфраструктуре — одно правило на все модули.
      domain-purity:
        files:
          - "**/internal/*/domain/**"
          - "**/internal/*/*/domain/**"
        deny:
          - pkg: alveola/internal/platform/pg
            desc: Доменный слой не знает о базе данных.
          - pkg: alveola/internal/platform/msgbus
            desc: Доменный слой не знает о шине сообщений.
          - pkg: github.com/jackc/pgx
            desc: Транзакция не передаётся в домен. Единица работы — в app.

      # platform не зависит от модулей.
      platform-purity:
        files:
          - "**/internal/platform/**"
        deny:
          - pkg: alveola/internal/
            desc: >
              Общая инфраструктура не импортирует модули. Требуется
              интерфейс в platform и реализация в модуле.
```

Блок `monitoring-internals` порождается для каждого модуля скриптом
[`scripts/gen-depguard.sh`](../../../../scripts/gen-depguard.sh) из
перечня каталогов `internal/*`: ручное поддержание восьми почти
одинаковых блоков разойдётся с раскладкой при первом же новом модуле.
Скрипт запускается в CI в режиме `--check` — расхождение
[`.golangci.yml`](../../../../.golangci.yml) с раскладкой каталогов
блокирует слияние.

Расхождение опасно именно молчаливостью: отсутствующий блок не является
ошибкой конфигурации — линтер не жалуется, сборка проходит, и новый
модуль просто оказывается без границы. Обнаруживается это тогда, когда
кто-то уже импортировал его внутренности, и правка стоит переписывания
вызывающего кода.

Порождаемые блоки в `.golangci.yml` ограничены маркерами
`BEGIN/END GENERATED`; всё остальное в файле правится вручную. Правила
`domain-purity`, `platform-purity` и `generated-in-adapters-only` не
порождаются: они одни на все модули и от раскладки не зависят.

Как альтернативу depguard допустимо взять `go-arch-lint`, где правила
задаются на уровне слоёв и компонентов декларативно; выбор оставлен за
началом реализации, но правило проверяется в CI в любом случае.

## 4. Композиция и жизненный цикл

Выбран Wire, а не fx (`13a-technology-stack.md`, раздел 3.3), поэтому
граф зависимостей виден в коде, а жизненный цикл пишется явно.

`wire.Build` вызывается **только внутри функции-инжектора в файле с
тегом сборки `wireinject`** — в обычной сборке участвует
сгенерированный `wire_gen.go`. Вызов `wire.Build` в `main` не
компилируется:

```go
//go:build wireinject

// internal/gateway/wire.go
func InitializeApp(ctx context.Context, cfg config.Config) (*App, func(), error) {
    wire.Build(
        pg.NewPool, ch.NewClient, authz.NewPermify, jobs.NewClient,
        tenant.NewService, monitoring.NewService,
        gateway.NewServer,
        wire.Struct(new(App), "*"),
    )
    return nil, nil, nil // тело заменяется генератором
}
```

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

    g, ctx := errgroup.WithContext(ctx)
    g.Go(func() error { return app.HTTP.Serve(ctx) }) // graceful shutdown внутри
    g.Go(func() error { return app.GRPC.Serve(ctx) })
    g.Go(func() error { return app.Consumers.Run(ctx) })
    g.Go(func() error { return app.Jobs.Run(ctx) })
    return g.Wait()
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
| `api/` | oapi-codegen (`std-http-server`) | `alveola-api.yaml` |
| `gen/` | buf + protoc-gen-go / go-grpc | `proto/*.proto` |
| `internal/*/adapter/repo/models` | Bob | схема БД после `goose up` |
| моки в `*_test.go` | mockery | интерфейсы портов |
| `.golangci.yml`, блоки depguard | `scripts/gen-depguard.sh` | раскладка `internal/` |

Эти каталоги **не редактируются вручную** и находятся под контролем
версий только для воспроизводимости сборки. Правка сгенерированного
файла переживёт до первой регенерации — и именно поэтому такой правки
не должно быть в принципе: она создаёт расхождение, которое CI
обнаружит не сразу.

Имена, порождаемые генераторами, обязаны совпадать с диаграммами уровня 4.
Два места, где расхождение уже возникало и закрыто явным правилом:

- у **каждой** операции OpenAPI задан `operationId`, потому что имя
  метода в сгенерированном `ServerInterface` берётся именно из него; без
  `operationId` oapi-codegen порождает имена вида
  `GetOrganizationsOrgIdDevices`, которых нет ни на одной диаграмме;
- `option go_package` в `.proto` задаёт путь `alveola/gen/<пакет>/v1`, и
  на диаграммах используется тот же путь (не `gen/tenantv1`).

## 6. Переход R0–R1 → R2

Что меняется при выделении модуля в отдельный сервис:

| Меняется | Не меняется |
|---|---|
| Появляется `cmd/<service>/main.go` | Пакеты `domain`, `app`, `adapter/repo` |
| Реализация чужих `port` подменяется на gRPC-клиенты | Сигнатуры `port` |
| Схема БД модуля переезжает в отдельный кластер либо остаётся в общем с разделением ролей | Миграции модуля |
| Helm-чарт на сервис | Внешние контракты (`.proto`, OpenAPI) |
| Порты `msgbus` получают реализацию на Kafka вместо таблицы outbox | Объявления портов в `app` |

Последняя строка правого столбца и есть содержание NFR-MAINT-1.
Проверяется она не описанием, а фактом: `buf breaking` при распиле
обязан пройти без изменений в контрактах.
