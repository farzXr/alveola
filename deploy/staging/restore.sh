#!/usr/bin/env bash
#
# Резервные копии и восстановление PostgreSQL и ClickHouse (R0.10.4;
# 13-runbook.md, плейбук «Восстановление из резервной копии»): состояние
# копий и точки восстановления, копия по требованию, восстановление
# кластера CloudNativePG и узла ClickHouse из бакета копий; для учебного
# восстановления — уничтожение хранилищ staging. Выполняет администратор
# кластера с административным kubeconfig (как install.sh): конвейеру
# доступ к копиям не выдаётся (NFR-SEC-3).
#
# Использование:
#   KUBECONFIG=~/.kube/alveola-staging.yaml deploy/staging/restore.sh <команда>
#
# Команды:
#   status    копии PostgreSQL и ClickHouse, возраст последних (RPO 24 ч:
#             код выхода 1, если суточная копия старше суток), отпечатки
#             мастер-ключа и ключа имитовставки для сверки с офлайн-копией
#   backup    копия по требованию обоих хранилищ (то же, что суточная)
#   destroy   учебное уничтожение: кластер alveola-pg и узел ClickHouse
#             вместе с томами. Только BACKUP_ENV=staging (ConfigMap
#             backup-config) и только с DRILL_CONFIRM=<пространство имён>
#   restore   восстановление обоих хранилищ из копий: приложение
#             останавливается, кластер PostgreSQL создаётся из бакета
#             (bootstrap.recovery), узел ClickHouse — заново, данные —
#             clickhouse-backup restore_remote; затем перезапуск Keycloak,
#             запуск приложения и повтор журнала уничтожений ключей
#             организаций (alveola data replay-deletions, R1.5.4): копия,
#             сделанная до удаления организации, вернула её ключи и
#             строки — ключи уничтожаются снова, удаление исполняется
#             заново
#
# Переменные:
#   NAMESPACE       пространство имён (alveola)
#   MANIFESTS       каталог kustomize хранилищ окружения (deploy/staging;
#                   prod — deploy/prod, R0.10.5): из него берутся описания
#                   Cluster и ClickHouseInstallation
#   RESTORE_TARGET  latest (по умолчанию) — PostgreSQL на последний
#                   архивированный журнал предзаписи; backup — ровно на
#                   момент копии (учебное восстановление: проверка суточной
#                   копии без журнала, RPO R0)
#   PG_BACKUP_ID    копия PostgreSQL (status.backupId объекта Backup) для
#                   RESTORE_TARGET=backup; по умолчанию — последняя
#   CH_BACKUP       имя копии ClickHouse; по умолчанию — последняя
#   RESTORE_OPERATOR  для restore — идентификатор учётной записи
#                   оператора восстановления в области alveola-platform
#                   (UUID): субъект повторного уничтожения ключей в журнале
#                   аудита (FR-47a, US-707)

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
NS="${NAMESPACE:-alveola}"
MANIFESTS="${MANIFESTS:-$ROOT/deploy/staging}"
RESTORE_TARGET="${RESTORE_TARGET:-latest}"
PG_CLUSTER="alveola-pg"
CHI="alveola"
CH_POD="chi-alveola-alveola-0-0-0"
PLUGIN="barman-cloud.cloudnative-pg.io"
STATE="restore-state"
# Поды процесса serve чарта: Deployment alveola (staging) либо слоты
# alveola-blue/alveola-green (prod, R0.10.5).
APP_SELECTOR="app.kubernetes.io/name=alveola,app.kubernetes.io/component=server"
DAY=86400

log() { printf '==> %s\n' "$*" >&2; }
die() { printf 'restore.sh: %s\n' "$*" >&2; exit 1; }
k() { kubectl -n "$NS" "$@"; }

# epoch — секунды Unix из времени RFC 3339 (GNU date в Linux, BSD date в
# macOS).
epoch() {
    date -u -d "$1" +%s 2>/dev/null || date -u -j -f "%Y-%m-%dT%H:%M:%SZ" "$1" +%s
}
now() { date -u +%s; }
human() { printf '%dч %02dм' $(($1 / 3600)) $(($1 % 3600 / 60)); }

# manifest — документ вида $1 из описаний окружения (kubectl kustomize).
manifest() {
    kubectl kustomize "$MANIFESTS" | awk -v kind="$1" '
        /^---/ { if (found) exit; doc = ""; next }
        { doc = doc $0 "\n" }
        $0 == "kind: " kind { found = 1 }
        END { if (found) printf "%s", doc }'
}

