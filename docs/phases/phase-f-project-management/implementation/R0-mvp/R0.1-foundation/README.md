# R0.1 — Фундамент репозитория и CI

**Релиз:** [R0 — MVP / Walking Skeleton](../README.md)  
**Оглавление:** [../../README.md](../../README.md)

Ни одной строки бизнес-кода: только то, без чего первая же строка
бизнес-кода обходит проверки.

## Задачи этапа

Выполняются сверху вниз; столбец «Зависит от» перечисляет задачи, которые обязаны быть завершены раньше.

| ID | Задача | Результат | Зависит от | Трассировка |
|---|---|---|---|---|
| [R0.1.1](R0.1.1-repo-layout.md) | Раскладка каталогов по `go-module-structure.md`: `cmd/alveola`, `internal/platform/*`, `migrations/{postgres,clickhouse}`, `deploy/`; версия Go 1.27 в `go.mod` | Пустой бинарь собирается | — | NFR-MAINT-1 |
| [R0.1.2](R0.1.2-module-skeletons.md) | Заготовки двенадцати модулей домена (`port/`, `domain/`, `app/`, `adapter/`) без кода | `scripts/gen-depguard.sh` порождает блоки для всех модулей; `--check` проходит | [R0.1.1](R0.1.1-repo-layout.md) | NFR-MAINT-1 |
| [R0.1.3](R0.1.3-codegen-contracts.md) | Кодогенерация из контрактов: oapi-codegen (`std-http-server`) → `api/`, buf → `gen/`; одна команда регенерации | `api/` и `gen/` порождаются из `alveola-api.yaml` и `proto/`; повторная генерация не даёт диффа | [R0.1.1](R0.1.1-repo-layout.md) | О-4 |
| [R0.1.4](R0.1.4-dev-compose.md) | Локальное окружение `dev` на Docker Compose: PostgreSQL 17, ClickHouse, Redis, один узел EMQX, Keycloak, SMTP-заглушка | `docker compose up` поднимает всё; описано в README | [R0.1.1](R0.1.1-repo-layout.md) | `10-test-strategy.md`, раздел 3 |
| [R0.1.5](R0.1.5-ci-pipeline.md) | CI-конвейер, шаги 1–4, 6–8, 10 (`11-cicd`, раздел 2): линтеры и скрипты проверки комплекта, gitleaks, `go test -race`, `buf breaking`, проверка миграций, govulncheck и osv-scanner, сборка distroless-образа, gosec и Trivy | Запрос на слияние с нарушением любого шага не сливается | [R0.1.2](R0.1.2-module-skeletons.md), [R0.1.3](R0.1.3-codegen-contracts.md), [R0.0.3](../R0.0-decisions/R0.0.3-choose-ci-registry.md) | NFR-SEC-8 (часть R0), О-5 |
| [R0.1.6](R0.1.6-integration-test-harness.md) | Шаг 11 конвейера: каркас интеграционных тестов на testcontainers (PostgreSQL, ClickHouse, Redis, EMQX, Keycloak) | Пример интеграционного теста проходит в CI | [R0.1.5](R0.1.5-ci-pipeline.md) | `10-test-strategy.md`, раздел 2 |
| [R0.1.7](R0.1.7-changelog-pr-template.md) | Changelog из conventional commits; шаблон запроса на слияние с чек-листом раздела 4.1 roadmap | Changelog формируется автоматически | [R0.1.5](R0.1.5-ci-pipeline.md) | `11-cicd`, раздел 1 |

## Контрольная точка и примечания

Шаг 5 конвейера (совместимость Avro против реестра) включается вместе с
реестром схем на R2 (R2.2.3); шаг 9 (подпись образа) — на R1 вместе с
NFR-SEC-8 (R1.8.1); шаг 12 появляется в R0.2.6 и далее только растёт.
