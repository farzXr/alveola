#!/usr/bin/env bash
#
# Порождает блоки depguard для .golangci.yml из фактической раскладки
# каталогов internal/ и сверяет результат с тем, что записано в файле.
#
# Зачем скрипт. Правило границ модулей выражается в depguard одним блоком
# на модуль, и блоки почти одинаковы: различаются только имя модуля и
# перечень каталогов, которым запрещён доступ к его внутренностям. При
# двенадцати ограниченных контекстах это двенадцать блоков, которые
# расходятся с раскладкой при первом же новом модуле — причём молча:
# отсутствие блока не ошибка, а отсутствие проверки.
#
# Режимы:
#   gen-depguard.sh            вывести порождённые блоки в stdout
#   gen-depguard.sh --check    сверить с .golangci.yml, код возврата 1
#                              при расхождении (режим для CI)
#   gen-depguard.sh --write    подставить блоки в .golangci.yml между
#                              маркерами BEGIN/END GENERATED
#
# Маркеры в .golangci.yml:
#   # --- BEGIN GENERATED depguard modules (scripts/gen-depguard.sh) ---
#   # --- END GENERATED depguard modules ---

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CONFIG="$ROOT/.golangci.yml"
BEGIN_MARK='# --- BEGIN GENERATED depguard modules (scripts/gen-depguard.sh) ---'
END_MARK='# --- END GENERATED depguard modules ---'

MODE="${1:-gen}"

# ---------------------------------------------------------------------
# Перечень модулей берётся из раскладки каталогов, а не из списка в
# скрипте: список в скрипте — тот же ручной перечень, ради устранения
# которого скрипт и написан.
#
# Модулем считается каталог internal/<m> или internal/<группа>/<m>, в
# котором есть хотя бы один из слоёв port, domain, app, adapter. Второй
# уровень нужен для вложенных модулей (device/provisioning,
# telemetry/ingestion): они полноправные модули, и правило зависимостей
# действует между ними так же, как между модулями верхнего уровня
# (go-module-structure.md, раздел 1). Каталог группировки (device,
# telemetry) сам слоёв не содержит и модулем не считается.
#
# Исключены platform (общая инфраструктура) и gateway (он импортирует
# порты всех модулей по построению и внутренностей не касается).
# ---------------------------------------------------------------------
LAYERS=(port domain app adapter)

has_layers() {
    local d="$1" l
    for l in "${LAYERS[@]}"; do
        [[ -d "$d/$l" ]] && return 0
    done
    return 1
}

modules() {
    if [[ ! -d "$ROOT/internal" ]]; then
        # Реализации ещё нет: раскладка берётся из документа, который
        # её задаёт (00-conventions.md, раздел 2.1). Это позволяет
        # проверять скрипт до начала разработки.
        printf '%s\n' admin device/identity device/provisioning device/runtime \
            identity monitoring notification scheduler \
            telemetry/aggregation telemetry/ingestion tenant
        return
    fi
    local d name sub
    # basename вместо find -printf: последний есть только в GNU find,
    # а разработка ведётся и на macOS.
    for d in "$ROOT"/internal/*/; do
        d="${d%/}"
        name="$(basename "$d")"
        [[ "$name" == platform || "$name" == gateway ]] && continue
        if has_layers "$d"; then
            echo "$name"
            continue
        fi
        for sub in "$d"/*/; do
            [[ -d "$sub" ]] || continue
            sub="${sub%/}"
            has_layers "$sub" && echo "$name/$(basename "$sub")"
        done
    done | LC_ALL=C sort
}

# Внутренними считаются все подкаталоги модуля, кроме port: именно port
# и является его публичной границей.
#
# Отступ блока — восемь пробелов: правила лежат по пути
# linters.settings.depguard.rules (формат конфигурации golangci-lint v2).
# Имя правила — путь модуля с «-» вместо «/»: device-provisioning-internals.
block_for() {
    local m="$1"
    local rule="${m//\//-}"
    cat <<EOF
        ${rule}-internals:
          files:
            - '**/internal/**'
            - '!**/internal/${m}/**'
          deny:
            - pkg: alveola/internal/${m}/app
              desc: >
                Внутренности модуля ${m} недоступны извне. Разрешён только
                alveola/internal/${m}/port.
            - pkg: alveola/internal/${m}/domain
              desc: >
                То же для доменного слоя ${m}.
            - pkg: alveola/internal/${m}/adapter
              desc: >
                То же для адаптеров ${m}. Подстановка реализации
                выполняется в cmd/, а не импортом адаптера потребителем.
EOF
}

generate() {
    local m
    while read -r m; do
        [[ -z "$m" ]] && continue
        block_for "$m"
    done < <(modules)
}

case "$MODE" in
gen | --gen)
    generate
    ;;
--write | write)
    if [[ ! -f "$CONFIG" ]]; then
        echo "нет файла $CONFIG" >&2
        exit 1
    fi
    if ! grep -qF "$BEGIN_MARK" "$CONFIG" || ! grep -qF "$END_MARK" "$CONFIG"; then
        echo "в $CONFIG нет маркеров BEGIN/END GENERATED" >&2
        exit 1
    fi
    tmp="$(mktemp)"
    # Голова включительно до маркера начала, затем порождённые блоки,
    # затем хвост начиная с маркера конца.
    awk -v m="$BEGIN_MARK" 'index($0, m) { print; exit } { print }' "$CONFIG" > "$tmp"
    generate >> "$tmp"
    awk -v m="$END_MARK" 'index($0, m) { found = 1 } found { print }' "$CONFIG" >> "$tmp"
    mv "$tmp" "$CONFIG"
    echo "блоки depguard обновлены в $CONFIG"
    ;;
--check | check)
    if [[ ! -f "$CONFIG" ]]; then
        echo "нет файла $CONFIG: блоки depguard не проверены" >&2
        exit 1
    fi
    actual="$(awk -v b="$BEGIN_MARK" -v e="$END_MARK" '
        index($0, e) { inside = 0 }
        inside       { print }
        index($0, b) { inside = 1 }
    ' "$CONFIG")"
    expected="$(generate)"
    if [[ "$actual" == "$expected" ]]; then
        echo "блоки depguard соответствуют раскладке internal/"
        exit 0
    fi
    echo "блоки depguard в .golangci.yml расходятся с раскладкой internal/" >&2
    echo "выполните: scripts/gen-depguard.sh --write" >&2
    diff <(printf '%s\n' "$actual") <(printf '%s\n' "$expected") || true
    exit 1
    ;;
*)
    echo "использование: $0 [--check|--write]" >&2
    exit 2
    ;;
esac
