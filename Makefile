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
# Отчёты проверок и перечень состава образа (в .gitignore).
DIST_DIR := dist

# Инструменты, установленные через go install, лежат в GOBIN (по
# умолчанию GOPATH/bin); путь добавляется в PATH рецептов, чтобы цели
# работали и без настройки оболочки.
GO_INSTALL_DIR := $(or $(shell $(GO) env GOBIN),$(shell $(GO) env GOPATH)/bin)
export PATH := $(GO_INSTALL_DIR):$(PATH)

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

# Образ (шаг 8). В CI имя — $(REGISTRY_URL)/alveola/alveola, тег — полный
# SHA коммита; тег latest не используется (R0.0.3).
IMAGE     ?= alveola
IMAGE_TAG ?= $(VERSION)

# ---------------------------------------------------------------------
# Внешние инструменты проверок и их версии.
#
# Генераторы кода закреплены директивой tool в go.mod и вызываются через
# go tool (00-conventions.md, раздел 3.1). Линтеры и сканеры ниже туда не
# входят: их зависимости смешались бы с зависимостями приложения в
# go.sum, а golangci-lint прямо не рекомендует такую установку. Они
# ставятся go install в GOPATH/bin (make tools) — версии здесь, в одном
# месте, и одинаковы локально и в CI.
#
# golangci-lint ставится из исходников, а не готовым бинарём: линтер,
# собранный более старой версией Go, чем указана в go.mod (go 1.27),
# отказывается анализировать модуль.
# ---------------------------------------------------------------------
# 2.14.0 (R1.8.1): 2.13.2 (golang.org/x/tools 0.49) не читает данные
# экспорта пакетов go1.27.2 — «export data version 5 is greater than
# maximum supported version 4».
GOLANGCI_LINT_VERSION := v2.14.0
GITLEAKS_VERSION      := v8.30.1
GOVULNCHECK_VERSION   := v1.8.0
OSV_SCANNER_VERSION   := v2.6.0
GOSEC_VERSION         := v2.29.0
ACTIONLINT_VERSION    := v1.7.12
SYFT_VERSION          := v1.54.0
HELM_VERSION          := v4.3.0
KUBECONFORM_VERSION   := v0.7.0
# Подпись образа (шаг 9) и учебный кластер политики допуска (R1.8.1).
COSIGN_VERSION        := v3.1.3
K3D_VERSION           := v5.9.0

TOOL_golangci-lint := github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
TOOL_gitleaks      := github.com/zricethezav/gitleaks/v8@$(GITLEAKS_VERSION)
TOOL_govulncheck   := golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
TOOL_osv-scanner   := github.com/google/osv-scanner/v2/cmd/osv-scanner@$(OSV_SCANNER_VERSION)
TOOL_gosec         := github.com/securego/gosec/v2/cmd/gosec@$(GOSEC_VERSION)
TOOL_actionlint    := github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)
TOOL_syft          := github.com/anchore/syft/cmd/syft@$(SYFT_VERSION)
TOOL_helm          := helm.sh/helm/v4/cmd/helm@$(HELM_VERSION)
TOOL_kubeconform   := github.com/yannh/kubeconform/cmd/kubeconform@$(KUBECONFORM_VERSION)
TOOL_cosign        := github.com/sigstore/cosign/v3/cmd/cosign@$(COSIGN_VERSION)
TOOL_k3d           := github.com/k3d-io/k3d/v5@$(K3D_VERSION)
GO_TOOLS := golangci-lint gitleaks govulncheck osv-scanner gosec actionlint syft helm kubeconform cosign k3d

# golangci-lint по умолчанию — тот, что ставит make tool-golangci-lint;
# версию сверяет цель golangci-lint-ensure перед каждым запуском (R1.8.6).
GOLANGCI_LINT ?= $(GO_INSTALL_DIR)/golangci-lint
HELM          ?= helm
KUBECONFORM   ?= kubeconform
COSIGN        ?= cosign

# Чарт монолита и окружение staging (R0.3.9). Версия Kubernetes проверки
# схем — нижняя граница кластеров Selectel (R0.0.4). Пространство имён
# приложения — gateway (R2.1.1; 12-deployment-plan.md, раздел 1.1).
HELM_CHART      := deploy/helm/alveola
HELM_NAMESPACE  := gateway
K8S_VERSION     := 1.34.0
# Схемы CRD операторов (CloudNativePG, Altinity) — из каталога datree:
# в стандартном наборе kubeconform их нет.
KUBECONFORM_FLAGS := -strict -summary -kubernetes-version $(K8S_VERSION) \
	-schema-location default \
	-schema-location 'https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json'

# Инструменты на Node.js запускаются через npx с закреплённой версией:
# корневой package.json принадлежит монорепозиторию клиента (R0.9.1), и
# смешивать с ним линтеры CI незачем.
SPECTRAL  ?= npx --yes @stoplight/spectral-cli@6.17.0
SQUAWK    ?= npx --yes squawk-cli@2.66.0
GIT_CLIFF ?= npx --yes git-cliff@2.14.2

# Trivy — готовый бинарь официального установщика (make tool-trivy):
# сборка из исходников занимает минуты и тянет сотни модулей. Локально
# подойдёт и brew install trivy той же минорной версии.
TRIVY         ?= trivy
TRIVY_VERSION := v0.75.0

# promtool — проверка и модульные тесты правил Prometheus (R0.6.4):
# готовый бинарь из выпуска Prometheus. go install невозможен — go.mod
# Prometheus содержит директивы replace. Ветка 3.5 — выпуск длительной
# поддержки.
PROMTOOL         ?= promtool
PROMTOOL_VERSION := 3.5.0
PROMETHEUS_RULES := deploy/monitoring/prometheus

# amtool — проверка конфигурации и маршрутов Alertmanager (R2.6.2): готовый
# бинарь выпуска той же версии, что Alertmanager стека наблюдаемости
# (чарт prometheus, deploy/observability/install.sh).
AMTOOL          ?= amtool
AMTOOL_VERSION  := 0.34.1
ALERTMANAGER_CONFIG := deploy/monitoring/alertmanager/alveola.yaml

# Kyverno CLI — модульные тесты политик допуска (R1.8.1): готовый бинарь
# выпуска; go install невозможен — go.mod Kyverno содержит директивы
# replace. Версия — та же, что у Kyverno в кластере (чарт
# KYVERNO_CHART_VERSION, deploy/staging/install.sh).
KYVERNO               ?= kyverno
KYVERNO_VERSION       := 1.19.1
KYVERNO_CHART_VERSION := 3.9.1

# OpenTofu и tflint — описания облачной инфраструктуры (R2.1.1,
# deploy/tofu): готовые бинари выпусков (контрольные суммы — файлы
# выпусков). Поставщики tofu init кладёт в общий кэш: aws весит сотни
# мегабайт, и три каталога (модуль и два окружения) не должны качать его
# трижды.
TOFU              ?= tofu
TOFU_VERSION      := 1.13.1
TFLINT            ?= tflint
TFLINT_VERSION    := 0.64.0
TOFU_DIRS         := deploy/tofu/modules/cluster deploy/tofu/envs/prod deploy/tofu/envs/staging
TOFU_PLUGIN_CACHE ?= $(HOME)/.cache/alveola/tofu-plugins

# Клиентская часть (R0.9.1): pnpm той версии, что указана в поле
# packageManager корневого package.json (corepack enable). Turborepo по
# умолчанию отправляет обезличенную статистику запусков в Vercel; сборке
# она не нужна.
PNPM ?= pnpm
export TURBO_TELEMETRY_DISABLED := 1

# Ревизия, с которой сравниваются контракты (buf breaking) и миграции.
# Локально — ветка main; в CI задаётся базовая ветка запроса на слияние.
BASE_REF ?= main

.PHONY: help
help: ## Показать список целей
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_%-]+:.*## / {printf "  %-20s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

# --- Инструменты -------------------------------------------------------

.PHONY: tools
tools: $(addprefix tool-,$(GO_TOOLS)) tool-trivy tool-promtool tool-amtool tool-kyverno tool-tofu tool-tflint ## Установить линтеры и сканеры закреплённых версий в GOPATH/bin

.PHONY: tool-trivy
tool-trivy: ## Установить Trivy $(TRIVY_VERSION) официальным установщиком в GOPATH/bin
	curl -sSfL https://raw.githubusercontent.com/aquasecurity/trivy/main/contrib/install.sh \
		| sh -s -- -b "$$($(GO) env GOPATH)/bin" $(TRIVY_VERSION)

.PHONY: tool-promtool
tool-promtool: ## Установить promtool $(PROMTOOL_VERSION) из выпуска Prometheus в GOPATH/bin (контрольная сумма — sha256sums.txt выпуска)
	@set -e; os=$$($(GO) env GOOS); arch=$$($(GO) env GOARCH); \
	name=prometheus-$(PROMTOOL_VERSION).$$os-$$arch; \
	base=https://github.com/prometheus/prometheus/releases/download/v$(PROMTOOL_VERSION); \
	tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	curl -sSfL -o "$$tmp/$$name.tar.gz" "$$base/$$name.tar.gz"; \
	curl -sSfL -o "$$tmp/sha256sums.txt" "$$base/sha256sums.txt"; \
	(cd "$$tmp" && grep " $$name.tar.gz\$$" sha256sums.txt | shasum -a 256 -c -); \
	tar -xzf "$$tmp/$$name.tar.gz" -C "$$tmp" "$$name/promtool"; \
	install -m 0755 "$$tmp/$$name/promtool" "$$($(GO) env GOPATH)/bin/promtool"

