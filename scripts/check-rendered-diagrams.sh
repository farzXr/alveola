#!/usr/bin/env bash
#
# Поиск следов ошибок в отрендеренных диаграммах (шаг 1 конвейера,
# 11-cicd-and-environments.md, раздел 2).
#
# Режим -checkonly у PlantUML снисходителен: при части ошибок он
# завершается успешно, а сообщение об ошибке попадает внутрь картинки.
# Поэтому после полного рендеринга (scripts/render-diagrams.sh) SVG
# просматриваются на характерные строки: ссылка на строку исходника,
# с которой PlantUML начинает картинку-ошибку, неразрешённый !include и
# отсутствие Graphviz.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIAGRAMS="$ROOT/docs/diagrams"

PATTERN='\[From [^]]* \(line [0-9]+\) \]|Syntax Error|cannot include|Cannot find Graphviz|Dot executable'

count="$(find "$DIAGRAMS" -name '*.svg' | wc -l | tr -d ' ')"
if [[ "$count" -eq 0 ]]; then
    echo "нет отрендеренных диаграмм: сначала scripts/render-diagrams.sh" >&2
    exit 1
fi

bad="$(find "$DIAGRAMS" -name '*.svg' -print0 | xargs -0 grep -lE "$PATTERN" || true)"
if [[ -n "$bad" ]]; then
    echo "в отрендеренных диаграммах есть следы ошибок:" >&2
    echo "$bad" >&2
    exit 1
fi
echo "следов ошибок в $count диаграммах нет"
