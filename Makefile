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

# Версия сборки: тег или сокращённый хеш коммита; вне git — dev.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: help
help: ## Показать список целей
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  %-20s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

.PHONY: bin
bin: ## Собрать исполняемый файл bin/alveola (статически, без CGO)
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/alveola ./cmd/alveola

.PHONY: vet
vet: ## go vet по всему модулю
	$(GO) vet ./...

.PHONY: clean
clean: ## Удалить собранные файлы
	rm -rf $(BIN_DIR)