.PHONY: tool-amtool
tool-amtool: ## Установить amtool $(AMTOOL_VERSION) из выпуска Alertmanager в GOPATH/bin (контрольная сумма — sha256sums.txt выпуска)
	@set -e; os=$$($(GO) env GOOS); arch=$$($(GO) env GOARCH); \
	name=alertmanager-$(AMTOOL_VERSION).$$os-$$arch; \
	base=https://github.com/prometheus/alertmanager/releases/download/v$(AMTOOL_VERSION); \
	tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	curl -sSfL -o "$$tmp/$$name.tar.gz" "$$base/$$name.tar.gz"; \
	curl -sSfL -o "$$tmp/sha256sums.txt" "$$base/sha256sums.txt"; \
	(cd "$$tmp" && grep " $$name.tar.gz\$$" sha256sums.txt | shasum -a 256 -c -); \
	tar -xzf "$$tmp/$$name.tar.gz" -C "$$tmp" "$$name/amtool"; \
	install -m 0755 "$$tmp/$$name/amtool" "$$($(GO) env GOPATH)/bin/amtool"

.PHONY: tool-kyverno
tool-kyverno: ## Установить Kyverno CLI $(KYVERNO_VERSION) из выпуска в GOPATH/bin (контрольная сумма — checksums.txt выпуска)
	@set -e; os=$$($(GO) env GOOS); arch=$$($(GO) env GOARCH); [ "$$arch" = amd64 ] && arch=x86_64; \
	name=kyverno-cli_v$(KYVERNO_VERSION)_$${os}_$${arch}.tar.gz; \
	base=https://github.com/kyverno/kyverno/releases/download/v$(KYVERNO_VERSION); \
	tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	curl -sSfL -o "$$tmp/$$name" "$$base/$$name"; \
	curl -sSfL -o "$$tmp/checksums.txt" "$$base/checksums.txt"; \
	(cd "$$tmp" && grep " $$name\$$" checksums.txt | shasum -a 256 -c -); \
	tar -xzf "$$tmp/$$name" -C "$$tmp" kyverno; \
	install -m 0755 "$$tmp/kyverno" "$$($(GO) env GOPATH)/bin/kyverno"

.PHONY: tool-tofu
tool-tofu: ## Установить OpenTofu $(TOFU_VERSION) из выпуска в GOPATH/bin (контрольная сумма — SHA256SUMS выпуска)
	@set -e; os=$$($(GO) env GOOS); arch=$$($(GO) env GOARCH); \
	name=tofu_$(TOFU_VERSION)_$${os}_$${arch}.tar.gz; \
	base=https://github.com/opentofu/opentofu/releases/download/v$(TOFU_VERSION); \
	tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	curl -sSfL -o "$$tmp/$$name" "$$base/$$name"; \
	curl -sSfL -o "$$tmp/SHA256SUMS" "$$base/tofu_$(TOFU_VERSION)_SHA256SUMS"; \
	(cd "$$tmp" && grep " $$name\$$" SHA256SUMS | shasum -a 256 -c -); \
	tar -xzf "$$tmp/$$name" -C "$$tmp" tofu; \
	install -m 0755 "$$tmp/tofu" "$$($(GO) env GOPATH)/bin/tofu"

.PHONY: tool-tflint
tool-tflint: ## Установить tflint $(TFLINT_VERSION) из выпуска в GOPATH/bin (контрольная сумма — checksums.txt выпуска)
	@set -e; os=$$($(GO) env GOOS); arch=$$($(GO) env GOARCH); \
	name=tflint_$${os}_$${arch}.zip; \
	base=https://github.com/terraform-linters/tflint/releases/download/v$(TFLINT_VERSION); \
	tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	curl -sSfL -o "$$tmp/$$name" "$$base/$$name"; \
	curl -sSfL -o "$$tmp/checksums.txt" "$$base/checksums.txt"; \
	(cd "$$tmp" && grep " $$name\$$" checksums.txt | shasum -a 256 -c -); \
	unzip -q -o "$$tmp/$$name" tflint -d "$$tmp"; \
	install -m 0755 "$$tmp/tflint" "$$($(GO) env GOPATH)/bin/tflint"

# Инструменты собираются тем выпуском Go, что указан строкой toolchain в
# go.mod (R1.8.1), а не тем, что установлен в системе: go install
# pkg@версия строку toolchain модуля не читает, и анализаторы оказались бы
# собраны выпуском старше того, которым собирается модуль.
GO_TOOLCHAIN := $(shell awk '$$1 == "toolchain" { print $$2 }' go.mod 2>/dev/null)

tool-%: ## Установить один инструмент: make tool-golangci-lint
	@test -n "$(TOOL_$*)" || { echo "неизвестный инструмент: $*" >&2; exit 1; }
	GOTOOLCHAIN=$(or $(GO_TOOLCHAIN),auto) $(GO) install $(TOOL_$*)

# --- Сборка и окружение ------------------------------------------------

.PHONY: bin
bin: ## Собрать исполняемый файл bin/alveola (статически, без CGO)
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/alveola ./cmd/alveola

.PHONY: vet
vet: ## go vet по всему модулю
	$(GO) vet ./...

.PHONY: run
run: ## Запустить alveola serve с переменными из .env (Ctrl+C — корректная остановка)
	@# set -a экспортирует все переменные .env, в том числе ALVEOLA_*,
	@# которые читает приложение (00-conventions.md, раздел 5).
	set -a; if [ -f .env ]; then . ./.env; fi; set +a; \
		$(GO) run -ldflags '-X main.version=$(VERSION)' ./cmd/alveola serve

.PHONY: migrate
migrate: ## Применить миграции PostgreSQL и ClickHouse и схему отношений Permify к локальному окружению (alveola migrate up; migrate clickhouse up; migrate permify)
	set -a; if [ -f .env ]; then . ./.env; fi; set +a; \
		$(GO) run ./cmd/alveola migrate up && \
		$(GO) run ./cmd/alveola migrate clickhouse up && \
		$(GO) run ./cmd/alveola migrate permify

.PHONY: up
up: dev-pki ## Поднять локальное окружение и дождаться готовности всех сервисов
	$(COMPOSE) up -d --wait --wait-timeout 300

# PKI dev (R1.1.1): корни, промежуточные центры, ключ провизионера и
# сертификат сервера localhost — процедурой deploy/pki/pki.sh без паролей.
# Каталог вне git; существующий не перезаписывается (make down его не
# удаляет: том step-ca удаляется, материал остаётся).
DEV_PKI := deploy/compose/pki
.PHONY: dev-pki
dev-pki: ## PKI устройств dev для deploy/compose (deploy/pki/pki.sh dev), если её ещё нет
	@test -f $(DEV_PKI)/step-ca.json || deploy/pki/pki.sh dev $(DEV_PKI)

.PHONY: down
down: ## Остановить локальное окружение и удалить его данные
	@# Профиль observability — чтобы остановить и Prometheus с Grafana, если
	@# их поднимал make observability-up.
	$(COMPOSE) --profile observability down --volumes --remove-orphans

.PHONY: ps
ps: ## Состояние сервисов локального окружения
	$(COMPOSE) ps

# Стек наблюдаемости dev (R1.7.1): Prometheus с правилами
# deploy/monitoring/prometheus и Grafana с дашбордами deploy/monitoring/grafana
# (профиль observability в docker-compose.yml). Приложение — make run на
# хосте: Prometheus опрашивает его служебный слушатель :9090.
.PHONY: observability-up
observability-up: ## Prometheus (:9091) и Grafana (:3000) с правилами и дашбордами deploy/monitoring; приложение — make run
	$(COMPOSE) --profile observability up -d --wait --wait-timeout 120 prometheus grafana

# --- Кодогенерация -----------------------------------------------------

.PHONY: gen
gen: gen-api gen-proto gen-avro gen-ts gen-wire gen-db gen-mocks gen-monitoring ## Вся кодогенерация (повторный запуск не даёт диффа)

.PHONY: gen-api
gen-api: ## Go-сервер из OpenAPI → api/api.gen.go (oapi-codegen) и заглушки нереализованных операций Gateway
	$(GO) tool oapi-codegen -config api/oapi-codegen.yaml $(OPENAPI_SPEC)
	bash scripts/gen-unimplemented.sh

.PHONY: gen-proto
gen-proto: ## Go-код gRPC из .proto → gen/ (buf, protoc-gen-go, protoc-gen-go-grpc)
	rm -rf gen
	cd $(PROTO_DIR) && $(GO) tool buf generate

.PHONY: gen-ts
gen-ts: web-install ## TS-типы клиента из OpenAPI → packages/api-client/src/schema.gen.ts (openapi-typescript)
	$(PNPM) run gen

.PHONY: gen-wire
gen-wire: ## Граф зависимостей Wire → cmd/*/wire_gen.go
	$(GO) tool wire gen ./cmd/alveola ./cmd/notification ./cmd/telemetry-ingestion ./cmd/telemetry-aggregation \
		./cmd/monitoring ./cmd/device-runtime ./cmd/devices ./cmd/tenant ./cmd/identity ./cmd/admin ./cmd/scheduler \
		./cmd/gateway

.PHONY: gen-db
gen-db: ## Модели Bob из схемы после миграций во временном PostgreSQL (нужен Docker)
	bash scripts/gen-db.sh