# Последняя завершённая копия PostgreSQL: «имя<TAB>backupId<TAB>stoppedAt».
last_pg_backup() {
    k get backups.postgresql.cnpg.io \
        -o jsonpath='{range .items[?(@.status.phase=="completed")]}{.metadata.name}{"\t"}{.status.backupId}{"\t"}{.status.stoppedAt}{"\n"}{end}' |
        awk -F'\t' '{ print $3 "\t" $1 "\t" $2 }' | sort | tail -1 |
        awk -F'\t' '{ print $2 "\t" $3 "\t" $1 }'
}

# Перечень копий ClickHouse в бакете: строки «имя дата время …» по
# возрастанию времени.
ch_remote() { k exec "$CH_POD" -c clickhouse-backup -- clickhouse-backup list remote 2>/dev/null; }

state_set() {
    k create configmap "$STATE" --dry-run=client -o yaml | k apply -f - >/dev/null
    k patch configmap "$STATE" --type merge -p "{\"data\":{\"$1\":\"$2\"}}" >/dev/null
}
state_get() { k get configmap "$STATE" -o "jsonpath={.data.$1}" 2>/dev/null || true; }

fingerprint() { # секрет, ключ → первые 16 знаков SHA-256 значения
    k get secret "$1" -o "jsonpath={.data.$2}" | base64 -d | openssl dgst -sha256 | awk '{ print substr($NF, 1, 16) }'
}

cmd_status() {
    local rc=0 line name id stopped age cron
    line="$(last_pg_backup)"
    if [[ -z "$line" ]]; then
        echo "PostgreSQL: завершённых копий нет"
        rc=1
    else
        IFS=$'\t' read -r name id stopped <<<"$line"
        age=$(($(now) - $(epoch "$stopped")))
        echo "PostgreSQL: последняя копия ${id} (${name}), завершена ${stopped}, возраст $(human "$age")"
        ((age <= DAY)) || { echo "  RPO 24 ч нарушен: копии PostgreSQL больше суток"; rc=1; }
    fi
    echo "  расписание: $(k get scheduledbackup "${PG_CLUSTER}-daily" -o jsonpath='{.spec.schedule}') (UTC, первое поле — секунды)"
    echo "ClickHouse, копии в бакете:"
    ch_remote | sed 's/^/  /'
    cron="$(k get cronjob clickhouse-backup -o jsonpath='{.status.lastSuccessfulTime}')"
    if [[ -z "$cron" ]]; then
        echo "  задание clickhouse-backup ещё ни разу не завершилось успешно"
        rc=1
    else
        age=$(($(now) - $(epoch "$cron")))
        echo "  последняя суточная копия ${cron}, возраст $(human "$age")"
        ((age <= DAY)) || { echo "  RPO 24 ч нарушен: копии ClickHouse больше суток"; rc=1; }
    fi
    # Мастер-ключ и ключ имитовставки в копии не входят (хранятся вне
    # бакета, 13-runbook.md): без них адреса участников и каналов из копии
    # не читаются. Отпечатки сверяются с записью офлайн-копии ключей.
    echo "Ключи приложения (SHA-256, первые 16 знаков):"
    echo "  crypto.master_key $(fingerprint alveola-app ALVEOLA_CRYPTO__MASTER_KEY)"
    echo "  crypto.hmac_key   $(fingerprint alveola-app ALVEOLA_CRYPTO__HMAC_KEY)"
    return "$rc"
}

cmd_backup() {
    local ts pg job
    ts="$(date -u +%Y%m%d%H%M%S)"
    pg="${PG_CLUSTER}-manual-${ts}"
    job="clickhouse-backup-manual-${ts}"
    log "PostgreSQL: Backup ${pg}"
    k apply -f - >/dev/null <<YAML
apiVersion: postgresql.cnpg.io/v1
kind: Backup
metadata:
  name: ${pg}
spec:
  cluster:
    name: ${PG_CLUSTER}
  method: plugin
  pluginConfiguration:
    name: ${PLUGIN}
YAML
    log "ClickHouse: задание ${job} (из CronJob clickhouse-backup)"
    k create job --from=cronjob/clickhouse-backup "$job" >/dev/null
    k wait "backups.postgresql.cnpg.io/${pg}" --for=jsonpath='{.status.phase}'=completed --timeout=30m >/dev/null
    log "PostgreSQL: копия $(k get "backups.postgresql.cnpg.io/${pg}" -o jsonpath='{.status.backupId}') завершена $(k get "backups.postgresql.cnpg.io/${pg}" -o jsonpath='{.status.stoppedAt}')"
    k wait "job/${job}" --for=condition=complete --timeout=60m >/dev/null
    k logs "job/${job}" | tail -1 >&2
}

