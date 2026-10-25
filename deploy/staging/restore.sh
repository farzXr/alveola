#!/usr/bin/env bash
#
# Резервные копии и восстановление PostgreSQL и ClickHouse (R0.10.4;
# 13-runbook.md, плейбук «Восстановление из резервной копии»): состояние
# копий и точки восстановления, копия по требованию, восстановление
# кластера CloudNativePG и узла ClickHouse из бакета копий, с R1.8.2 —
# PostgreSQL на момент времени по архиву журнала предзаписи (RPO ≤ 1 ч) и
# проверка защиты на уровне строк восстановленной базы до запуска
# приложения; для учебного восстановления — уничтожение хранилищ
# staging. Выполняет администратор кластера с административным
# kubeconfig (как install.sh): конвейеру доступ к копиям не выдаётся
# (NFR-SEC-3).
#
# Использование:
#   KUBECONFIG=~/.kube/alveola-staging.yaml deploy/staging/restore.sh <команда>
#
# Команды:
#   status    копии PostgreSQL и ClickHouse, возраст последних (код выхода
#             1, если суточная копия старше суток), архив журнала
#             предзаписи: последний файл в бакете, очередь, окно
#             восстановления на момент времени (код выхода 1, если журнал не
#             архивируется дольше часа при непустой очереди — RPO 1 ч,
#             R1.8.2), отпечатки мастер-ключа и ключа имитовставки для
#             сверки с офлайн-копией
#   backup    копия по требованию (то же, что суточная; RESTORE_SCOPE)
#   archive-now
#             закрыть текущий файл журнала предзаписи и дождаться его
#             архивации (pg_switch_wal): всё зафиксированное до вызова — в
#             бакете; учение восстановления на момент времени (R1.8.2)
#   destroy   учебное уничтожение: кластер alveola-pg и узел ClickHouse
#             (RESTORE_SCOPE=postgres — только кластер) вместе с томами.
#             Только BACKUP_ENV=staging (ConfigMap backup-config) и только
#             с DRILL_CONFIRM=data (пространство имён хранилищ)
#   restore   восстановление из копий: приложение останавливается, кластер
#             PostgreSQL создаётся из бакета (bootstrap.recovery), узел
#             ClickHouse — заново, данные — clickhouse-backup
#             restore_remote (RESTORE_SCOPE=all); затем проверка защиты на
#             уровне строк восстановленной базы (ISOLATION_CHECK, R1.8.2),
#             перезапуск Keycloak, запуск приложения и повтор журнала
#             уничтожений ключей организаций (alveola data
#             replay-deletions, R1.5.4): копия, сделанная до удаления
#             организации, вернула её ключи и строки — ключи уничтожаются
#             снова, удаление исполняется заново. В новом кластере, где
#             Keycloak и чарт ещё не установлены (раздел 6
#             12-deployment-plan.md: хранилища — первыми), эти шаги
#             пропускаются с напоминанием
#
# Переменные:
#   Пространства имён (R2.1.1; deploy/staging/namespaces.yaml): хранилища,
#   копии и состояние учения — data, приложение — gateway, Keycloak —
#   identity.
#   MANIFESTS       каталог kustomize хранилищ окружения (deploy/staging;
#                   prod — deploy/prod, R0.10.5): из него берутся описания
#                   Cluster и ClickHouseInstallation
#   RESTORE_TARGET  latest (по умолчанию) — PostgreSQL на последний
#                   архивированный журнал предзаписи; backup — ровно на
#                   момент копии (учебное восстановление: проверка суточной
#                   копии без журнала, RPO R0); time — на момент
#                   RESTORE_TIME по копии до него и архиву журнала (R1.8.2:
#                   ошибка оператора или приложения, повредившая данные, —
#                   восстановление на момент до неё)
#   RESTORE_TIME    для RESTORE_TARGET=time — момент RFC 3339 с поясом
#                   (2026-10-12T09:30:00Z или 2026-10-12T12:30:00+03:00):
#                   транзакции, зафиксированные позже, не восстанавливаются.
#                   Момент должен быть внутри окна восстановления (status) и
#                   раньше последнего архивированного файла журнала
#   RESTORE_SCOPE   all (по умолчанию) — оба хранилища; postgres — только
#                   PostgreSQL (backup и restore): ClickHouse на момент
#                   времени не восстанавливается — только суточной копией,
#                   и при логической ошибке в PostgreSQL его не трогают
#   ISOLATION_CHECK 1 (по умолчанию) — до запуска приложения проверить
#                   защиту на уровне строк восстановленной базы запросами
#                   шага 5 набора изоляции (make verify-isolation через
#                   port-forward, нужен Go; 12-deployment-plan.md, раздел 6,
#                   шаг 9); 0 — пропустить (только если проверка выполнена
#                   вручную)
#   PG_BACKUP_ID    копия PostgreSQL (status.backupId объекта Backup) для
#                   RESTORE_TARGET=backup; по умолчанию — последняя
#   CH_BACKUP       имя копии ClickHouse; по умолчанию — последняя
#   RESTORE_OPERATOR  для restore — идентификатор учётной записи
#                   оператора восстановления в области alveola-platform
#                   (UUID): субъект повторного уничтожения ключей в журнале
#                   аудита (FR-47a, US-707)

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
NS_DATA=data
NS_GATEWAY=gateway
NS_IDENTITY=identity
MANIFESTS="${MANIFESTS:-$ROOT/deploy/staging}"
RESTORE_TARGET="${RESTORE_TARGET:-latest}"
RESTORE_SCOPE="${RESTORE_SCOPE:-all}"
case "$RESTORE_SCOPE" in all|postgres) ;; *) echo "RESTORE_SCOPE: all или postgres" >&2; exit 2 ;; esac
PG_CLUSTER="alveola-pg"
CHI="alveola"
CH_POD="chi-alveola-alveola-0-0-0"
PLUGIN="barman-cloud.cloudnative-pg.io"
STATE="restore-state"
# Поды процесса serve чарта: Deployment alveola (staging) либо слоты
# alveola-blue/alveola-green (prod, R0.10.5).
APP_SELECTOR="app.kubernetes.io/name=alveola,app.kubernetes.io/component=server"
DAY=86400
# RPO R1 (16-roadmap-backlog.md, раздел 2.1): файл журнала предзаписи
# архивируется не позже часа после записи.
RPO_WAL=3600

