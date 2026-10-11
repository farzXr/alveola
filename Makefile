# Единая точка входа для команд проекта (00-conventions.md, раздел 4).
#
# Каждый шаг CI вызывает цель этого файла, а не команду напрямую: тогда
# конвейер переносим между системами CI (решение ОВ-11, 01-decisions.md),
# а локальный прогон совпадает с тем, что выполняет CI.
#
# Файл совместим с GNU Make 3.81 (штатная версия macOS): не используются
# .SHELLFLAGS, .ONESHELL и присваивание «!=».

SHELL := bash
.DEFAULT_GOAL := help

GO      ?= go
BIN_DIR := bin

# Инструменты, установленные через go install, лежат в GOPATH/bin; путь
# добавляется в PATH рецептов, чтобы цели работали и без настройки
# оболочки.
export PATH := $(shell $(GO) env GOPATH)/bin:$(PATH)

# golangci-lint — отдельный бинарь, не go tool (00-conventions.md,
# раздел 3.1). Версия закреплена в цели tools (R0.1.5).
GOLANGCI_LINT ?= golangci-lint

# Версия сборки: тег или сокращённый хеш коммита; вне git — dev.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

# Контракты читаются из docs/ и не копируются (00-conventions.md, раздел 1).
CONTRACTS_DIR := docs/phases/phase-b-requirements-and-contracts
OPENAPI_SPEC  := $(CONTRACTS_DIR)/api/alveola-api.yaml
PROTO_DIR     := $(CONTRACTS_DIR)/proto

# Локальное окружение. Переменные берутся из .env, если он есть; иначе
# действуют значения по умолчанию из docker-compose.yml.
COMPOSE_FILE_PATH := deploy/compose/docker-compose.yml
COMPOSE := docker compose -f $(COMPOSE_FILE_PATH) $(if $(wildcard .env),--env-file .env,)

.PHONY: help
help: ## Показать список целей
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  %-20s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

.PHONY: bin
bin: ## Собрать исполняемый файл bin/alveola (статически, без CGO)
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/alveola ./cmd/alveola

.PHONY: vet
vet: ## go vet по всему модулю
	$(GO) vet ./...

.PHONY: up
up: ## Поднять локальное окружение и дождаться готовности всех сервисов
	$(COMPOSE) up -d --wait --wait-timeout 300

.PHONY: down
down: ## Остановить локальное окружение и удалить его данные
	$(COMPOSE) down --volumes --remove-orphans

.PHONY: ps
ps: ## Состояние сервисов локального окружения
	$(COMPOSE) ps

.PHONY: gen
gen: gen-api gen-proto ## Вся кодогенерация (повторный запуск не даёт диффа)

.PHONY: gen-api
gen-api: ## Go-сервер из OpenAPI → api/api.gen.go (oapi-codegen)
	$(GO) tool oapi-codegen -config api/oapi-codegen.yaml $(OPENAPI_SPEC)

.PHONY: gen-proto
gen-proto: ## Go-код gRPC из .proto → gen/ (buf, protoc-gen-go, protoc-gen-go-grpc)
	rm -rf gen
	cd $(PROTO_DIR) && $(GO) tool buf generate

.PHONY: gen-check
gen-check: gen ## Сгенерированный код совпадает с контрактом (нет диффа после make gen)
	@# Сравнение с индексом git, а не с последним коммитом: локально
	@# достаточно добавить результат генерации (git add), в CI индекс
	@# совпадает с коммитом. Новые файлы ловит ls-files --others.
	@changes="$$(git diff --name-only -- api gen; git ls-files --others --exclude-standard -- api gen)"; \
	if [ -n "$$changes" ]; then \
		echo "сгенерированный код расходится с контрактом; выполните make gen и закоммитьте:"; \
		echo "$$changes"; \
		exit 1; \
	fi; \
	echo "сгенерированный код соответствует контрактам"

.PHONY: lint
lint: lint-go lint-boundaries ## Все статические проверки

.PHONY: lint-go
lint-go: ## golangci-lint, включая depguard (границы модулей)
	$(GOLANGCI_LINT) run ./...

.PHONY: lint-boundaries
lint-boundaries: ## Блоки depguard против раскладки internal/ и самопроверка правил
	bash scripts/gen-depguard.sh --check
	GOLANGCI_LINT=$(GOLANGCI_LINT) bash scripts/test-depguard.sh

.PHONY: depguard
depguard: ## Перепорождить блоки depguard после изменения раскладки internal/
	bash scripts/gen-depguard.sh --write

.PHONY: clean
clean: ## Удалить собранные файлы
	rm -rf $(BIN_DIR)