cmd_destroy() {
    local env
    env="$(k get configmap backup-config -o jsonpath='{.data.BACKUP_ENV}')"
    [[ "$env" == "staging" ]] || die "уничтожение — только учебное и только в staging (BACKUP_ENV=${env:-не задан})"
    [[ "${DRILL_CONFIRM:-}" == "$NS" ]] || die "подтверждение: DRILL_CONFIRM=${NS}"
    state_set destroyedAt "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    log "удаление кластера ${PG_CLUSTER} (тома удаляет оператор)"
    k delete "clusters.postgresql.cnpg.io/${PG_CLUSTER}" --wait=false
    # Поды экземпляров — принудительно, как при потере узла: вместе с
    # кластером удаляются и права менеджера экземпляра на API, и штатная
    # остановка ждёт архивации последнего журнала до 30 минут
    # (stopDelay), которую плагин без доступа к секретам уже не выполнит.
    k delete pod -l "cnpg.io/cluster=${PG_CLUSTER}" --grace-period=0 --force 2>/dev/null || true
    k wait "clusters.postgresql.cnpg.io/${PG_CLUSTER}" --for=delete --timeout=5m 2>/dev/null || true
    k wait pvc -l "cnpg.io/cluster=${PG_CLUSTER}" --for=delete --timeout=5m 2>/dev/null || true
    log "удаление узла ClickHouse ${CHI} и его томов"
    k delete "clickhouseinstallations.clickhouse.altinity.com/${CHI}" --wait=true
    k delete pvc -l "clickhouse.altinity.com/chi=${CHI}" --wait=true
    log "хранилища уничтожены: $(state_get destroyedAt)"
}

# app_stop — останавливает процесс serve на время восстановления: приём
# показаний и запросы не идут в пустые хранилища, а запуск после
# восстановления — по решению оператора (13-runbook.md: проверка изоляции
# до возобновления приёма, 12-deployment-plan.md, раздел 6).
app_stop() {
    local d replicas
    for d in $(k get deployment -l "$APP_SELECTOR" -o name); do
        replicas="$(k get "$d" -o jsonpath='{.spec.replicas}')"
        k annotate "$d" --overwrite "alveola.ru/replicas-before-restore=${replicas}" >/dev/null
        log "остановка ${d} (было реплик: ${replicas})"
        k scale "$d" --replicas=0 >/dev/null
    done
}

app_start() {
    local d replicas
    for d in $(k get deployment -l "$APP_SELECTOR" -o name); do
        replicas="$(k get "$d" -o jsonpath='{.metadata.annotations.alveola\.ru/replicas-before-restore}')"
        [[ -n "$replicas" ]] || continue
        log "запуск ${d}: реплик ${replicas}"
        k scale "$d" --replicas="$replicas" >/dev/null
        k annotate "$d" "alveola.ru/replicas-before-restore-" >/dev/null
        if ((replicas > 0)); then
            k rollout status "$d" --timeout=10m
        fi
    done
}