.PHONY: gen-avro
gen-avro: ## Avro-схемы топиков из 06-data-contracts.md (раздел 3) → gen/avro/ (после gen-proto: тот очищает gen/)
	python3 scripts/gen-avro.py

.PHONY: gen-monitoring
gen-monitoring: ## Записи Prometheus HTTP по модулям ядра из путей OpenAPI → modules.rules.yaml; скорость расходования бюджета по Каталогу SLO → slo.rules.yaml
	python3 scripts/gen-module-rules.py
	python3 scripts/gen-slo-rules.py

.PHONY: gen-mocks
gen-mocks: ## Моки портов (mockery) по .mockery.yaml → mocks/ рядом с интерфейсом
	@# Каталоги mocks удаляются перед генерацией: мок удалённого порта
	@# иначе остался бы в репозитории.
	find internal -type d -name mocks -not -path '*/node_modules/*' -prune -exec rm -rf {} +
	$(GO) tool mockery

# Каталоги и файлы, которые порождает make gen; gen-check сверяет их с
# индексом git. Каталоги моделей Bob ищутся при выполнении (присваивание
# «=», а не «:=»): к этому моменту gen-db уже создал новые.
GENERATED = api gen cmd/alveola/wire_gen.go cmd/notification/wire_gen.go cmd/telemetry-ingestion/wire_gen.go \
	cmd/telemetry-aggregation/wire_gen.go cmd/monitoring/wire_gen.go cmd/device-runtime/wire_gen.go cmd/devices/wire_gen.go \
	cmd/tenant/wire_gen.go cmd/identity/wire_gen.go cmd/admin/wire_gen.go cmd/scheduler/wire_gen.go cmd/gateway/wire_gen.go \
	packages/api-client/src/schema.gen.ts \
	internal/gateway/adapter/httpin/unimplemented.gen.go deploy/monitoring/prometheus/modules.rules.yaml \
	deploy/monitoring/prometheus/slo.rules.yaml \
	$(shell find internal -type d \( -name models -o -name dberrors -o -name mocks \) -not -path '*/node_modules/*' 2>/dev/null)

.PHONY: gen-check
gen-check: gen ## Сгенерированный код совпадает с контрактом (нет диффа после make gen)
	@# Сравнение с индексом git, а не с последним коммитом: локально
	@# достаточно добавить результат генерации (git add), в CI индекс
	@# совпадает с коммитом. Новые файлы ловит ls-files --others.
	@changes="$$(git diff --name-only -- $(GENERATED); git ls-files --others --exclude-standard -- $(GENERATED))"; \
	if [ -n "$$changes" ]; then \
		echo "сгенерированный код расходится с контрактом; выполните make gen и закоммитьте:"; \
		echo "$$changes"; \
		exit 1; \
	fi; \
	echo "сгенерированный код соответствует контрактам"

# --- Шаг 1. Lint -------------------------------------------------------

.PHONY: lint
lint: lint-go lint-boundaries lint-proto lint-openapi lint-docs lint-diagrams lint-ci lint-helm lint-services lint-tofu lint-alerts lint-scrape lint-dashboards lint-policy lint-localization ## Шаг 1: все статические проверки

# Линтер в GOPATH/bin, оставшийся от прежней версии (обновление версии
# в этом файле не переустанавливает его), даёт ложные typecheck: 2.13.2
# не читает данные экспорта go1.27.3 (R1.8.6). Поэтому версия сверяется
# перед запуском: линтер по умолчанию при расхождении переустанавливается
# сам, заданный через GOLANGCI_LINT — останавливает проверку с понятной
# ошибкой вместо ложных замечаний.
.PHONY: golangci-lint-ensure
golangci-lint-ensure:
	@want='$(GOLANGCI_LINT_VERSION:v%=%)'; \
	have=$$($(GOLANGCI_LINT) version --short 2>/dev/null || true); \
	if [ "$$have" = "$$want" ]; then exit 0; fi; \
	if [ "$(origin GOLANGCI_LINT)" != "file" ]; then \
		echo "GOLANGCI_LINT=$(GOLANGCI_LINT): версия «$${have:-не найден}», нужна $$want (make tool-golangci-lint)" >&2; \
		exit 1; \
	fi; \
	echo "golangci-lint «$${have:-не найден}» вместо $$want — установка закреплённой версии"; \
	$(MAKE) --no-print-directory tool-golangci-lint

.PHONY: lint-go
lint-go: golangci-lint-ensure ## golangci-lint, включая depguard (границы модулей)
	@# config verify сверяет .golangci.yml со схемой v2: ключ в старом
	@# месте (linters-settings) при обычном запуске молча игнорируется.
	$(GOLANGCI_LINT) config verify
	$(GOLANGCI_LINT) run ./...

.PHONY: lint-boundaries
lint-boundaries: golangci-lint-ensure ## Блоки depguard против раскладки internal/ и самопроверка правил
	bash scripts/gen-depguard.sh --check
	GOLANGCI_LINT=$(GOLANGCI_LINT) bash scripts/test-depguard.sh

.PHONY: depguard
depguard: ## Перепорождить блоки depguard после изменения раскладки internal/
	bash scripts/gen-depguard.sh --write

.PHONY: lint-proto
lint-proto: ## buf lint по контрактам gRPC
	$(GO) tool buf lint $(PROTO_DIR)

.PHONY: lint-openapi
lint-openapi: ## spectral по alveola-api.yaml (блокируют только ошибки)
	$(SPECTRAL) lint --ruleset .spectral.yaml --fail-severity error --display-only-failures $(OPENAPI_SPEC)

.PHONY: lint-docs
lint-docs: ## Скрипты проверки комплекта: OpenAPI, proto, трассируемость, диаграммы
	python3 scripts/check-openapi.py
	python3 scripts/check-proto.py
	python3 scripts/check-traceability.py
	python3 scripts/check-puml.py

.PHONY: lint-diagrams
lint-diagrams: ## Разбор и полный рендеринг диаграмм PlantUML с поиском следов ошибок
	bash scripts/render-diagrams.sh --check
	bash scripts/render-diagrams.sh
	bash scripts/check-rendered-diagrams.sh

.PHONY: lint-ci
lint-ci: ## actionlint по описаниям конвейера .github/workflows
	actionlint

# Перечень выделенных сервисов: cmd/<сервис>, deploy/helm/<сервис>,
# deploy/argocd/staging/<сервис>.yaml. Сверяет make lint-services.
# Сервисы телеметрии — в пространстве имён telemetry (R2.5.3), Notifications
# — в notifications, Monitoring & Rules — в monitoring-rules, Device Runtime —
# в devices рядом с брокером (R2.5.4), Device Identity и Device Provisioning
# (сервис devices) — там же (R2.5.5); Tenant, Identity, планировщик и
# Gateway — в одноимённых, Platform Admin — в platform-admin (R2.5.6);
# соответствие — service-ns.
SERVICES := notification telemetry-ingestion telemetry-aggregation monitoring device-runtime devices \
	tenant identity admin scheduler gateway
service-ns = case $(1) in (notification) echo notifications;; (monitoring) echo monitoring-rules;; \
	(device-runtime|devices) echo devices;; (tenant|identity|scheduler|gateway) echo $(1);; \
	(admin) echo platform-admin;; (*) echo telemetry;; esac

.PHONY: lint-services
lint-services: ## Сверка шаблона сервисов: чарт, приложение ArgoCD, конвейер, версия (scripts/check-services.py)
	python3 scripts/check-services.py $(SERVICES)