log() { printf '==> %s\n' "$*" >&2; }
die() { printf 'restore.sh: %s\n' "$*" >&2; exit 1; }
# k — хранилища и копии (data), kg — приложение (gateway).
k() { kubectl -n "$NS_DATA" "$@"; }
kg() { kubectl -n "$NS_GATEWAY" "$@"; }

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

# primary — под главного экземпляра кластера PostgreSQL.
primary() { k get "clusters.postgresql.cnpg.io/${PG_CLUSTER}" -o jsonpath='{.status.currentPrimary}'; }

# psql_primary — запрос от имени postgres внутри пода главного экземпляра
# (локальный сокет: суперпользователю сетевой вход запрещён,
# enableSuperuserAccess: false). Результат — без заголовков, поля через |.
psql_primary() {
    k exec "$(primary)" -c postgres -- psql -X -v ON_ERROR_STOP=1 -tA -d postgres -c "$1"
}

fingerprint() { # секрет приложения, ключ → первые 16 знаков SHA-256 значения
    kg get secret "$1" -o "jsonpath={.data.$2}" | base64 -d | openssl dgst -sha256 | awk '{ print substr($NF, 1, 16) }'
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
    # Архив журнала предзаписи (R1.8.2): возраст последнего архивированного
    # файла и очередь готовых к архивации. Возраст сам по себе не нарушение:
    # без записей новых файлов нет; RPO нарушен, когда файлы ждут
    # архивации, а последний успешный — старше часа.
    local wal age_wal ready first
    wal="$(psql_primary "SELECT COALESCE(last_archived_wal, '-'), COALESCE(to_char(last_archived_time AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS\"Z\"'), '-'), COALESCE(EXTRACT(EPOCH FROM now() - last_archived_time)::bigint, -1), failed_count FROM pg_stat_archiver")"
    ready="$(psql_primary "SELECT count(*) FROM pg_ls_dir('pg_wal/archive_status') AS f WHERE f LIKE '%.ready'")"
    IFS='|' read -r name stopped age_wal id <<<"$wal"
    echo "Журнал предзаписи: последний архивированный ${name} в ${stopped}, файлов в очереди ${ready:-0}, отказов архивации ${id}"
    if ((age_wal < 0)); then
        echo "  журнал ещё ни разу не архивирован"
        rc=1
    elif ((age_wal > RPO_WAL && ${ready:-0} > 0)); then
        echo "  RPO 1 ч нарушен: файлы ждут архивации, последний успешный — $(human "$age_wal") назад"
        rc=1
    fi
    first="$(k get objectstores.barmancloud.cnpg.io alveola-backups \
        -o "jsonpath={.status.serverRecoveryWindow.${PG_CLUSTER}.firstRecoverabilityPoint}" 2>/dev/null || true)"
    echo "  окно восстановления на момент времени: с ${first:-неизвестно} по ${stopped}"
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
    # Без ClickHouse (RESTORE_SCOPE=postgres) — только Backup PostgreSQL.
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
    if [[ "$RESTORE_SCOPE" == "all" ]]; then
        log "ClickHouse: задание ${job} (из CronJob clickhouse-backup)"
        k create job --from=cronjob/clickhouse-backup "$job" >/dev/null
    fi
    k wait "backups.postgresql.cnpg.io/${pg}" --for=jsonpath='{.status.phase}'=completed --timeout=30m >/dev/null
    log "PostgreSQL: копия $(k get "backups.postgresql.cnpg.io/${pg}" -o jsonpath='{.status.backupId}') завершена $(k get "backups.postgresql.cnpg.io/${pg}" -o jsonpath='{.status.stoppedAt}')"
    if [[ "$RESTORE_SCOPE" == "all" ]]; then
        k wait "job/${job}" --for=condition=complete --timeout=60m >/dev/null
        k logs "job/${job}" | tail -1 >&2
    fi
}

# cmd_archive_now — закрыть текущий файл журнала и дождаться его появления
# в архиве (R1.8.2). archive_timeout (postgres.yaml) делает то же не реже
# раза в 5 минут; здесь — немедленно, чтобы учение не ждало.
cmd_archive_now() {
    local wal
    wal="$(psql_primary "SELECT pg_walfile_name(pg_switch_wal())")"
    log "журнал предзаписи: закрыт ${wal}, ожидание архивации"
    for _ in $(seq 1 120); do
        # Имена файлов одной линии времени сравниваются как строки.
        if [[ "$(psql_primary "SELECT COALESCE(last_archived_wal, '') >= '${wal}' FROM pg_stat_archiver")" == "t" ]]; then
            log "журнал предзаписи: ${wal} в архиве ($(psql_primary "SELECT last_archived_time FROM pg_stat_archiver"))"
            return 0
        fi
        sleep 5
    done
    die "файл журнала ${wal} не архивирован за 10 минут: см. 13-runbook.md, плейбук 4.44"
}

cmd_destroy() {
    local env
    env="$(k get configmap backup-config -o jsonpath='{.data.BACKUP_ENV}')"
    [[ "$env" == "staging" ]] || die "уничтожение — только учебное и только в staging (BACKUP_ENV=${env:-не задан})"
    [[ "${DRILL_CONFIRM:-}" == "$NS_DATA" ]] || die "подтверждение: DRILL_CONFIRM=${NS_DATA}"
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
    if [[ "$RESTORE_SCOPE" == "all" ]]; then
        log "удаление узла ClickHouse ${CHI} и его томов"
        k delete "clickhouseinstallations.clickhouse.altinity.com/${CHI}" --wait=true
        k delete pvc -l "clickhouse.altinity.com/chi=${CHI}" --wait=true
    else
        log "ClickHouse не уничтожается (RESTORE_SCOPE=postgres)"
    fi
    log "хранилища уничтожены: $(state_get destroyedAt)"
}

# app_stop — останавливает процесс serve на время восстановления: приём
# показаний и запросы не идут в пустые хранилища, а запуск после
# восстановления — по решению оператора (13-runbook.md: проверка изоляции
# до возобновления приёма, 12-deployment-plan.md, раздел 6).
#
# В staging выпуском владеет ArgoCD (R2.1.1, deploy/argocd): с включённым
# selfHeal он вернул бы число реплик через секунды. Поэтому на время
# восстановления автоматическая синхронизация приложения alveola
# выключается, а прежняя настройка сохраняется в его аннотации и
# возвращается в app_start.
argocd_app() { kubectl -n argocd get application alveola >/dev/null 2>&1; }

app_stop() {
    local d replicas automated
    if argocd_app; then
        automated="$(kubectl -n argocd get application alveola -o 'jsonpath={.spec.syncPolicy.automated}')"
        if [[ -n "$automated" ]]; then
            log "ArgoCD: автоматическая синхронизация alveola выключена на время восстановления"
            kubectl -n argocd annotate application alveola --overwrite \
                "alveola.ru/automated-before-restore=${automated}" >/dev/null
            kubectl -n argocd patch application alveola --type json \
                -p '[{"op":"remove","path":"/spec/syncPolicy/automated"}]' >/dev/null
        fi
    fi
    for d in $(kg get deployment -l "$APP_SELECTOR" -o name); do
        replicas="$(kg get "$d" -o jsonpath='{.spec.replicas}')"
        kg annotate "$d" --overwrite "alveola.ru/replicas-before-restore=${replicas}" >/dev/null
        log "остановка ${d} (было реплик: ${replicas})"
        kg scale "$d" --replicas=0 >/dev/null
    done
}

app_start() {
    local d replicas automated
    for d in $(kg get deployment -l "$APP_SELECTOR" -o name); do
        replicas="$(kg get "$d" -o jsonpath='{.metadata.annotations.alveola\.ru/replicas-before-restore}')"
        [[ -n "$replicas" ]] || continue
        log "запуск ${d}: реплик ${replicas}"
        kg scale "$d" --replicas="$replicas" >/dev/null
        kg annotate "$d" "alveola.ru/replicas-before-restore-" >/dev/null
        if ((replicas > 0)); then
            kg rollout status "$d" --timeout=10m
        fi
    done
    if argocd_app; then
        automated="$(kubectl -n argocd get application alveola \
            -o 'jsonpath={.metadata.annotations.alveola\.ru/automated-before-restore}')"
        if [[ -n "$automated" ]]; then
            log "ArgoCD: автоматическая синхронизация alveola возвращена"
            kubectl -n argocd patch application alveola --type merge \
                -p "{\"spec\":{\"syncPolicy\":{\"automated\":${automated}}}}" >/dev/null
            kubectl -n argocd annotate application alveola "alveola.ru/automated-before-restore-" >/dev/null
        fi
    fi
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
        time)
            [[ "${RESTORE_TIME:-}" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?(Z|[+-][0-9]{2}:[0-9]{2})$ ]] ||
                die "RESTORE_TIME: момент RFC 3339 с поясом (2026-10-12T09:30:00Z), а не '${RESTORE_TIME:-}'"
            # Копию до момента выбирает плагин; восстановление
            # останавливается перед первой транзакцией, зафиксированной
            # позже RESTORE_TIME. Если архив кончается раньше момента,
            # PostgreSQL отказывает («recovery ended before configured
            # recovery target was reached»), а не открывает базу с меньшим
            # набором данных.
            target=",\"recoveryTarget\":{\"targetTime\":\"${RESTORE_TIME}\"}"
            log "PostgreSQL: на момент ${RESTORE_TIME} (копия до него и архив журнала)"
            ;;
        *) die "RESTORE_TARGET: latest, backup или time" ;;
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

