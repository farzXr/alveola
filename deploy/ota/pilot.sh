#!/usr/bin/env bash
#
# Процедура выпуска прошивки по воздуху на партии пилота (R1.8.5; roadmap,
# раздел 4.2; R1.0.3, разделы 4.6.1 и 4.8): обёртка над подкомандами
# alveola firmware в поде приложения. Выкат группами — устройство-образец,
# группа OTA, остальные устройства партии; между группами — наблюдение до
# исхода группы. Один активный выкат одновременно, остановка по доле
# отказов, повышение secure_version — только с подтверждением числом.
#
# Использование (KUBECONFIG — кластер окружения; полный порядок —
# deploy/ota/README.md):
#   RELEASE_DIR=<каталог выпуска> BATCH=<партия.csv> deploy/ota/pilot.sh preflight
#   RELEASE_DIR=… deploy/ota/pilot.sh publish
#   RELEASE_DIR=… BATCH=… VERSION=<X.Y.Z> deploy/ota/pilot.sh stage sample
#   BATCH=… deploy/ota/pilot.sh stage ota
#   BATCH=… deploy/ota/pilot.sh stage rest
#   BATCH=… deploy/ota/pilot.sh watch <sample|ota|rest>
#   deploy/ota/pilot.sh status | pause | resume | complete | cancel
#
# Команды:
#   preflight  ключи подписи сервера совпадают с выжженными в партии
#              (digests.txt выпуска, alveola firmware keys --digests);
#              в каталоге выпуска есть образ; активного выката нет; файл
#              партии разбирается, устройство-образец одно, в группе OTA
#              есть устройства
#   publish    публикация app-signed.bin (подпись проверяет сервер;
#              понижение версии и secure_version — отказ)
#   stage      группа партии: sample — начало выката на устройство-образец
#              (с проверкой ключа подписи по digests.txt и порогом
#              отказов 1), ota и rest — пополнение явной группы
#              устройствами группы, только когда каждое устройство
#              прежних групп обновилось и выкат идёт; rest снимает порог
#              отказов 1 и переводит выкат на порог доли отказов
#              MAX_FAILURE_PERCENT (по умолчанию 25)
#   watch      опрос сводки, пока каждое устройство группы не завершит
#              обновление: выход 0 — все в SUCCEEDED, 3 — выкат
#              остановлен (автоматически по отказам или вручную), 4 —
#              срок WATCH_TIMEOUT истёк (устройство не вышло на связь —
#              плейбук и разбор по журналу)
#
# Переменные:
#   ALVEOLA            команда запуска alveola в окружении
#                      (kubectl -n gateway exec -i svc/alveola -c alveola -- /alveola;
#                      в prod — Rollout: svc/alveola -c alveola; при
#                      выделенном сервисе devices, R2.5.5 — kubectl -n devices
#                      exec -i svc/devices -c devices -- /service)
#   RELEASE_DIR        каталог выпуска (R1.0.3, раздел 4.5): app-signed.bin,
#                      digests.txt (дайджесты ключей 0 и 1 — выжжены в
#                      устройствах партии при подготовке)
#   BATCH              файл партии CSV: serial_number, stage
#                      (sample | ota | rest; пусто — rest) — журнал партии
#                      (R1.0.3, раздел 4.4) с группами R1.0.3, раздел 4.8
#   VERSION            версия выпуска (stage sample)
#   CONFIRM_SECURE_VERSION
#                      новое значение secure_version, если выпуск его
#                      повышает (необратимо: не больше 16 раз за срок службы)
#   MAX_FAILURE_PERCENT
#                      порог доли отказов на этапе rest (25)
#   WATCH_INTERVAL, WATCH_TIMEOUT
#                      период опроса и предел ожидания группы, с (30, 21600 —
#                      устройство проверяет обновление раз в 6 часов,
#                      CONFIG_ALVEOLA_OTA_CHECK_HOURS, и после подключения)

set -euo pipefail

ALVEOLA="${ALVEOLA:-kubectl -n gateway exec -i svc/alveola -c alveola -- /alveola}"
MAX_FAILURE_PERCENT="${MAX_FAILURE_PERCENT:-25}"
WATCH_INTERVAL="${WATCH_INTERVAL:-30}"
WATCH_TIMEOUT="${WATCH_TIMEOUT:-21600}"

log() { printf '==> %s\n' "$*" >&2; }
die() { printf 'pilot.sh: %s\n' "$*" >&2; exit 1; }

# alveola — подкоманда в окружении; стандартный ввод передаётся (файлы
# образа и партии идут через /dev/stdin: в поде их нет).
alveola() {
    # shellcheck disable=SC2086 # ALVEOLA — команда с аргументами
    $ALVEOLA "$@"
}

need() { [[ -n "${!1:-}" ]] || die "$1 не задан"; }

release_file() {
    need RELEASE_DIR
    [[ -f "$RELEASE_DIR/$1" ]] || die "$RELEASE_DIR/$1: нет файла"
    printf '%s/%s' "$RELEASE_DIR" "$1"
}

