#!/usr/bin/env bash
# Проверка синтаксиса и рендеринг всех диаграмм PlantUML проекта.
#
#   scripts/render-diagrams.sh --check   проверить синтаксис, ничего не писать
#   scripts/render-diagrams.sh           отрендерить SVG рядом с исходниками
#
# PlantUML берётся из PATH; если его нет, используется jar из PLANTUML_JAR.
# Код возврата, отличный от нуля, означает, что хотя бы одна диаграмма не
# разобралась — этой проверкой закрывается шаг «diagrams» в CI.
#
# Совместимость с bash 3.2 обязательна: в macOS системный bash — 3.2, и
# `mapfile`, применявшийся в прежней редакции, там отсутствует. Скрипт,
# не запускающийся на машине разработчика, проверкой не является.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIAGRAMS="$ROOT/docs/diagrams"

if command -v plantuml >/dev/null 2>&1; then
  PLANTUML="plantuml"
  PLANTUML_ARGS=""
elif [[ -n "${PLANTUML_JAR:-}" && -f "$PLANTUML_JAR" ]]; then
  PLANTUML="java"
  PLANTUML_ARGS="-Djava.awt.headless=true -jar $PLANTUML_JAR"
else
  echo "не найден plantuml: установите его или задайте PLANTUML_JAR=/путь/plantuml.jar" >&2
  exit 127
fi

# Перечень файлов собирается во временный файл, а не в массив: имена
# путей не содержат пробелов, но полагаться на это в скрипте проверки
# неправильно, а переносимого способа собрать массив из find в bash 3.2
# нет. Файл-список передаётся PlantUML через @-синтаксис.
LIST="$(mktemp)"
trap 'rm -f "$LIST"' EXIT

find "$DIAGRAMS" -name '*.puml' | sort > "$LIST"

COUNT="$(wc -l < "$LIST" | tr -d ' ')"
if [[ "$COUNT" -eq 0 ]]; then
  echo "диаграммы не найдены в $DIAGRAMS" >&2
  exit 1
fi

# -failfast2 проверяет все файлы и завершается с ошибкой, если хотя бы
# один не разобрался; -failfast остановился бы на первом, и остальные
# ошибки пришлось бы искать по одной.
if [[ "${1:-}" == "--check" ]]; then
  echo "проверка синтаксиса: $COUNT диаграмм"
  # shellcheck disable=SC2086
  xargs -n 200 "$PLANTUML" $PLANTUML_ARGS -checkonly -failfast2 < "$LIST" 2>&1 \
    || { echo "синтаксис: есть ошибки (см. вывод выше)" >&2; exit 1; }
  echo "синтаксис в порядке"
else
  echo "рендеринг: $COUNT диаграмм → SVG"
  # shellcheck disable=SC2086
  xargs -n 200 "$PLANTUML" $PLANTUML_ARGS -tsvg -failfast2 < "$LIST" 2>&1 \
    || { echo "рендеринг: есть ошибки (см. вывод выше)" >&2; exit 1; }
  echo "готово"
fi