# verify_isolation — шаг 5 набора изоляции по каталогу восстановленной
# базы (R1.8.2; 13-runbook.md, 4.42, шаг 6): ENABLE и FORCE ROW LEVEL
# SECURITY и политика alveola_app у каждой таблицы с tenant_id, ни у одной
# роли нет BYPASSRLS. До запуска приложения: восстановленная копия, в
# которой защиту сняли (злоумышленник или ошибочная миграция до копии),
# не должна принимать запросы. Каталог читает владелец схем
# (alveola-pg-owner) через port-forward к сервису главного экземпляра.
verify_isolation() {
    local port pf user pass rc=0
    [[ "${ISOLATION_CHECK:-1}" == "1" ]] || { log "проверка изоляции пропущена (ISOLATION_CHECK=0)"; return 0; }
    port="${ISOLATION_PORT:-15433}"
    user="$(k get secret alveola-pg-owner -o jsonpath='{.data.username}' | base64 -d)"
    pass="$(k get secret alveola-pg-owner -o jsonpath='{.data.password}' | base64 -d)"
    k port-forward "svc/${PG_CLUSTER}-rw" "${port}:5432" >/dev/null 2>&1 &
    pf=$!
    for _ in $(seq 1 30); do (exec 3<>"/dev/tcp/127.0.0.1/${port}") 2>/dev/null && break; sleep 1; done
    log "проверка защиты на уровне строк восстановленной базы (make verify-isolation)"
    ISOLATION_VERIFY_DSN="postgres://${user}:${pass}@127.0.0.1:${port}/alveola?sslmode=require" \
        make -s -C "$ROOT" verify-isolation || rc=$?
    kill "$pf" 2>/dev/null || true
    ((rc == 0)) || die "защита на уровне строк восстановленной базы нарушена: приложение не запускается (13-runbook.md, 4.42, шаг 6)"
}