# group_csv — устройства группы $1 файла партии как CSV serial_number.
group_csv() {
    need BATCH
    [[ -f "$BATCH" ]] || die "$BATCH: нет файла партии"
    awk -F, -v want="$1" '
        NR == 1 {
            for (i = 1; i <= NF; i++) { h = $i; gsub(/[ \r]/, "", h); col[h] = i }
            if (!("serial_number" in col)) { print "нет колонки serial_number" > "/dev/stderr"; exit 2 }
            print "serial_number"; next
        }
        {
            s = $col["serial_number"]; gsub(/[ \r]/, "", s)
            g = ("stage" in col) ? $col["stage"] : ""; gsub(/[ \r]/, "", g)
            if (g == "") g = "rest"
            if (g != "sample" && g != "ota" && g != "rest") { printf "строка %d: группа %s\n", NR, g > "/dev/stderr"; exit 2 }
            if (s != "" && g == want) print s
        }' "$BATCH"
}

group_size() { group_csv "$1" | tail -n +2 | grep -c . || true; }

field() { sed -n "s/^$1: //p" <<<"$2" | head -n1; }

cmd_preflight() {
    local digests
    digests="$(release_file digests.txt)"
    release_file app-signed.bin >/dev/null
    log "ключи подписи сервера против выжженных в партии"
    alveola firmware keys --digests /dev/stdin <"$digests"
    for g in sample ota rest; do
        local n
        n="$(group_size "$g")"
        log "группа $g: $n"
        [[ "$g" == rest || "$n" -gt 0 ]] || die "в группе $g нет устройств"
    done
    [[ "$(group_size sample)" -eq 1 ]] || die "устройство-образец — одно"
    if alveola firmware rollout status >/dev/null 2>&1; then
        die "есть активный выкат: завершите (complete) или отмените (cancel) его"
    fi
    log "опубликованные выпуски:"
    alveola firmware releases
}

cmd_publish() {
    alveola firmware publish --file /dev/stdin <"$(release_file app-signed.bin)"
}

cmd_stage() {
    local g="${1:-}"
    case "$g" in
    sample)
        need VERSION
        local args=(firmware rollout start --version "$VERSION" --batch /dev/stdin
            --key-digests "$(tr '\n' ',' <"$(release_file digests.txt)")")
        if [[ -n "${CONFIRM_SECURE_VERSION:-}" ]]; then
            args+=(--confirm-secure-version "$CONFIRM_SECURE_VERSION")
        fi
        group_csv sample | alveola "${args[@]}"
        ;;
    ota)
        prior_done sample
        group_csv ota | alveola firmware rollout set --add-batch /dev/stdin
        ;;
    rest)
        [[ "$(group_size rest)" -gt 0 ]] || { log "остальных устройств нет"; return 0; }
        prior_done ota
        group_csv rest | alveola firmware rollout set --add-batch /dev/stdin \
            --no-failure-limit --max-failure-percent "$MAX_FAILURE_PERCENT"
        ;;
    *) die "группа: sample, ota или rest" ;;
    esac
}

# upto — число устройств групп до $1 включительно.
upto() {
    case "$1" in
    sample) group_size sample ;;
    ota) echo $(($(group_size sample) + $(group_size ota))) ;;
    rest) echo $(($(group_size sample) + $(group_size ota) + $(group_size rest))) ;;
    *) die "группа: sample, ota или rest" ;;
    esac
}

# prior_done — следующая группа добавляется, только когда каждое
# устройство группы $1 и прежних обновилось и выкат идёт (R1.0.3, раздел
# 4.8: сначала образец, затем группа OTA, затем остальные).
prior_done() {
    local want st state ok
    want="$(upto "$1")"
    st="$(alveola firmware rollout status)" || die "сводка выката недоступна"
    state="$(field state "$st")"
    ok="$(field devices.SUCCEEDED "$st")"
    ok="${ok:-0}"
    [[ "$state" == RUNNING ]] || die "выкат в состоянии $state: группа не добавлена"
    [[ "$ok" -ge "$want" ]] || die "группа $1 ещё не обновлена (успешно $ok из $want): дождитесь pilot.sh watch $1"
}

# cmd_watch — ждать, пока устройства группы $1 (и прежних групп) завершат
# обновление. Ожидаемое число — сумма групп до текущей включительно.
cmd_watch() {
    local g="${1:-}" want started=$SECONDS
    want="$(upto "$g")"
    while :; do
        local st state ok
        st="$(alveola firmware rollout status)" || die "сводка выката недоступна"
        state="$(field state "$st")"
        ok="$(field devices.SUCCEEDED "$st")"
        ok="${ok:-0}"
        log "$(field version "$st"): $state, успешно $ok из $want, отказов $(field failures "$st")"
        if [[ "$state" == PAUSED ]]; then
            printf '%s\n' "$st"
            log "выкат остановлен ($(field pause_reason "$st")): разбор отказов — deploy/ota/README.md, шаг «Остановка»"
            exit 3
        fi
        if [[ "$ok" -ge "$want" ]]; then
            log "группа $g обновлена"
            return 0
        fi
        if ((SECONDS - started >= WATCH_TIMEOUT)); then
            printf '%s\n' "$st"
            log "срок ожидания группы $g истёк"
            exit 4
        fi
        sleep "$WATCH_INTERVAL"
    done
}

case "${1:-}" in
preflight) cmd_preflight ;;
publish) cmd_publish ;;
stage) cmd_stage "${2:-}" ;;
watch) cmd_watch "${2:-}" ;;
status) alveola firmware rollout status ;;
pause | resume | complete | cancel) alveola firmware rollout "$1" ;;
*) die "команда: preflight, publish, stage <группа>, watch <группа>, status, pause, resume, complete, cancel" ;;
esac