.PHONY: lint-helm
lint-helm: ## helm lint и схемы Kubernetes чарта (staging и prod) и манифестов deploy/staging, deploy/prod (kubeconform)
	@# Тег образа обязателен шаблоном; для проверки — любой, кроме latest.
	$(HELM) lint $(HELM_CHART) -f $(HELM_CHART)/values-staging.yaml --set image.tag=lint
	$(HELM) template alveola $(HELM_CHART) -n $(HELM_NAMESPACE) -f $(HELM_CHART)/values-staging.yaml \
		--set image.tag=lint | $(KUBECONFORM) $(KUBECONFORM_FLAGS)
	@# prod: Rollout blueGreen (R2.5.7) и образ по дайджесту.
	$(HELM) lint $(HELM_CHART) -f $(HELM_CHART)/values-prod.yaml --set image.tag=lint
	$(HELM) template alveola $(HELM_CHART) -n $(HELM_NAMESPACE) -f $(HELM_CHART)/values-prod.yaml \
		--set image.tag=lint --set image.digest=sha256:$$(printf '0%.0s' $$(seq 64)) | $(KUBECONFORM) $(KUBECONFORM_FLAGS)
	@# Мост MQTT → Kafka (R2.2.5): оба окружения; один воркер в prod — отказ
	@# рендеринга, а не предупреждение (12-deployment-plan.md, раздел 3.1).
	$(HELM) lint deploy/helm/kafka-connect
	$(HELM) template kafka-connect deploy/helm/kafka-connect -n telemetry | $(KUBECONFORM) $(KUBECONFORM_FLAGS)
	$(HELM) template kafka-connect deploy/helm/kafka-connect -n telemetry -f deploy/helm/kafka-connect/values-staging.yaml \
		| $(KUBECONFORM) $(KUBECONFORM_FLAGS)
	@if $(HELM) template kafka-connect deploy/helm/kafka-connect -n telemetry --set replicaCount=1 >/dev/null 2>&1; then \
		echo "чарт kafka-connect принял replicaCount=1 при environment=prod" >&2; exit 1; \
	fi
	@# Выделенные сервисы (R2.5.1): оба окружения; сверка шаблона — lint-services.
	@for svc in $(SERVICES); do \
		$(HELM) dependency build deploy/helm/$$svc >/dev/null && \
		$(HELM) lint deploy/helm/$$svc -f deploy/helm/$$svc/values-staging.yaml --set image.tag=lint && \
		$(HELM) lint deploy/helm/$$svc -f deploy/helm/$$svc/values-prod.yaml --set image.tag=lint && \
		ns=$$($(call service-ns,$$svc)); \
		$(HELM) template $$svc deploy/helm/$$svc -n $$ns -f deploy/helm/$$svc/values-staging.yaml --set image.tag=lint \
			| $(KUBECONFORM) $(KUBECONFORM_FLAGS) && \
		$(HELM) template $$svc deploy/helm/$$svc -n $$ns -f deploy/helm/$$svc/values-prod.yaml --set image.tag=lint \
			| $(KUBECONFORM) $(KUBECONFORM_FLAGS) || exit 1; \
	done
	kubectl kustomize deploy/staging | $(KUBECONFORM) $(KUBECONFORM_FLAGS)
	kubectl kustomize deploy/prod | $(KUBECONFORM) $(KUBECONFORM_FLAGS)
	$(KUBECONFORM) $(KUBECONFORM_FLAGS) deploy/staging/cluster-issuer.yaml
	@# ArgoCD (R2.1.1): проект и приложение staging (подстановки @…@ —
	@# строки, схеме они не мешают) и значения чарта argo-cd.
	$(KUBECONFORM) $(KUBECONFORM_FLAGS) deploy/argocd/project.yaml deploy/argocd/staging/application.yaml \
		deploy/argocd/staging/notification.yaml deploy/argocd/staging/telemetry-ingestion.yaml \
		deploy/argocd/staging/telemetry-aggregation.yaml deploy/argocd/staging/monitoring.yaml \
		deploy/argocd/staging/device-runtime.yaml deploy/argocd/staging/devices.yaml \
		deploy/argocd/staging/tenant.yaml deploy/argocd/staging/identity.yaml deploy/argocd/staging/admin.yaml \
		deploy/argocd/staging/scheduler.yaml deploy/argocd/staging/gateway.yaml
	@# Стек наблюдаемости (R2.6.1): сетевые политики observability и
	@# манифесты стенда проверки make test-observability.
	$(KUBECONFORM) $(KUBECONFORM_FLAGS) deploy/observability/networkpolicy.yaml test/observability/k8s/*.yaml

# Описания облачной инфраструктуры (R2.1.1, deploy/tofu): формат, проверка
# конфигурации, модульные тесты tofu test (поставщики — заглушки
# mock_provider, облако не нужно) и tflint. Версии поставщиков — из
# файлов блокировки (-lockfile=readonly: расхождение — ошибка, а не
# тихое обновление).
.PHONY: lint-tofu
lint-tofu: ## OpenTofu: fmt, validate, tofu test модуля кластера и окружений, tflint (deploy/tofu)
	$(TOFU) fmt -check -recursive deploy/tofu
	@mkdir -p $(TOFU_PLUGIN_CACHE)
	@set -e; for d in $(TOFU_DIRS); do \
		echo "== $$d"; \
		TF_PLUGIN_CACHE_DIR=$(TOFU_PLUGIN_CACHE) $(TOFU) -chdir=$$d init -backend=false -input=false -lockfile=readonly >/dev/null; \
		$(TOFU) -chdir=$$d validate -no-color; \
		$(TOFU) -chdir=$$d test -no-color; \
		$(TFLINT) --chdir=$$d --config=$(CURDIR)/deploy/tofu/.tflint.hcl --no-color; \
	done

.PHONY: lint-alerts
lint-alerts: ## Правила Prometheus: синтаксис и модульные тесты (promtool), сверка с реестром оповещений и плейбуками; конфигурация и маршруты Alertmanager (amtool)
	$(PROMTOOL) check rules $(PROMETHEUS_RULES)/*.rules.yaml
	cd $(PROMETHEUS_RULES) && $(PROMTOOL) test rules *.rules.test.yaml
	python3 scripts/check-alerts.py
	@# Маршруты (R2.6.2): критическое — вызов (в часы реакции) и
	@# мессенджер, предупреждение — задача; страница состояния — по метке
	@# status_page поверх уровня. amtool проверяет дерево маршрутов, а не
	@# расписание: часы реакции — time_intervals конфигурации.
	$(AMTOOL) check-config $(ALERTMANAGER_CONFIG)
	$(AMTOOL) config routes test --config.file=$(ALERTMANAGER_CONFIG) --verify.receivers=alveola-status,oncall-call,oncall-chat \
		alertname=AL-GW-AVAIL severity=critical status_page=outage slo=api-availability
	$(AMTOOL) config routes test --config.file=$(ALERTMANAGER_CONFIG) --verify.receivers=oncall-call,oncall-chat \
		alertname=AL-PG-DISK severity=critical persistentvolumeclaim=alveola-pg-1
	$(AMTOOL) config routes test --config.file=$(ALERTMANAGER_CONFIG) --verify.receivers=tickets \
		alertname=AL-SLO-BUDGET severity=warning slo=api-latency-p95
	$(AMTOOL) config routes test --config.file=$(ALERTMANAGER_CONFIG) --verify.receivers=alveola-status,tickets \
		alertname=AL-GW-LAT severity=warning status_page=degraded incident_severity=sev3

.PHONY: lint-scrape
lint-scrape: ## Метрика правила → задание опроса → разрешение в сетевых политиках (статическая сверка, тесты скрипта)
	@rm -rf $(DIST_DIR)/scrape && mkdir -p $(DIST_DIR)/scrape
	$(HELM) template alveola $(HELM_CHART) -n $(HELM_NAMESPACE) -f $(HELM_CHART)/values-staging.yaml \
		--set image.tag=lint > $(DIST_DIR)/scrape/alveola.yaml
	$(HELM) template kafka-connect deploy/helm/kafka-connect -n telemetry \
		-f deploy/helm/kafka-connect/values-staging.yaml > $(DIST_DIR)/scrape/kafka-connect.yaml
	@# Выделенные сервисы (R2.5.2, R2.5.3): их входящие политики — в чартах.
	@for svc in $(SERVICES); do \
		ns=$$($(call service-ns,$$svc)); \
		$(HELM) dependency build deploy/helm/$$svc >/dev/null && \
		$(HELM) template $$svc deploy/helm/$$svc -n $$ns -f deploy/helm/$$svc/values-staging.yaml \
			--set image.tag=lint > $(DIST_DIR)/scrape/$$svc.yaml || exit 1; \
	done
	python3 scripts/test-check-scrape.py $(HELM_NAMESPACE)=$(DIST_DIR)/scrape/alveola.yaml telemetry=$(DIST_DIR)/scrape/kafka-connect.yaml \
		notifications=$(DIST_DIR)/scrape/notification.yaml telemetry=$(DIST_DIR)/scrape/telemetry-ingestion.yaml \
		telemetry=$(DIST_DIR)/scrape/telemetry-aggregation.yaml monitoring-rules=$(DIST_DIR)/scrape/monitoring.yaml \
		devices=$(DIST_DIR)/scrape/device-runtime.yaml devices=$(DIST_DIR)/scrape/devices.yaml \
		tenant=$(DIST_DIR)/scrape/tenant.yaml identity=$(DIST_DIR)/scrape/identity.yaml \
		platform-admin=$(DIST_DIR)/scrape/admin.yaml scheduler=$(DIST_DIR)/scrape/scheduler.yaml \
		gateway=$(DIST_DIR)/scrape/gateway.yaml
	python3 scripts/check-scrape.py $(HELM_NAMESPACE)=$(DIST_DIR)/scrape/alveola.yaml telemetry=$(DIST_DIR)/scrape/kafka-connect.yaml \
		notifications=$(DIST_DIR)/scrape/notification.yaml telemetry=$(DIST_DIR)/scrape/telemetry-ingestion.yaml \
		telemetry=$(DIST_DIR)/scrape/telemetry-aggregation.yaml monitoring-rules=$(DIST_DIR)/scrape/monitoring.yaml \
		devices=$(DIST_DIR)/scrape/device-runtime.yaml devices=$(DIST_DIR)/scrape/devices.yaml \
		tenant=$(DIST_DIR)/scrape/tenant.yaml identity=$(DIST_DIR)/scrape/identity.yaml \
		platform-admin=$(DIST_DIR)/scrape/admin.yaml scheduler=$(DIST_DIR)/scrape/scheduler.yaml \
		gateway=$(DIST_DIR)/scrape/gateway.yaml

.PHONY: lint-dashboards
lint-dashboards: ## Дашборды Grafana и выражения правил: устройство, синтаксис запросов (promtool), ряды и метки есть в коде или в записях правил
	PROMTOOL=$(PROMTOOL) python3 scripts/check-dashboards.py

# Политики допуска Kyverno (R1.8.1): шаблоны deploy/policy порождаются
# с реестром и личностью подписи проверок, затем kyverno test прогоняет
# deploy/policy/tests (учётная запись конвейера и администратор).
# Подпись образов здесь не проверяется — это make test-admission.
POLICY_TEST_PREFIX := cr.selcloud.ru/alveola

.PHONY: lint-policy
lint-policy: ## Политики допуска Kyverno: порождение из шаблонов и модульные тесты (kyverno test)
	@rm -rf $(DIST_DIR)/policy && mkdir -p $(DIST_DIR)/policy
	POLICY_IMAGE_PREFIX=$(POLICY_TEST_PREFIX) GITHUB_REPOSITORY=example/alveola \
		python3 deploy/policy/render.py > $(DIST_DIR)/policy/policies.yaml
	cp -R deploy/policy/tests $(DIST_DIR)/policy/
	$(KYVERNO) test $(DIST_DIR)/policy --remove-color --require-tests
	@# Rollout (R2.5.7): kyverno test не принимает CRD — kyverno apply с
	@# описанием CRD; от конвейера чарт проходит, чужой образ — отказ, от
	@# администратора политика не применяется.
	@out="$$($(KYVERNO) apply $(DIST_DIR)/policy/policies.yaml --resource deploy/policy/rollouts/resources.yaml \
		--crd-paths deploy/policy/rollouts/crd.yaml --userinfo deploy/policy/tests/ci/user-info.yaml \
		--values-file deploy/policy/tests/values.yaml --remove-color 2>&1)"; \
	echo "$$out" | grep -q 'gateway/Rollout/foreign-rollout failed' && echo "$$out" | grep -q 'pass: 1, fail: 1, warn: 0, error: 0, skip: 0' \
		|| { echo "$$out"; echo "политика alveola-ci-deployer: Rollout конвейера — ожидались pass 1 (chart-rollout), fail 1 (foreign-rollout)" >&2; exit 1; }
	@out="$$($(KYVERNO) apply $(DIST_DIR)/policy/policies.yaml --resource deploy/policy/rollouts/resources.yaml \
		--crd-paths deploy/policy/rollouts/crd.yaml --userinfo deploy/policy/tests/admin/user-info.yaml \
		--values-file deploy/policy/tests/values.yaml --remove-color 2>&1)"; \
	echo "$$out" | grep -q 'pass: 0, fail: 0, warn: 0, error: 0, skip: 2' \
		|| { echo "$$out"; echo "политика alveola-ci-deployer: Rollout администратора — ожидался skip 2" >&2; exit 1; }
	@echo "Rollout: конвейер — chart-rollout pass, foreign-rollout fail; администратор — skip"

# Локализация ПДн (R1.8.4, NFR-COMPL-1; 152-ФЗ, ч. 5 ст. 18): адреса,
# по которым окружения передают данные, — внутри кластера или в доменах в
# РФ. Манифесты отрисовываются так же, как в lint-helm.
.PHONY: lint-localization
lint-localization: ## Адреса в манифестах staging и prod — внутри кластера или в РФ (152-ФЗ, ч. 5 ст. 18), самопроверка скрипта
	python3 scripts/check-localization.py --self-test
	@rm -rf $(DIST_DIR)/localization && mkdir -p $(DIST_DIR)/localization
	$(HELM) template alveola $(HELM_CHART) -n $(HELM_NAMESPACE) -f $(HELM_CHART)/values-staging.yaml \
		--set image.tag=lint > $(DIST_DIR)/localization/helm-staging.yaml
	$(HELM) template alveola $(HELM_CHART) -n $(HELM_NAMESPACE) -f $(HELM_CHART)/values-prod.yaml \
		--set image.tag=lint --set image.digest=sha256:$$(printf '0%.0s' $$(seq 64)) > $(DIST_DIR)/localization/helm-prod.yaml
	kubectl kustomize deploy/staging > $(DIST_DIR)/localization/kustomize-staging.yaml
	kubectl kustomize deploy/prod > $(DIST_DIR)/localization/kustomize-prod.yaml
	python3 scripts/check-localization.py $(DIST_DIR)/localization/*.yaml

# --- Шаг 2. Secrets ----------------------------------------------------

.PHONY: secrets
secrets: ## Шаг 2: gitleaks по всей истории изменений
	gitleaks git --redact --no-banner .

# --- Шаг 3. Unit tests -------------------------------------------------

.PHONY: test
test: ## Шаг 3: модульные тесты с детектором состязаний
	$(GO) test -race ./...

# Fuzz-тесты (testing.F, R0.6.2). Начальный набор каждой цели
# выполняется в make test как обычный тест; здесь — поиск новых входов,
# FUZZTIME на цель. Go запускает одну цель на вызов, поэтому цели
# перечисляются go test -list. Найденный отказ записывается в
# testdata/fuzz/<цель>/ пакета и коммитится как регрессионный вход.
FUZZ_PKGS ?= ./internal/telemetry/ingestion/domain/aqi
FUZZTIME ?= 10s

.PHONY: fuzz
fuzz: ## Шаг 3: fuzz-тесты свойств (монотонность и границы AQI), FUZZTIME на цель
	@set -e; for pkg in $(FUZZ_PKGS); do \
		for target in $$($(GO) test -list '^Fuzz' $$pkg | grep '^Fuzz'); do \
			echo "fuzz $$pkg $$target ($(FUZZTIME))"; \
			$(GO) test -run '^$$' -fuzz "^$$target$$" -fuzztime $(FUZZTIME) $$pkg; \
		done; \
	done

.PHONY: firmware-test
firmware-test: ## Хостовые тесты прошивки: alveola_core (системный cc) и alveola_pki (mbedTLS 3.6.6, R1.1.7)
	$(MAKE) -C firmware/alveola-device/components/alveola_core/test
	$(MAKE) -C firmware/alveola-device/components/alveola_pki/test

# Сборка прошивки (R1.1.7) в образе ESP-IDF 5.5.5 (решение ОВ-10):
# build-dev — платы разработки (без защиты), build-release — партия пилота
# (Secure Boot v2, Flash Encryption, ключ DS; образы подписываются вне
# сборки, R1.0.3). Корень серверов встраивается в образ: SERVER_ROOT —
# корень среды (по умолчанию dev, make dev-pki).
FIRMWARE_DIR := firmware/alveola-device
IDF_IMAGE    := espressif/idf:v5.5.5
SERVER_ROOT  ?= deploy/compose/pki/server-root.crt
# Дополнительные параметры idf.py обеих сборок (R1.2.2): испытания OTA на
# плате — другая версия (-D PROJECT_VER=0.3.1) или secure_version
# (-D SDKCONFIG_DEFAULTS=… с файлом CONFIG_BOOTLOADER_APP_SECURE_VERSION).
FIRMWARE_IDF_ARGS ?=
.PHONY: firmware-build
firmware-build: ## Сборка прошивки в Docker (ESP-IDF 5.5.5): build-dev и build-release; SERVER_ROOT — корень серверов среды
	@test -f $(SERVER_ROOT) || { echo "нет $(SERVER_ROOT): make dev-pki либо SERVER_ROOT=<server-root.crt среды>"; exit 2; }
	cp $(SERVER_ROOT) $(FIRMWARE_DIR)/main/certs/server-root.crt
	docker run --rm -v $(CURDIR)/$(FIRMWARE_DIR):/project -w /project $(IDF_IMAGE) bash -c '\
		idf.py -B build-dev -D IDF_TARGET=esp32s3 $(FIRMWARE_IDF_ARGS) build && \
		idf.py -B build-release -D IDF_TARGET=esp32s3 -D SDKCONFIG=build-release/sdkconfig \
			-D SDKCONFIG_DEFAULTS="sdkconfig.defaults;sdkconfig.defaults.release" $(FIRMWARE_IDF_ARGS) build'

# Подпись образа dev (R1.2.1): ключ подписи стенда — в каталоге вне git,
# открытый ключ — файл firmware.signing_keys_file (.env.example). Образы
# партии пилота подписывает ответственный за выпуск офлайн (R1.0.3,
# раздел 4.5.2), а не эта цель. Подпись — espsecure.py из образа ESP-IDF.
DEV_FIRMWARE      := deploy/compose/firmware
FIRMWARE_SIGN_KEY ?= $(DEV_FIRMWARE)/sb-key-0.pem
FIRMWARE_IMAGE    ?= $(FIRMWARE_DIR)/build-dev/alveola-device.bin
.PHONY: dev-firmware-keys
dev-firmware-keys: ## Ключ подписи прошивки стенда dev (RSA-3072) и файл открытых ключей, если их ещё нет
	@test -f $(DEV_FIRMWARE)/signing-keys.pem || { mkdir -p $(DEV_FIRMWARE) && \
		openssl genrsa -out $(DEV_FIRMWARE)/sb-key-0.pem 3072 && chmod 600 $(DEV_FIRMWARE)/sb-key-0.pem && \
		openssl rsa -in $(DEV_FIRMWARE)/sb-key-0.pem -pubout -out $(DEV_FIRMWARE)/signing-keys.pem; }

.PHONY: firmware-sign
firmware-sign: dev-firmware-keys ## Подписать образ прошивки ключом стенда (Secure Boot v2, espsecure.py) → dist/firmware/app-signed.bin
	mkdir -p dist/firmware
	docker run --rm -v $(CURDIR):/repo -w /repo $(IDF_IMAGE) \
		espsecure.py sign_data --version 2 --keyfile $(FIRMWARE_SIGN_KEY) --output dist/firmware/app-signed.bin $(FIRMWARE_IMAGE)

# --- Шаг 11. Integration ----------------------------------------------

# Предел времени на пакет (R2.6.1): умолчание go test — 10 минут, а пакет
# cmd/alveola с ростом набора идёт 500–600 с при -p 6 (в R2.7 — падение по
# пределу на 603 с). Предел ловит зависший тест, а не медленный пакет.
TEST_INTEGRATION_TIMEOUT ?= 20m

.PHONY: test-integration
test-integration: ## Шаг 11: модульные и интеграционные тесты (testcontainers, нужен Docker)
	$(GO) test -race -tags=integration -timeout $(TEST_INTEGRATION_TIMEOUT) ./...

# --- Шаг 12. Tenant isolation -----------------------------------------

.PHONY: test-emqx-cluster
test-emqx-cluster: ## Тесты брокера deploy/emqx на кластере из трёх узлов (R2.3.1, нужен Docker)
	ALVEOLA_TEST_EMQX_NODES=3 $(GO) test -tags=integration -count=1 -timeout 20m ./deploy/emqx/...

.PHONY: test-isolation
test-isolation: ## Шаг 12: обязательный набор изоляции тенантов (testcontainers, нужен Docker)
	$(GO) test -race -tags=isolation ./test/isolation/...

.PHONY: mutate-isolation
mutate-isolation: ## Шаг 12: мутации четырёх точек (RLS, SQL-предикат, Gateway, движок авторизации) и слоя площадок обязаны ронять набор изоляции
	GO=$(GO) bash scripts/mutate-isolation.sh

# --- E2E (R0.10.2) ------------------------------------------------------
#
# Сквозной набор против развёрнутого стенда (10-test-strategy.md, раздел
# 2): устройство → показание → тревога → письмо. Стенд набор не поднимает.
# Адреса — переменные E2E_*; по умолчанию — локальное окружение:
# make up и приложение на :8000 (make run с
# ALVEOLA_HTTP__PUBLIC_BASE_URL=http://localhost:8000 и
# ALVEOLA_OIDC__REDIRECT_URL=http://localhost:8000/api/v1/auth/callback).
# Служебные подкоманды — собранный bin/alveola с переменными .env; для
# staging — kubectl exec (R0.10.2, раздел 3). Устройство теста получает
# сертификат первичным выпуском на точке входа устройств по заводскому,
# выпущенному заводским центром стенда (E2E_PKI_DIR, R1.1.4).

.PHONY: test-e2e
test-e2e: bin ## E2E: устройство → показание → тревога → письмо против стенда из E2E_* (по умолчанию — make up + make run)
	set -a; if [ -f .env ]; then . ./.env; fi; set +a; \
	export E2E_BASE_URL="$${E2E_BASE_URL:-http://localhost:8000}"; \
	export E2E_KEYCLOAK_URL="$${E2E_KEYCLOAK_URL:-http://localhost:$${DEV_KC_PORT:-8180}}"; \
	export E2E_MAILPIT_URL="$${E2E_MAILPIT_URL:-http://localhost:$${DEV_MAILPIT_UI_PORT:-8025}}"; \
	export E2E_MQTT_URL="$${E2E_MQTT_URL:-mqtts://localhost:$${DEV_MQTT_TLS_PORT:-8883}}"; \
	export E2E_DEVICE_URL="$${E2E_DEVICE_URL:-https://localhost:8443}"; \
	export E2E_PKI_DIR="$${E2E_PKI_DIR:-$(CURDIR)/$(DEV_PKI)}"; \
	export E2E_CLI="$${E2E_CLI:-$(CURDIR)/$(BIN_DIR)/alveola}"; \
	$(GO) test -count=1 -tags=e2e -v ./test/e2e/...

# --- Нагрузочное испытание (R0.10.3) -------------------------------------
#
# Профиль соответствия NFR-PERF-4 (10-test-strategy.md, раздел 6) против
# развёрнутого стенда: make load-seed готовит организации, устройства и
# сессии (dist/load/seed.json), make load-test запускает MQTT-нагрузку
# устройств (тест TestMQTTLoad, отчёт dist/load/report.md) и через минуту
# прогрева — нагрузку интерфейса k6 (dist/load/k6-summary.json). Адреса —
# переменные LOAD_*; по умолчанию — локальное окружение (make up и
# приложение на :8000, служебный слушатель :9090). k6 — в контейнере
# закреплённой версии.
LOAD_DIR  := dist/load
K6_IMAGE  := grafana/k6:1.8.0
K6        ?= docker run --rm -i --add-host=host.docker.internal:host-gateway \
	-v $(CURDIR)/test/load/k6:/scripts:ro -v $(CURDIR)/$(LOAD_DIR):/work $(K6_IMAGE)
LOAD_ENV   = set -a; if [ -f .env ]; then . ./.env; fi; set +a; \
	export LOAD_BASE_URL="$${LOAD_BASE_URL:-http://localhost:8000}"; \
	export LOAD_KEYCLOAK_URL="$${LOAD_KEYCLOAK_URL:-http://localhost:$${DEV_KC_PORT:-8180}}"; \
	export LOAD_MAILPIT_URL="$${LOAD_MAILPIT_URL:-http://localhost:$${DEV_MAILPIT_UI_PORT:-8025}}"; \
	export LOAD_MQTT_URL="$${LOAD_MQTT_URL:-mqtts://localhost:$${DEV_MQTT_TLS_PORT:-8883}}"; \
	export LOAD_SERVER_ROOT="$${LOAD_SERVER_ROOT:-$(CURDIR)/$(DEV_PKI)/server-root.crt}"; \
	export LOAD_METRICS_URL="$${LOAD_METRICS_URL:-http://localhost:9090/metrics}"

.PHONY: load-seed
load-seed: ## Нагрузка: подготовка стенда — организации, 500 устройств с правилами, сессии (dist/load/seed.json)
	$(LOAD_ENV); $(GO) test -count=1 -tags=load -run '^TestSeed$$' -timeout 30m -v ./test/load/

.PHONY: load-mqtt
load-mqtt: ## Нагрузка: MQTT-профиль NFR-PERF-4 и отчёт по NFR-PERF-1/NFR-PERF-3 (dist/load/report.md)
	$(LOAD_ENV); $(GO) test -count=1 -tags=load -run '^TestMQTTLoad$$' -timeout 30m -v ./test/load/

.PHONY: load-api
load-api: ## Нагрузка: интерфейс по профилю раздела 6 (k6 в контейнере, dist/load/k6-summary.json)
	$(K6) run -q -e SEED=/work/seed.json -e BASE="$${LOAD_K6_BASE_URL:-http://host.docker.internal:8000}" \
		-e DURATION="$${LOAD_K6_DURATION:-4m}" --summary-export=/work/k6-summary.json /scripts/api.js

.PHONY: load-test
load-test: ## Нагрузка: MQTT-профиль и интерфейс одновременно (k6 — после минуты прогрева)
	@$(MAKE) load-mqtt & mqtt=$$!; sleep 60; $(MAKE) load-api; api=$$?; wait $$mqtt; m=$$?; \
		echo "load-mqtt: $$m, load-api: $$api"; exit $$(( m != 0 || api != 0 ))

# --- Учебное восстановление (R0.10.4) -------------------------------------
#
# 16-roadmap-backlog.md, раздел 4.2: «восстановление из резервной копии
# проверено учебным восстановлением». Против staging (KUBECONFIG —
# административный kubeconfig staging, как у install.sh; адреса — E2E_*,
# как у make test-e2e в staging): синтетическая организация → копия обоих
# хранилищ → изменения после копии → уничтожение PostgreSQL и ClickHouse →
# восстановление на момент копии → проверка (вход паролем, расшифровка
# адреса участника, показания до копии на месте, изменений после копии
# нет, приём работает) → состояние копий и RPO. В prod уничтожение
# отказывает (restore.sh, BACKUP_ENV).
RESTORE := deploy/staging/restore.sh

.PHONY: restore-drill
restore-drill: ## Учебное восстановление staging: копия → уничтожение → восстановление на момент копии → повтор журнала уничтожений ключей → проверка данных и RPO (KUBECONFIG, E2E_*, RESTORE_OPERATOR)
	$(GO) test -count=1 -tags=e2e,restore -run '^TestRestoreDrill_Seed$$' -v ./test/e2e/
	$(RESTORE) backup
	$(GO) test -count=1 -tags=e2e,restore -run '^TestRestoreDrill_Marker$$' -v ./test/e2e/
	DRILL_CONFIRM=data $(RESTORE) destroy
	RESTORE_TARGET=backup $(RESTORE) restore
	$(GO) test -count=1 -tags=e2e,restore -run '^TestRestoreDrill_Verify$$' -v ./test/e2e/
	$(RESTORE) status

# Учебное восстановление на момент времени (R1.8.2, RPO ≤ 1 ч): правило
# до момента, момент, правило после, архив журнала закрывается после
# каждого; затем уничтожение и восстановление PostgreSQL на момент
# (ClickHouse — суточной копией) — правило «до» на месте, «после» нет.
# Момент берётся из файла состояния учения (E2E_RESTORE_STATE).
RESTORE_STATE ?= $(or $(E2E_RESTORE_STATE),$(DIST_DIR)/restore/state.json)

.PHONY: pitr-drill
pitr-drill: ## Учебное восстановление staging на момент времени: копия → правило до момента → архив журнала → правило после → уничтожение → восстановление на момент → проверка (KUBECONFIG, E2E_*, RESTORE_OPERATOR)
	$(GO) test -count=1 -tags=e2e,restore -run '^TestRestoreDrill_Seed$$' -v ./test/e2e/
	$(RESTORE) backup
	$(GO) test -count=1 -tags=e2e,restore -run '^TestPITRDrill_Before$$' -v ./test/e2e/
	$(RESTORE) archive-now
	$(GO) test -count=1 -tags=e2e,restore -run '^TestPITRDrill_After$$' -v ./test/e2e/
	$(RESTORE) archive-now
	DRILL_CONFIRM=data $(RESTORE) destroy
	RESTORE_TARGET=time RESTORE_TIME="$$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["pitrTarget"])' $(RESTORE_STATE))" \
		$(RESTORE) restore
	$(GO) test -count=1 -tags=e2e,restore -run '^TestPITRDrill_Verify$$' -v ./test/e2e/
	$(RESTORE) status

# Проверка защиты на уровне строк развёрнутой базы (R1.8.2; сверка R0.10.6,
# G6-29): запросы шага 5 набора изоляции к каталогу по DSN — после
# восстановления, до запуска приложения (restore.sh вызывает её сам).
# DSN — только из окружения: пароль не попадает в командную строку make
# и журнал.
.PHONY: verify-isolation
verify-isolation: ## Шаг 5 набора изоляции по каталогу развёрнутой базы: RLS, FORCE, политики alveola_app, BYPASSRLS (ISOLATION_VERIFY_DSN)
	@test -n "$$ISOLATION_VERIFY_DSN" || { echo "ISOLATION_VERIFY_DSN: DSN проверяемой базы (postgres://…/alveola?sslmode=require)" >&2; exit 2; }
	$(GO) test -count=1 -tags=isolation -run '^TestVerify_' -v ./test/isolation/

# --- Шаг 4. Contract tests ---------------------------------------------

.PHONY: contracts-check
contracts-check: gen-check proto-breaking ## Шаг 4: совместимость контрактов и сверка сгенерированного кода

.PHONY: test-contract
test-contract: ## Шаг 4: Schemathesis против реализации Gateway (test/contract, нужен Docker)
	$(GO) test -race -count=1 -tags=contract ./test/contract/...

.PHONY: proto-breaking
proto-breaking: ## buf breaking против $(BASE_REF)
	$(GO) tool buf breaking $(PROTO_DIR) --against '.git#ref=$(BASE_REF),subdir=$(PROTO_DIR)'

# --- Шаг 5. Schema check -----------------------------------------------

.PHONY: schema-check
schema-check: ## Шаг 5: Avro-схемы gen/avro — правила 06 (раздел 6.1) и FULL_TRANSITIVE против всех версий из истории git в Apicurio (testcontainers; нужны Docker и полная история)
	$(GO) test -count=1 -tags=schema ./test/schema/...

# --- Шаг 6. Migration lint ---------------------------------------------

.PHONY: migrations-lint
migrations-lint: ## Шаг 6: squawk по миграциям; применённые миграции не изменены
	SQUAWK="$(SQUAWK)" MIGRATIONS_BASE="$(BASE_REF)" bash scripts/lint-migrations.sh

# --- Шаг 7. Dependency scan --------------------------------------------

.PHONY: vuln
vuln: ## Шаг 7: govulncheck и osv-scanner (порог CVSS 7.0)
	python3 scripts/test-govuln-gate.py
	python3 scripts/govuln-gate.py ./...
	@mkdir -p $(DIST_DIR)
	osv-scanner scan source --format json --output-file $(DIST_DIR)/osv.json --recursive . || true
	python3 scripts/osv-gate.py $(DIST_DIR)/osv.json

# --- Шаг 8. Build ------------------------------------------------------

.PHONY: build
build: ## Шаг 8: собрать образ $(IMAGE):$(IMAGE_TAG)
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):$(IMAGE_TAG) .

# Образ воркера моста MQTT → Kafka (R2.2.5). Тег — из значений чарта: чарт и
# реестр называют один образ, а не два номера, разъезжающихся при обновлении.
CONNECT_IMAGE ?= $(patsubst %/alveola,%/kafka-connect,$(IMAGE))
CONNECT_TAG   := $(shell awk '/^  tag:/ {print $$2; exit}' deploy/helm/kafka-connect/values.yaml)

.PHONY: build-connect
build-connect: ## Шаг 8: собрать образ воркера Kafka Connect
	docker build -t $(CONNECT_IMAGE):$(CONNECT_TAG) deploy/kafka-connect

.PHONY: push-connect
push-connect: ## Опубликовать образ воркера Kafka Connect (вход — docker login заранее)
	docker push $(CONNECT_IMAGE):$(CONNECT_TAG)

# Выделенные сервисы (R2.5.1): образ из Dockerfile.service, версия — своя у
# каждого сервиса (appVersion чарта deploy/helm/$(SERVICE)), тег в реестре —
# SHA коммита, как у монолита (R0.0.3).
SERVICE         ?= notification
SERVICE_IMAGE   ?= $(patsubst alveola,$(SERVICE),$(patsubst %/alveola,%/$(SERVICE),$(IMAGE)))
SERVICE_VERSION := $(shell awk '/^appVersion:/ {gsub(/"/, "", $$2); print $$2}' deploy/helm/$(SERVICE)/Chart.yaml)

.PHONY: build-service
build-service: ## Шаг 8: собрать образ сервиса $(SERVICE)
	docker build -f Dockerfile.service --build-arg SERVICE=$(SERVICE) \
		--build-arg VERSION=$(SERVICE_VERSION)+$(IMAGE_TAG) -t $(SERVICE_IMAGE):$(IMAGE_TAG) .

.PHONY: push-service
push-service: ## Опубликовать образ сервиса $(SERVICE) (вход — docker login заранее)
	docker push $(SERVICE_IMAGE):$(IMAGE_TAG)

.PHONY: sbom
sbom: ## Шаг 8: перечень состава образа (CycloneDX) в dist/
	@mkdir -p $(DIST_DIR)
	syft scan docker:$(IMAGE):$(IMAGE_TAG) -o cyclonedx-json=$(DIST_DIR)/sbom.cdx.json

.PHONY: push
push: ## Опубликовать образ в реестр (вход — docker login заранее)
	docker push $(IMAGE):$(IMAGE_TAG)

# --- Шаг 9. Sign (R1.8.1) ----------------------------------------------
#
# Подпись опубликованного образа по дайджесту и подписанный перечень
# состава (in-toto, предикат CycloneDX из make sbom) — cosign keyless: в
# задании GitHub Actions с permissions: id-token: write cosign берёт
# OIDC-токен задания, Fulcio выдаёт на него сертификат на десять минут,
# запись попадает в журнал прозрачности Rekor. Долгоживущего ключа
# подписи нет (M-65). Проверку при запуске выполняет политика допуска
# кластера (deploy/policy); verify-image — та же проверка до выката.
# COSIGN_FLAGS — режим ключа учебного кластера (make test-admission).
#
# Формат подписи — прежний (тег sha256-<дайджест>.sig и .att рядом с
# образом), а не пакет Sigstore версии 0.3 в ссылке OCI 1.1, который
# cosign 3 пишет по умолчанию: Kyverno 1.19 подпись в новом формате не
# находит («no signatures found»), а реестру не нужен API ссылок OCI 1.1.
# Флаг формата cosign помечает устаревшим — переход вместе с поддержкой
# в Kyverno (R1.8.1, раздел «Решения реализации»).
SBOM            ?= $(DIST_DIR)/sbom.cdx.json
COSIGN_FORMAT   := --new-bundle-format=false --use-signing-config=false
COSIGN_FLAGS    ?=
COSIGN_IDENTITY ?= https://github.com/$(GITHUB_REPOSITORY)/.github/workflows/ci.yml@refs/heads/main
COSIGN_ISSUER   ?= https://token.actions.githubusercontent.com
IMAGE_REF        = $(IMAGE)@$(IMAGE_DIGEST)

.PHONY: image-ref-check
image-ref-check:
	@[[ "$(IMAGE_DIGEST)" =~ ^sha256:[0-9a-f]{64}$$ ]] || { echo "IMAGE_DIGEST: ожидается sha256:<64 знака>, а не '$(IMAGE_DIGEST)'"; exit 2; }

.PHONY: sign
sign: image-ref-check ## Шаг 9: подпись образа $(IMAGE)@$(IMAGE_DIGEST) (cosign keyless в CI)
	$(COSIGN) sign --yes $(COSIGN_FORMAT) $(COSIGN_FLAGS) $(IMAGE_REF)

.PHONY: attest-sbom
attest-sbom: image-ref-check ## Шаг 9: подписанный перечень состава CycloneDX ($(SBOM)) к образу $(IMAGE)@$(IMAGE_DIGEST)
	$(COSIGN) attest --yes $(COSIGN_FORMAT) $(COSIGN_FLAGS) --type cyclonedx --predicate $(SBOM) $(IMAGE_REF)

.PHONY: verify-image
verify-image: image-ref-check ## Шаг 9: подпись и перечень состава образа — от рабочего процесса ci.yml ветки main (GITHUB_REPOSITORY)
	@test -n "$(GITHUB_REPOSITORY)" || { echo "GITHUB_REPOSITORY (<владелец>/<репозиторий>) обязателен"; exit 2; }
	$(COSIGN) verify --certificate-identity '$(COSIGN_IDENTITY)' --certificate-oidc-issuer '$(COSIGN_ISSUER)' $(IMAGE_REF) > /dev/null
	$(COSIGN) verify-attestation --type cyclonedx --certificate-identity '$(COSIGN_IDENTITY)' \
		--certificate-oidc-issuer '$(COSIGN_ISSUER)' $(IMAGE_REF) > /dev/null
	@echo "подпись и перечень состава $(IMAGE_REF): рабочий процесс $(COSIGN_IDENTITY)"

# Учебный кластер политики допуска (TC-NFR-SEC8-01): k3d с Kyverno и
# политиками deploy/policy, подпись ключом cosign, федерация OIDC с
# издателем-заглушкой (scripts/test-admission.sh). Нужны Docker и сеть.
# Стек наблюдаемости (R2.6.1): учебный кластер k3d — тот же
# deploy/observability/install.sh, источник запросов
# test/observability/emitter; корреляция exemplar → трасса → журнал, tail
# sampling, вырезание ПДн, источники данных Grafana, сетевые политики.
.PHONY: test-observability
test-observability: ## Стек наблюдаемости на учебном кластере k3d: exemplar → трасса в Tempo → журнал в Loki, tail sampling, ПДн, Grafana
	bash scripts/test-observability.sh

.PHONY: test-admission
test-admission: ## Шаг 9: учебный кластер — неподписанный образ не запускается, конвейер запускает только образы и Secret чарта (k3d, Kyverno)
	KYVERNO_CHART_VERSION=$(KYVERNO_CHART_VERSION) COSIGN=$(COSIGN) bash scripts/test-admission.sh

# --- Выкат (R0.3.9) -----------------------------------------------------

# Выпуски Helm — в ConfigMap, а не в Secret (хранилище Helm по умолчанию):
# учётной записи конвейера ci-deployer чтение Secret запрещено (R0.0.4,
# шаг 7), а выпуск этого чарта секретов не содержит — чарт только
# ссылается на Secret, которые создаёт install.sh. helm, вызванный
# вручную, должен получить ту же переменную, иначе выпуска «не видит».
export HELM_DRIVER ?= configmap

.PHONY: deploy-staging
deploy-staging: ## Выкат в staging через ArgoCD: тег образа $(IMAGE):$(IMAGE_TAG) приложению alveola и ожидание синхронизации (KUBECONFIG — кластер staging)
	@# С R2.1.1 выпуском staging владеет ArgoCD (deploy/argocd): миграции —
	@# хук PreSync, отказ хука оставляет прежнюю версию.
	IMAGE=$(IMAGE) IMAGE_TAG=$(IMAGE_TAG) scripts/argocd-deploy.sh

.PHONY: deploy-service
deploy-service: ## Выкат сервиса $(SERVICE) в staging через его приложение ArgoCD (KUBECONFIG — кластер staging)
	IMAGE=$(SERVICE_IMAGE) IMAGE_TAG=$(IMAGE_TAG) ARGOCD_APP=$(SERVICE) scripts/argocd-deploy.sh

# Монолит в prod: Rollout blueGreen Argo Rollouts (R2.5.7; до R2.5.7 —
# слоты scripts/blue-green.sh, R0.10.5) с values-prod.yaml. Образ — тот,
# что прошёл staging: тег — SHA коммита, дайджест — из реестра (задание
# deploy-prod, .github/workflows/deploy-prod.yml). KUBECONFIG — кластер
# prod. Прежняя версия выключается сама через 15 минут
# (scaleDownDelaySeconds).
IMAGE_DIGEST ?=
PROD_ROLLOUT := IMAGE=$(IMAGE) IMAGE_TAG=$(IMAGE_TAG) IMAGE_DIGEST=$(IMAGE_DIGEST) HELM=$(HELM) scripts/prod-rollout.sh

.PHONY: deploy-prod
deploy-prod: ## Выкат в prod: миграции, новая версия рядом с прежней, проверка и анализ, переключение контроллером (IMAGE, IMAGE_TAG, IMAGE_DIGEST)
	$(PROD_ROLLOUT) deploy

.PHONY: prod-status prod-rollback prod-abort
prod-status: ## prod: фаза Rollout, версии и образы
	$(PROD_ROLLOUT) status

prod-rollback: ## prod: прежний выпуск (в окне удержания — переключение за секунды, без анализа)
	$(PROD_ROLLOUT) rollback

prod-abort: ## prod: прервать идущий выкат, трафик — на прежней версии
	$(PROD_ROLLOUT) abort

# --- Шаг 10. Security scan ---------------------------------------------

.PHONY: sec
sec: sec-code sec-image sec-config ## Шаг 10: gosec, Trivy по образу и по описаниям инфраструктуры

.PHONY: sec-code
sec-code: ## gosec по коду (порождённый код исключён)
	gosec -quiet -exclude-generated ./...

.PHONY: sec-image
sec-image: ## Trivy по образу: уязвимости HIGH и CRITICAL с исправлением блокируют
	$(TRIVY) image --exit-code 1 --severity HIGH,CRITICAL --ignore-unfixed $(IMAGE):$(IMAGE_TAG)

.PHONY: sec-config
sec-config: ## Trivy по описаниям инфраструктуры (Dockerfile, чарт, deploy/staging)
	@# Тег образа обязателен шаблоном чарта: без него Trivy пропустил бы чарт.
	$(TRIVY) config --exit-code 1 --severity HIGH,CRITICAL --skip-dirs docs --helm-set image.tag=trivy-scan .

# --- Шаг 13. Clients (R0.9.1) -------------------------------------------
#
# Монорепозиторий pnpm + Turborepo: apps/web, packages/api-client,
# packages/domain (13a-technology-stack.md, раздел 9.1). Цели вызывают
# скрипты корневого package.json; turbo запускает задачу в каждом пакете
# с учётом зависимостей между ними.

.PHONY: web-install
web-install: ## Установить зависимости клиента строго по pnpm-lock.yaml
	$(PNPM) install --frozen-lockfile

.PHONY: web-lint
web-lint: web-install ## eslint по клиенту и tsc --noEmit в каждом пакете
	$(PNPM) run lint
	$(PNPM) run typecheck

.PHONY: web-test
web-test: web-install ## Тесты клиента (vitest)
	$(PNPM) run test

.PHONY: web-build
web-build: web-install ## Сборка веб-клиента → apps/web/dist
	$(PNPM) run build

.PHONY: web-dev
web-dev: web-install ## Dev-сервер веб-клиента на :5173, /api проксируется на :8000 (make run)
	$(PNPM) run dev

# Мобильное приложение (R2.7.2): apps/mobile на Expo; jest и tsc идут в
# web-test и web-lint (turbo). mobile-export — пакет JavaScript для Android
# (Metro и Hermes): ловит то, чего не видят tsc и jest (разрешение модулей
# под react-native, байт-код Hermes), Android SDK не нужен — поэтому
# входит в clients. mobile-android — APK локально: нативный проект
# порождает expo prebuild, собирает Gradle (нужны ANDROID_HOME и JAVA_HOME
# с JDK 17); облачная сборка EAS не используется. EXPO_NO_TELEMETRY —
# сборка не отправляет сведения в Expo. С R2.7.4 release подписывается
# только ключом из ALVEOLA_SIGNING_* (plugins/withReleaseSigning.js):
# без него assembleRelease останавливается, отладочная подпись выпуска
# невозможна. mobile-release — подписанные APK и AAB для магазинов
# (apps/mobile/scripts/release.sh; задание .github/workflows/mobile-release.yml).
MOBILE_GRADLE_TASK ?= assembleRelease

.PHONY: mobile-export
mobile-export: web-install ## Пакет JS приложения для Android → apps/mobile/dist (expo export)
	EXPO_NO_TELEMETRY=1 $(PNPM) --filter @alveola/mobile run export

.PHONY: mobile-android
mobile-android: web-install ## APK приложения: expo prebuild и gradlew $(MOBILE_GRADLE_TASK) (ANDROID_HOME, JAVA_HOME 17)
	EXPO_NO_TELEMETRY=1 $(PNPM) --filter @alveola/mobile run prebuild
	cd apps/mobile/android && ./gradlew --no-daemon $(MOBILE_GRADLE_TASK)

.PHONY: mobile-release
mobile-release: web-install ## Подписанные APK (ключ подписи приложения) и AAB (ключ загрузки) → apps/mobile/release (ALVEOLA_APP_*, ALVEOLA_UPLOAD_*)
	PNPM="$(PNPM)" apps/mobile/scripts/release.sh build

.PHONY: clients
clients: gen-ts web-lint web-test web-build mobile-export ## Шаг 13: типы клиента из спецификации, проверка типов, тесты, сборка веб-клиента и пакета приложения

# --- Журнал изменений и сообщения коммитов (R0.1.7) ----------------------

.PHONY: changelog
changelog: ## Перепорождить CHANGELOG.md из conventional commits (git-cliff)
	$(GIT_CLIFF) --config cliff.toml --output CHANGELOG.md

.PHONY: commits-check
commits-check: ## Сообщения коммитов $(BASE_REF)..HEAD (и PR_TITLE) в формате conventional commits
	bash scripts/check-commits.sh $(BASE_REF)

# --- Всё сразу ---------------------------------------------------------

.PHONY: ci
ci: lint secrets test fuzz contracts-check test-contract schema-check migrations-lint vuln build sbom sec test-integration test-isolation mutate-isolation clients ## Локальный прогон шагов CI в порядке конвейера

.PHONY: clean
clean: ## Удалить собранные файлы и отчёты
	rm -rf $(BIN_DIR) $(DIST_DIR) apps/web/dist