# replay_deletions — повтор журнала уничтожений ключей сразу после запуска
# приложения: первая операция на восстановленной базе (R1.5.4).
replay_deletions() {
    local d
    d="$(kg get deployment -l "$APP_SELECTOR" -o name | head -1)"
    if [[ -z "$d" ]]; then
        log "приложение не установлено: повтор журнала уничтожений — сразу после helm upgrade --install, до открытия доступа:"
        log "  kubectl -n ${NS_GATEWAY} exec deploy/alveola -- /alveola data replay-deletions --operator ${RESTORE_OPERATOR}"
        return 0
    fi
    log "повтор журнала уничтожений ключей организаций (оператор ${RESTORE_OPERATOR})"
    kg exec "$d" -- /alveola data replay-deletions --operator "$RESTORE_OPERATOR"
}

cmd_restore() {
    local line name id stopped destroyed
    [[ "${RESTORE_OPERATOR:-}" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] ||
        die "RESTORE_OPERATOR: идентификатор учётной записи оператора восстановления (UUID)"
    line="$(last_pg_backup)"
    app_stop
    restore_postgres
    if [[ "$RESTORE_SCOPE" == "all" ]]; then
        restore_clickhouse
    else
        log "ClickHouse не восстанавливается (RESTORE_SCOPE=postgres)"
    fi
    verify_isolation
    if kubectl -n "$NS_IDENTITY" get deployment/keycloak >/dev/null 2>&1; then
        log "перезапуск Keycloak: соединения с базой keycloak — к восстановленному кластеру"
        kubectl -n "$NS_IDENTITY" rollout restart deployment/keycloak >/dev/null
        kubectl -n "$NS_IDENTITY" rollout status deployment/keycloak --timeout=10m
    else
        log "Keycloak не установлен: перезапуск не нужен (install.sh поставит его на восстановленную базу)"
    fi
    app_start
    replay_deletions
    destroyed="$(state_get destroyedAt)"
    if [[ "$RESTORE_TARGET" == "backup" && -n "$line" && -n "$destroyed" ]]; then
        # Учебное восстановление на момент копии: всё, что записано после
        # неё, потеряно — это и есть фактическая точка восстановления R0.
        IFS=$'\t' read -r name id stopped <<<"$line"
        log "точка восстановления PostgreSQL: копия ${id} от ${stopped}; до уничтожения (${destroyed}) прошло $(human $(($(epoch "$destroyed") - $(epoch "$stopped")))) — RPO не больше суток при суточной копии"
    fi
    if [[ "$RESTORE_TARGET" == "time" ]]; then
        log "точка восстановления PostgreSQL: ${RESTORE_TIME} (архив журнала предзаписи)${destroyed:+; хранилища уничтожены ${destroyed}}"
    fi
    log "восстановлено; если копия старше последнего выката с миграциями — выкатить текущий образ ещё раз (хук миграций догонит схему)"
}

case "${1:-}" in
    status) cmd_status ;;
    backup) cmd_backup ;;
    archive-now) cmd_archive_now ;;
    destroy) cmd_destroy ;;
    restore) cmd_restore ;;
    *) awk 'NR > 2 && /^set -euo/ { exit } NR > 2 { sub(/^# ?/, ""); print }' "$0" >&2; exit 2 ;;
esac
