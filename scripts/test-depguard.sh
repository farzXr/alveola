#!/usr/bin/env bash
#
# Самопроверка правил depguard: временно кладёт в internal/ файлы с
# запрещёнными и разрешёнными импортами, запускает golangci-lint только с
# depguard и сверяет замечания с ожидаемыми. Временные файлы удаляются в
# любом случае.
#
# Зачем. Правило, которое перестало срабатывать, не даёт ни ошибки, ни
# предупреждения: «0 issues» одинаково выглядит и при чистом коде, и при
# правилах, которые линтер не прочитал (так было бы при переносе
# конфигурации с формата v1 на v2 без переноса linters-settings в
# linters.settings). Скрипт превращает «правила работают» из допущения в
# проверяемый факт и выполняется в шаге 1 CI вместе с make lint.
#
# Использование: scripts/test-depguard.sh
# Переменная GOLANGCI_LINT задаёт путь к линтеру (по умолчанию из PATH).

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
LINT="${GOLANGCI_LINT:-golangci-lint}"
PROBE="zz_depguard_probe.go"

# Каждая строка: каталог-источник | импортируемый пакет | ожидаемое правило
# (deny:<правило>) либо отсутствие замечаний (allow).
#
# Импорт пробы не должен замыкать цикл пакетов: иначе golangci-lint
# вместо замечания depguard сообщает о цикле (typecheck), и проверка
# падает по другой причине. Поэтому platform-purity проверяется импортом
# tenant/domain, который от platform не зависит, а не tenant/port: порт
# через события зависит от platform/msgbus, а тот — от platform/pg
# (R0.4.3).
CASES=(
    "internal/tenant/app|alveola/internal/monitoring/domain|deny:monitoring-internals"
    "internal/tenant/app|alveola/internal/monitoring/port|allow"
    "internal/device/identity/app|alveola/internal/device/provisioning/app|deny:device-provisioning-internals"
    "internal/telemetry/aggregation/adapter|alveola/internal/telemetry/ingestion/domain|deny:telemetry-ingestion-internals"
    "internal/gateway/adapter|alveola/internal/tenant/app|deny:tenant-internals"
    "internal/monitoring/app|alveola/internal/monitoring/domain|allow"
    "internal/monitoring/domain|alveola/internal/platform/pg|deny:domain-purity"
    "internal/telemetry/ingestion/domain|alveola/internal/platform/msgbus|deny:domain-purity"
    "internal/platform/pg|alveola/internal/tenant/domain|deny:platform-purity"
    "internal/platform/pg|alveola/internal/platform/config|allow"
    "internal/monitoring/app|alveola/gen/alveola/monitoringrules/v1|deny:generated-in-adapters-only"
    "internal/tenant/domain|alveola/api|deny:generated-in-adapters-only"
    "internal/monitoring/adapter|alveola/gen/alveola/monitoringrules/v1|allow"
)

created=()
cleanup() {
    local f
    for f in "${created[@]+"${created[@]}"}"; do
        rm -f "$f"
    done
}
trap cleanup EXIT

# Один файл на каталог-источник: все импорты каталога в одном файле.
dirs=()
for c in "${CASES[@]}"; do
    IFS='|' read -r dir _ _ <<<"$c"
    case " ${dirs[*]-} " in
    *" $dir "*) ;;
    *) dirs+=("$dir") ;;
    esac
done
for dir in "${dirs[@]}"; do
    f="$ROOT/$dir/$PROBE"
    if [[ ! -d "$ROOT/$dir" ]]; then
        echo "нет каталога $dir: раскладка не соответствует R0.1.2" >&2
        exit 1
    fi
    {
        echo "package $(basename "$dir")"
        echo
        echo "import ("
        for c in "${CASES[@]}"; do
            IFS='|' read -r d pkg _ <<<"$c"
            [[ "$d" == "$dir" ]] && echo "	_ \"$pkg\""
        done
        echo ")"
    } >"$f"
    created+=("$f")
done

out="$(cd "$ROOT" && "$LINT" run --enable-only depguard ./internal/... 2>&1 || true)"

fail=0
for c in "${CASES[@]}"; do
    IFS='|' read -r dir pkg want <<<"$c"
    # Замечание depguard: <файл>:<строка>:<кол>: import '<pkg>' is not
    # allowed from list '<правило>': ...
    line="$(grep -F "$dir/$PROBE" <<<"$out" | grep -F "import '$pkg' is not allowed" || true)"
    case "$want" in
    allow)
        if [[ -n "$line" ]]; then
            echo "ОШИБКА: $dir → $pkg должен быть разрешён, а запрещён: $line" >&2
            fail=1
        else
            echo "ok    $dir → $pkg разрешён"
        fi
        ;;
    deny:*)
        rule="${want#deny:}"
        if grep -qF "from list '$rule'" <<<"$line"; then
            echo "ok    $dir → $pkg запрещён правилом $rule"
        else
            echo "ОШИБКА: $dir → $pkg должен быть запрещён правилом $rule; вывод линтера: ${line:-нет замечания}" >&2
            fail=1
        fi
        ;;
    esac
done

if [[ "$fail" -ne 0 ]]; then
    echo "--- полный вывод golangci-lint ---" >&2
    echo "$out" >&2
    exit 1
fi
echo "правила depguard срабатывают: ${#CASES[@]} случаев"