restore_postgres() {
    local target patch id stopped name
    if k get "clusters.postgresql.cnpg.io/${PG_CLUSTER}" >/dev/null 2>&1; then
        die "кластер ${PG_CLUSTER} существует: восстановление — только на его место после удаления (13-runbook.md)"
    fi
    case "$RESTORE_TARGET" in
        latest)
            target=''
            log "PostgreSQL: последняя копия и весь архив журнала предзаписи"
            ;;
        backup)
            if [[ -z "${PG_BACKUP_ID:-}" ]]; then
                IFS=$'\t' read -r name PG_BACKUP_ID stopped <<<"$(last_pg_backup)"
                [[ -n "$PG_BACKUP_ID" ]] || die "нет завершённых копий PostgreSQL"
            fi
            target=",\"recoveryTarget\":{\"backupID\":\"${PG_BACKUP_ID}\",\"targetImmediate\":true}"
            log "PostgreSQL: ровно на момент копии ${PG_BACKUP_ID}"
            ;;
        *) die "RESTORE_TARGET: latest или backup" ;;
    esac
    # Описание кластера — из манифестов окружения, без initdb: база,
    # пользователи и их права приходят из копии, пароли пользователей —
    # из тех же секретов (managed.roles). Архив журнала продолжается в том
    # же каталоге бакета: восстановленный кластер пишет новую линию
    # времени, файлы прежней не перезаписываются, а проверку «каталог
    # архива пуст» для нового кластера снимает аннотация.
    patch="[
      {\"op\":\"remove\",\"path\":\"/spec/bootstrap/initdb\"},
      {\"op\":\"add\",\"path\":\"/spec/bootstrap/recovery\",\"value\":{\"source\":\"${PG_CLUSTER}\",\"database\":\"alveola\",\"owner\":\"alveola_owner\",\"secret\":{\"name\":\"alveola-pg-owner\"}${target}}},
      {\"op\":\"add\",\"path\":\"/spec/externalClusters\",\"value\":[{\"name\":\"${PG_CLUSTER}\",\"plugin\":{\"name\":\"${PLUGIN}\",\"parameters\":{\"barmanObjectName\":\"alveola-backups\",\"serverName\":\"${PG_CLUSTER}\"}}}]},
      {\"op\":\"add\",\"path\":\"/metadata/annotations\",\"value\":{\"cnpg.io/skipEmptyWalArchiveCheck\":\"enabled\"}}
    ]"
    manifest Cluster | kubectl patch --local -f - --type json -p "$patch" -o yaml | k apply -f -
    log "PostgreSQL: ожидание готовности восстановленного кластера"
    k wait "clusters.postgresql.cnpg.io/${PG_CLUSTER}" --for=condition=Ready --timeout=60m
}

restore_clickhouse() {
    local name status
    log "ClickHouse: узел ${CHI} заново"
    manifest ClickHouseInstallation | k apply -f -
    for _ in $(seq 1 120); do
        status="$(k get "clickhouseinstallations.clickhouse.altinity.com/${CHI}" -o jsonpath='{.status.status}' 2>/dev/null || true)"
        [[ "$status" == "Completed" ]] && break
        sleep 5
    done
    [[ "$status" == "Completed" ]] || die "ClickHouseInstallation ${CHI} не готов: ${status:-нет статуса}"
    k wait "pod/${CH_POD}" --for=condition=Ready --timeout=10m
    name="${CH_BACKUP:-$(ch_remote | tail -1 | awk '{ print $1 }')}"
    [[ -n "$name" ]] || die "в бакете нет копий ClickHouse"
    log "ClickHouse: restore_remote ${name}"
    k exec "$CH_POD" -c clickhouse-backup -- clickhouse-backup restore_remote "$name"
    state_set chBackup "$name"
}

# replay_deletions — повтор журнала уничтожений ключей сразу после запуска
# приложения: первая операция на восстановленной базе (R1.5.4).
replay_deletions() {
    local d
    d="$(k get deployment -l "$APP_SELECTOR" -o name | head -1)"
    [[ -n "$d" ]] || die "нет Deployment приложения для повтора журнала уничтожений"
    log "повтор журнала уничтожений ключей организаций (оператор ${RESTORE_OPERATOR})"
    k exec "$d" -- /alveola data replay-deletions --operator "$RESTORE_OPERATOR"
}

cmd_restore() {
    local line name id stopped destroyed
    [[ "${RESTORE_OPERATOR:-}" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] ||
        die "RESTORE_OPERATOR: идентификатор учётной записи оператора восстановления (UUID)"
    line="$(last_pg_backup)"
    app_stop
    restore_postgres
    restore_clickhouse
    log "перезапуск Keycloak: соединения с базой keycloak — к восстановленному кластеру"
    k rollout restart deployment/keycloak >/dev/null
    k rollout status deployment/keycloak --timeout=10m
    app_start
    replay_deletions
    destroyed="$(state_get destroyedAt)"
    if [[ "$RESTORE_TARGET" == "backup" && -n "$line" && -n "$destroyed" ]]; then
        # Учебное восстановление на момент копии: всё, что записано после
        # неё, потеряно — это и есть фактическая точка восстановления R0.
        IFS=$'\t' read -r name id stopped <<<"$line"
        log "точка восстановления PostgreSQL: копия ${id} от ${stopped}; до уничтожения (${destroyed}) прошло $(human $(($(epoch "$destroyed") - $(epoch "$stopped")))) — RPO не больше суток при суточной копии"
    fi
    log "восстановлено; если копия старше последнего выката с миграциями — выкатить текущий образ ещё раз (хук миграций догонит схему)"
}

case "${1:-}" in
    status) cmd_status ;;
    backup) cmd_backup ;;
    destroy) cmd_destroy ;;
    restore) cmd_restore ;;
    *) awk 'NR > 2 && /^set -euo/ { exit } NR > 2 { sub(/^# ?/, ""); print }' "$0" >&2; exit 2 ;;
esac
