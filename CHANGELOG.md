# Журнал изменений

Формируется автоматически из истории git командой `make changelog`
(git-cliff, конфигурация `cliff.toml`). Вручную не редактируется:
правка пропадёт при следующей генерации. Изменение попадает сюда через
сообщение коммита в формате conventional commits с идентификатором
задачи.

## Не выпущено

### Тесты

- **platform:** testkit containers for postgres, clickhouse, redis, emqx, keycloak; CI step 11 [R0.1.6]

### Сборка

- **codegen:** oapi-codegen strict server and buf generation from contracts [R0.1.3]
- **deploy:** docker compose dev environment with postgres bootstrap [R0.1.4]

### Конвейер CI

- **repo:** pipeline steps 1-4, 6-8, 10 via Makefile targets, distroless image [R0.1.5]
- **repo:** changelog from conventional commits, PR template, commit message check [R0.1.7]

### Обслуживание

- **repo:** repository layout, empty binary and Makefile skeleton [R0.1.1]
- **repo:** domain module skeletons, depguard for nested modules, golangci-lint v2 config [R0.1.2]

