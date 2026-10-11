#!/usr/bin/env bash
#
# Шаг 6 конвейера: проверка миграций PostgreSQL (11-cicd-and-environments.md,
# раздел 3.1; решение ОВ-4 — squawk).
#
# Две проверки:
#
# 1. squawk по разделу «-- +goose Up» каждой миграции: удаление колонок и
#    таблиц, NOT NULL без значения по умолчанию, блокирующее создание
#    индекса, смена типа и прочие операции, несовместимые со схемой
#    «расширение — сжатие». Раздел «-- +goose Down» не проверяется: откат
#    по определению удаляет то, что создал подъём, и squawk отмечал бы
#    каждый DROP TABLE в нём. Номера строк в отчёте совпадают с исходным
#    файлом: раздел Up идёт первым, и всё после маркера Down заменяется
#    пустыми строками.
#
# 2. Применённая миграция не редактируется (00-conventions.md, раздел
#    10.2): если задана переменная MIGRATIONS_BASE (ветка или коммит, с
#    которым сравнивается изменение, в CI — origin/main), изменение или
#    удаление уже существующего в ней файла миграции — ошибка.
#
# Нужная операция, которую squawk считает опасной, помечается в миграции
# комментарием «-- squawk-ignore <правило>» с обоснованием и требует
# одобрения ревьюером (01-decisions.md, ОВ-4).
#
# Переменные:
#   SQUAWK           команда запуска squawk (по умолчанию squawk из PATH)
#   MIGRATIONS_BASE  ревизия для проверки 2 (по умолчанию проверка 2 не
#                    выполняется)

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIR="migrations/postgres"
SQUAWK="${SQUAWK:-squawk}"

cd "$ROOT"

fail=0

if [[ -n "${MIGRATIONS_BASE:-}" ]]; then
    # --diff-filter=MDR: изменённые, удалённые и переименованные файлы.
    # Добавленные (A) допустимы — это и есть новая миграция. Миграции — SQL-
    # файлы и реестр Go-миграций river.go; код запуска и тесты каталога
    # (migrations.go, *_test.go) миграциями не являются и меняются как
    # обычный код (R0.8.1).
    changed="$(git diff --name-only --diff-filter=MDR "$MIGRATIONS_BASE"...HEAD -- \
        "$DIR/*.sql" "$DIR/river.go" "migrations/clickhouse/*.sql" || true)"
    # Реестр Go-миграций river (00-conventions.md, раздел 10.2): новая
    # Go-миграция — новая строка riverMigration(...) в этом файле, то есть
    # только добавленные строки. Удалённая или изменённая строка реестра —
    # правка применённой миграции, как и правка SQL-файла (R0.4.4).
    registry="$DIR/river.go"
    if grep -qx "$registry" <<<"$changed" \
        && [[ "$(git diff --numstat "$MIGRATIONS_BASE"...HEAD -- "$registry" | cut -f2)" == "0" ]]; then
        changed="$(grep -vx "$registry" <<<"$changed" || true)"
    fi
    if [[ -n "$changed" ]]; then
        echo "изменены уже существующие миграции (нужна новая миграция, а не правка применённой):" >&2
        echo "$changed" >&2
        fail=1
    else
        echo "существующие миграции не изменены относительно $MIGRATIONS_BASE"
    fi
fi

shopt -s nullglob
files=("$DIR"/*.sql)
shopt -u nullglob

if [[ ${#files[@]} -eq 0 ]]; then
    echo "миграций PostgreSQL нет ($DIR): squawk не запускается"
    exit "$fail"
fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# Копии с теми же именами: squawk показывает имя файла в отчёте.
# .squawk.toml из корня копируется рядом: squawk ищет его в текущем
# каталоге.
for f in "${files[@]}"; do
    awk '/^--[[:space:]]*\+goose[[:space:]]+Down/ { down = 1 } { print (down ? "" : $0) }' \
        "$f" > "$tmp/$(basename "$f")"
done
cp .squawk.toml "$tmp/"

if ! (cd "$tmp" && $SQUAWK ./*.sql); then
    fail=1
fi

exit "$fail"
