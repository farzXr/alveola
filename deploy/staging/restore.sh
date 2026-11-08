#!/usr/bin/env bash
#
# Резервные копии и восстановление PostgreSQL и ClickHouse (R0.10.4;
# 13-runbook.md, плейбук «Восстановление из резервной копии»): состояние
# копий и точки восстановления, копия по требованию, восстановление
# кластера CloudNativePG и кластера ClickHouse из бакета копий, с R1.8.2 —
# PostgreSQL на момент времени по архиву журнала предзаписи (RPO ≤ 1 ч) и
# проверка защиты на уровне строк восстановленной базы до запуска
# приложения, с R2.1.3 — кластер ClickHouse из 2 шардов × 2 реплики с
# Keeper (копия и восстановление по шардам) и повтор показаний после
# копии (RPO ≤ 15 мин, 12-deployment-plan.md, раздел 4.1), с R2.1.4 —
# OpenBao (ключи организаций и секреты окружения) из снимка raft (каждые 5
# минут, RESTORE_SCOPE=openbao); для учебного
# восстановления — уничтожение хранилищ staging. Выполняет администратор кластера с административным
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
#             сверки с офлайн-копией; с R2.1.4 — последний снимок OpenBao
#             (код выхода 1, если старше 15 минут — три пропуска подряд)
#   backup    копия по требованию (то же, что суточная; RESTORE_SCOPE;
#             clickhouse — только ClickHouse)
#   archive-now
#             закрыть текущий файл журнала предзаписи и дождаться его
#             архивации (pg_switch_wal): всё зафиксированное до вызова — в
#             бакете; учение восстановления на момент времени (R1.8.2)
#   destroy   учебное уничтожение: кластер alveola-pg и кластер ClickHouse
#             с Keeper (RESTORE_SCOPE=postgres — только PostgreSQL,
#             clickhouse — только ClickHouse) вместе с томами.
#             Только BACKUP_ENV=staging (ConfigMap backup-config) и только
#             с DRILL_CONFIRM=data (пространство имён хранилищ)
#   restore   восстановление из копий: приложение останавливается, кластер
#             PostgreSQL создаётся из бакета (bootstrap.recovery), Keeper и
#             кластер ClickHouse — заново, данные — clickhouse-backup
#             restore_remote по шардам (схема ON CLUSTER — с первого шарда)
#             и повтор показаний после копии из ingestion.outbox (alveola
#             data replay-telemetry заданием из шаблона пода приложения, до
#             его запуска; RESTORE_SCOPE=all или clickhouse); затем проверка защиты на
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
#                   времени не восстанавливается — только суточной копией
#                   с повтором показаний, и при логической ошибке в
#                   PostgreSQL его не трогают; clickhouse — только
#                   ClickHouse (R2.1.3: потеря кластера ClickHouse при
#                   исправном PostgreSQL — копия и повтор показаний после
#                   неё, 12-deployment-plan.md, раздел 4.1); openbao —
#                   только OpenBao (R2.1.4; 13-runbook.md, 4.45): снимок
#                   raft — последний (RESTORE_TARGET=latest) или последний
#                   не позже RESTORE_TIME (time); приложение
#                   останавливается, после запуска — повтор журнала
#                   уничтожений (ключ, уничтоженный после снимка, снимок
#                   вернул). Ключи, созданные после снимка, теряются вместе
#                   с данными, зашифрованными ими (RPO 5 мин, R2.0.1).
#                   В all не входит: восстановление PostgreSQL на момент
#                   времени не должно откатывать ключи организаций
#   OPENBAO_INIT_FILE  для RESTORE_SCOPE=openbao — вывод инициализации
#                   OpenBao с корневым токеном (install.sh; по умолчанию
#                   ~/alveola-ops/openbao-init-<BACKUP_ENV>.json). После
#                   восстановления действуют токены из снимка: в новом
#                   кластере — корневой токен исходного
#   ISOLATION_CHECK 1 (по умолчанию) — до запуска приложения проверить
#                   защиту на уровне строк восстановленной базы запросами
#                   шага 5 набора изоляции (make verify-isolation через
#                   port-forward, нужен Go; 12-deployment-plan.md, раздел 6,
#                   шаг 9); 0 — пропустить (только если проверка выполнена
#                   вручную)
#   PG_BACKUP_ID    копия PostgreSQL (status.backupId объекта Backup) для
#                   RESTORE_TARGET=backup; по умолчанию — последняя
#   CH_BACKUP       имя копии ClickHouse; по умолчанию — последняя (копии
#                   шардов одноимённы: задание clickhouse-backup)
#   REPLAY_MARGIN   запас повтора показаний, с (по умолчанию 3600): повтор
#                   — с момента копии (CreationDate clickhouse-backup,
#                   ранний из шардов) минус запас. Копия снимается
#                   несколько секунд или минут, и показание, подтверждённое
#                   во время снятия, может в неё не попасть; лишний повтор
#                   безвреден (вставки идемпотентны, агрегаты
#                   пересчитываются)
#   REPLAY_TIMEOUT  предел ожидания повтора показаний, с (по умолчанию 3600)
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
case "$RESTORE_SCOPE" in all|postgres|clickhouse|openbao) ;; *) echo "RESTORE_SCOPE: all, postgres, clickhouse или openbao" >&2; exit 2 ;; esac
NS_PLATFORM=platform-services
NS_SCHEDULER=scheduler
PG_CLUSTER="alveola-pg"
CHI="alveola"
CHK="alveola"
PLUGIN="barman-cloud.cloudnative-pg.io"
STATE="restore-state"
# Поды процесса serve чарта: Deployment alveola (dev, CI) либо Rollout
# alveola (prod, R2.5.7; до него — слоты alveola-blue/alveola-green).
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

# ch_pod — под первой реплики шарда $1 кластера alveola (имена оператора
# Altinity: chi-<CHI>-<кластер>-<шард>-<реплика>-0). Копия шарда
# снимается и восстанавливается с неё.
ch_pod() { echo "chi-${CHI}-alveola-$1-0-0"; }

# ch_shards — номера шардов по описанию кластера окружения.
ch_shards() {
    local n
    n="$(manifest ClickHouseInstallation | awk '$1 == "shardsCount:" { print $2; exit }')"
    seq 0 $((${n:-1} - 1))
}

# Перечень копий ClickHouse шарда $1 (по умолчанию 0) в бакете: строки
# «имя дата время …» по возрастанию времени.
ch_remote() { k exec "$(ch_pod "${1:-0}")" -c clickhouse-backup -- clickhouse-backup list remote 2>/dev/null; }

# ch_created — момент копии $2 шарда $1 (CreationDate, RFC 3339 UTC).
ch_created() {
    k exec "$(ch_pod "$1")" -c clickhouse-backup -- clickhouse-backup list remote --format json 2>/dev/null |
        python3 -c 'import json, sys
for b in json.load(sys.stdin):
    if b["BackupName"] == sys.argv[1]:
        print(b["CreationDate"])' "$2"
}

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
    local s
    for s in $(ch_shards); do
        echo "ClickHouse, шард ${s}, копии в бакете:"
        ch_remote "$s" | sed 's/^/  /'
    done
    cron="$(k get cronjob clickhouse-backup -o jsonpath='{.status.lastSuccessfulTime}')"
    if [[ -z "$cron" ]]; then
        echo "  задание clickhouse-backup ещё ни разу не завершилось успешно"
        rc=1
    else
        age=$(($(now) - $(epoch "$cron")))
        echo "  последняя суточная копия ${cron}, возраст $(human "$age")"
        ((age <= DAY)) || { echo "  RPO 24 ч нарушен: копии ClickHouse больше суток"; rc=1; }
    fi
    # Снимок OpenBao (R2.1.4): задание каждые 5 минут, RPO 5 мин (R2.0.1).
    cron="$(kubectl -n "$NS_PLATFORM" get cronjob openbao-snapshot -o jsonpath='{.status.lastSuccessfulTime}' 2>/dev/null || true)"
    if [[ -z "$cron" ]]; then
        echo "OpenBao: задание openbao-snapshot ещё ни разу не завершилось успешно"
        rc=1
    else
        age=$(($(now) - $(epoch "$cron")))
        echo "OpenBao: последний снимок ${cron}, возраст $((age / 60)) мин"
        ((age <= 900)) || { echo "  RPO 5 мин нарушен: снимка OpenBao нет больше 15 минут"; rc=1; }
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
    # Без ClickHouse (RESTORE_SCOPE=postgres) — только Backup PostgreSQL,
    # без PostgreSQL (clickhouse) — только задание копии ClickHouse.
    if [[ "$RESTORE_SCOPE" != "clickhouse" ]]; then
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
    fi
    if [[ "$RESTORE_SCOPE" != "postgres" ]]; then
        log "ClickHouse: задание ${job} (из CronJob clickhouse-backup)"
        k create job --from=cronjob/clickhouse-backup "$job" >/dev/null
    fi
    if [[ "$RESTORE_SCOPE" != "clickhouse" ]]; then
        k wait "backups.postgresql.cnpg.io/${pg}" --for=jsonpath='{.status.phase}'=completed --timeout=30m >/dev/null
        log "PostgreSQL: копия $(k get "backups.postgresql.cnpg.io/${pg}" -o jsonpath='{.status.backupId}') завершена $(k get "backups.postgresql.cnpg.io/${pg}" -o jsonpath='{.status.stoppedAt}')"
    fi
    if [[ "$RESTORE_SCOPE" != "postgres" ]]; then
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
    if [[ "$RESTORE_SCOPE" != "clickhouse" ]]; then
    log "удаление кластера ${PG_CLUSTER} (тома удаляет оператор)"
    k delete "clusters.postgresql.cnpg.io/${PG_CLUSTER}" --wait=false
    # Поды экземпляров — принудительно, как при потере узла: вместе с
    # кластером удаляются и права менеджера экземпляра на API, и штатная
    # остановка ждёт архивации последнего журнала до 30 минут
    # (stopDelay), которую плагин без доступа к секретам уже не выполнит.
    k delete pod -l "cnpg.io/cluster=${PG_CLUSTER}" --grace-period=0 --force 2>/dev/null || true
    k wait "clusters.postgresql.cnpg.io/${PG_CLUSTER}" --for=delete --timeout=5m 2>/dev/null || true
    k wait pvc -l "cnpg.io/cluster=${PG_CLUSTER}" --for=delete --timeout=5m 2>/dev/null || true
    else
        log "PostgreSQL не уничтожается (RESTORE_SCOPE=clickhouse)"
    fi
    if [[ "$RESTORE_SCOPE" != "postgres" ]]; then
        # Keeper — вместе с кластером: метаданные реплицируемых таблиц в нём
        # без томов узлов указывали бы на несуществующие части, и
        # восстановление схемы отказало бы («реплика уже существует»).
        log "удаление кластера ClickHouse ${CHI} и Keeper ${CHK} вместе с томами"
        k delete "clickhouseinstallations.clickhouse.altinity.com/${CHI}" --wait=true
        k delete pvc -l "clickhouse.altinity.com/chi=${CHI}" --wait=true
        k delete "clickhousekeeperinstallations.clickhouse-keeper.altinity.com/${CHK}" --wait=true
        k delete pvc -l "clickhouse-keeper.altinity.com/chk=${CHK}" --wait=true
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

# app_workloads — Deployment и Rollout процесса serve (CRD Rollout может не
# быть: dev, учебный кластер).
app_workloads() {
    kg get deployment -l "$APP_SELECTOR" -o name
    kg get rollout.argoproj.io -l "$APP_SELECTOR" -o name 2>/dev/null || true
}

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
    for d in $(app_workloads); do
        # Прерванное восстановление (отказ шага после app_stop) оставило
        # аннотацию с числом реплик до него, а Deployment — в нуле: повтор
        # её не перезаписывает, иначе app_start вернул бы ноль.
        replicas="$(kg get "$d" -o jsonpath='{.metadata.annotations.alveola\.ru/replicas-before-restore}')"
        if [[ -z "$replicas" ]]; then
            replicas="$(kg get "$d" -o jsonpath='{.spec.replicas}')"
            kg annotate "$d" "alveola.ru/replicas-before-restore=${replicas}" >/dev/null
        fi
        log "остановка ${d} (было реплик: ${replicas})"
        kg scale "$d" --replicas=0 >/dev/null
    done
}

app_start() {
    local d replicas automated
    for d in $(app_workloads); do
        replicas="$(kg get "$d" -o jsonpath='{.metadata.annotations.alveola\.ru/replicas-before-restore}')"
        [[ -n "$replicas" ]] || continue
        log "запуск ${d}: реплик ${replicas}"
        kg scale "$d" --replicas="$replicas" >/dev/null
        kg annotate "$d" "alveola.ru/replicas-before-restore-" >/dev/null
        if ((replicas > 0)) && [[ "$d" == rollout.argoproj.io/* ]]; then
            kg wait "$d" --for=jsonpath='{.status.phase}'=Healthy --timeout=10m
        elif ((replicas > 0)); then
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

# chi_wait — ожидание статуса Completed объекта оператора Altinity $1.
chi_wait() {
    local status=""
    for _ in $(seq 1 180); do
        status="$(k get "$1" -o jsonpath='{.status.status}' 2>/dev/null || true)"
        [[ "$status" == "Completed" ]] && return 0
        sleep 5
    done
    die "${1} не готов: ${status:-нет статуса}"
}

# ch_hosts_wait — ожидание, пока каждый узел кластера видит в remote_servers
# все узлы описания (шардов × реплик). Оператор Altinity дописывает узлы
# в конфигурацию по мере их создания, а сервер перечитывает её через
# секунды: готовность подов этого не гарантирует. Запрос ON CLUSTER,
# выполненный раньше, достаётся только уже известным узлам — так
# восстановление схемы (ON CLUSTER) оставляло вторые реплики без базы.
ch_hosts_wait() {
    local want n p ok
    want=$(($(manifest ClickHouseInstallation | awk '$1 == "shardsCount:" { print $2; exit }') *
        $(manifest ClickHouseInstallation | awk '$1 == "replicasCount:" { print $2; exit }')))
    for _ in $(seq 1 120); do
        ok=1
        for p in $(k get pod -l "clickhouse.altinity.com/chi=${CHI}" -o name); do
            n="$(k exec "${p#pod/}" -c clickhouse -- clickhouse-client -q \
                "SELECT count() FROM system.clusters WHERE cluster = 'alveola'" 2>/dev/null || echo 0)"
            ((n == want)) || { ok=0; break; }
        done
        ((ok)) && return 0
        sleep 5
    done
    die "узлы кластера ClickHouse не видят всех ${want} узлов в remote_servers за 10 минут"
}

restore_clickhouse() {
    local name s at earliest=""
    log "ClickHouse: Keeper ${CHK} и кластер ${CHI} заново"
    manifest ClickHouseKeeperInstallation | k apply -f -
    chi_wait "clickhousekeeperinstallations.clickhouse-keeper.altinity.com/${CHK}"
    manifest ClickHouseInstallation | k apply -f -
    chi_wait "clickhouseinstallations.clickhouse.altinity.com/${CHI}"
    k wait pod -l "clickhouse.altinity.com/chi=${CHI}" --for=condition=Ready --timeout=10m
    ch_hosts_wait
    name="${CH_BACKUP:-$(ch_remote 0 | tail -1 | awk '{ print $1 }')}"
    [[ -n "$name" ]] || die "в бакете нет копий ClickHouse"
    for s in $(ch_shards); do
        at="$(ch_created "$s" "$name")"
        [[ -n "$at" ]] || die "у шарда ${s} нет копии ${name}: копия неполна, восстановление по ней потеряло бы данные шарда"
        [[ -z "$earliest" || "$at" < "$earliest" ]] && earliest="$at"
    done
    # Первый шард — схема ON CLUSTER на всех узлах (RESTORE_SCHEMA_ON_CLUSTER
    # контейнера clickhouse-backup) и данные шарда; остальные — только
    # данные (--data). Вторые реплики получают части репликацией.
    for s in $(ch_shards); do
        if ((s == 0)); then
            log "ClickHouse: restore_remote ${name} — схема на кластере, данные шарда 0"
            k exec "$(ch_pod 0)" -c clickhouse-backup -- clickhouse-backup restore_remote "$name"
        else
            log "ClickHouse: restore_remote --data ${name} — данные шарда ${s}"
            k exec "$(ch_pod "$s")" -c clickhouse-backup -- clickhouse-backup restore_remote --data "$name"
        fi
    done
    state_set chBackup "$name"
    state_set chBackupAt "$earliest"
}

# replay_telemetry — повтор показаний, записанных после копии ClickHouse
# (R2.1.3; 12-deployment-plan.md, раздел 4.1; TC-RPO-01): alveola data
# replay-telemetry повторяет из ingestion.outbox (7 суток) события,
# запись которых приёмник ClickHouse подтвердил после копии, и
# пересчитывает агрегаты затронутых месяцев. До запуска приложения —
# заданием из шаблона пода его Deployment (тот же образ, конфигурация и
# секреты, метки сетевых политик): при работающем приёме показание,
# записанное между пересчётом агрегатов и заменой партиции, в агрегаты не
# попало бы.
replay_telemetry() {
    local at margin from since d job state=""
    at="$(state_get chBackupAt)"
    [[ -n "$at" ]] || die "момент копии ClickHouse неизвестен (restore-state.chBackupAt)"
    margin="${REPLAY_MARGIN:-3600}"
    from=$(($(epoch "$at") - margin))
    since="$(date -u -d "@${from}" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -r "$from" +%Y-%m-%dT%H:%M:%SZ)"
    d="$(app_workloads | head -1)"
    if [[ -z "$d" ]]; then
        log "приложение не установлено: повтор показаний — после helm upgrade --install, до открытия доступа:"
        log "  kubectl -n ${NS_GATEWAY} exec svc/alveola -c alveola -- /alveola data replay-telemetry --since ${since}"
        return 0
    fi
    job="alveola-replay-telemetry-$(date -u +%Y%m%d%H%M%S)"
    log "повтор показаний в ClickHouse с ${since} (копия ${at} минус ${margin} с): задание ${job} из шаблона ${d}"
    # Задание, а не голый под: повторы — перезапуском контейнера в том же
    # поде (как у задачи миграций чарта): соединения нового пода
    # отвергаются, пока сетевой плагин не применил к его адресу
    # разрешающую политику (на стенде — «connection refused» в первые
    # секунды).
    kg get "$d" -o json | python3 -c '
import json, sys
name, since = sys.argv[1], sys.argv[2]
t = json.load(sys.stdin)["spec"]["template"]
spec = t["spec"]
# Метки выпуска — для сетевых политик (доступ к PostgreSQL и ClickHouse);
# без component=server: сервисы приложения под не выбирают.
labels = {k: v for k, v in t["metadata"].get("labels", {}).items()
          if k in ("app.kubernetes.io/name", "app.kubernetes.io/instance")}
labels["app.kubernetes.io/component"] = "replay-telemetry"
c = next(c for c in spec["containers"] if c["name"] == "alveola")
for k in ("livenessProbe", "readinessProbe", "startupProbe", "ports", "lifecycle"):
    c.pop(k, None)
c["args"] = ["data", "replay-telemetry", "--since", since]
spec["containers"] = [c]
spec["restartPolicy"] = "OnFailure"
for k in ("topologySpreadConstraints", "affinity"):
    spec.pop(k, None)
print(json.dumps({"apiVersion": "batch/v1", "kind": "Job",
                  "metadata": {"name": name, "labels": labels},
                  "spec": {"backoffLimit": 3, "template": {"metadata": {"labels": labels}, "spec": spec}}}))
' "$job" "$since" | kg apply -f - >/dev/null
    for _ in $(seq 1 $((${REPLAY_TIMEOUT:-3600} / 5))); do
        state="$(kg get job "$job" -o jsonpath='{.status.succeeded}/{.status.failed}' 2>/dev/null || true)"
        [[ "$state" == 1/* ]] && { state=Complete; break; }
        [[ "$(kg get job "$job" -o jsonpath='{.status.conditions[?(@.type=="Failed")].status}' 2>/dev/null)" == "True" ]] && { state=Failed; break; }
        sleep 5
    done
    kg logs "job/${job}" >&2 || true
    kg delete job "$job" --cascade=foreground --wait=false >/dev/null
    [[ "$state" == "Complete" ]] ||
        die "повтор показаний не завершён (${state:-нет состояния}): приложение не запускается, повтор — снова (13-runbook.md, 4.42)"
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
# приложения: первая операция на восстановленной базе (R1.5.4). С R2.5.6
# подкоманда — у сервиса scheduler (под Rollout, Service нет); монолит —
# там, где сервиса ещё нет (prod до выката сервисов).
replay_deletions() {
    local d
    d="$(kubectl -n "$NS_SCHEDULER" get pod -l app.kubernetes.io/name=scheduler \
        --field-selector=status.phase=Running -o name 2>/dev/null | head -1)"
    if [[ -n "$d" ]]; then
        log "повтор журнала уничтожений ключей организаций (оператор ${RESTORE_OPERATOR}, сервис scheduler)"
        kubectl -n "$NS_SCHEDULER" exec "$d" -c scheduler -- /service data replay-deletions --operator "$RESTORE_OPERATOR"
        return 0
    fi
    d="$(kg get pod -l "$APP_SELECTOR" --field-selector=status.phase=Running -o name | head -1)"
    if [[ -z "$d" ]]; then
        log "приложение не запущено: повтор журнала уничтожений — сразу после helm upgrade --install, до открытия доступа:"
        log "  kubectl -n ${NS_GATEWAY} exec svc/alveola -c alveola -- /alveola data replay-deletions --operator ${RESTORE_OPERATOR}"
        return 0
    fi
    log "повтор журнала уничтожений ключей организаций (оператор ${RESTORE_OPERATOR})"
    kg exec "$d" -- /alveola data replay-deletions --operator "$RESTORE_OPERATOR"
}

# --- OpenBao (R2.1.4) --------------------------------------------------------
# bao_fetch — под выгрузки снимков: aws-cli с ключом и параметрами бакета
# задания openbao-snapshot (метка — та же: его сетевая политика исходящих).
bao_fetch() {
    kubectl -n "$NS_PLATFORM" delete pod openbao-restore-fetch --ignore-not-found --wait=true >/dev/null
    kubectl -n "$NS_PLATFORM" apply -f - >/dev/null <<'YAML'
apiVersion: v1
kind: Pod
metadata:
  name: openbao-restore-fetch
  labels:
    app.kubernetes.io/name: openbao-snapshot
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  enableServiceLinks: false
  securityContext:
    runAsNonRoot: true
    runAsUser: 65532
    runAsGroup: 65532
    seccompProfile: {type: RuntimeDefault}
  containers:
    - name: fetch
      image: amazon/aws-cli:2.37.9
      command: ["sleep", "3600"]
      env:
        - {name: HOME, value: /tmp}
        - {name: AWS_REQUEST_CHECKSUM_CALCULATION, value: when_required}
        - {name: AWS_RESPONSE_CHECKSUM_VALIDATION, value: when_required}
        - name: AWS_ACCESS_KEY_ID
          valueFrom: {secretKeyRef: {name: backup-s3, key: ACCESS_KEY_ID}}
        - name: AWS_SECRET_ACCESS_KEY
          valueFrom: {secretKeyRef: {name: backup-s3, key: ACCESS_SECRET_KEY}}
      envFrom:
        - configMapRef: {name: backup-config}
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities: {drop: ["ALL"]}
      volumeMounts:
        - {name: tmp, mountPath: /tmp}
  volumes:
    - name: tmp
      emptyDir: {}
YAML
    kubectl -n "$NS_PLATFORM" wait pod openbao-restore-fetch --for=condition=Ready --timeout=300s >/dev/null
}
bao_aws() {
    # shellcheck disable=SC2016
    kubectl -n "$NS_PLATFORM" exec openbao-restore-fetch -- sh -c \
        'exec aws --endpoint-url "$BACKUP_S3_ENDPOINT" --region "$BACKUP_S3_REGION" "$@"' aws "$@"
}
# bao_active — под главного узла raft OpenBao.
bao_active() {
    local p
    for p in $(kubectl -n "$NS_PLATFORM" get pod -l app.kubernetes.io/name=openbao -o name); do
        if kubectl -n "$NS_PLATFORM" exec "${p#pod/}" -c openbao -- bao status -format=json 2>/dev/null |
            python3 -c 'import json, sys; sys.exit(0 if json.load(sys.stdin).get("is_self") else 1)'; then
            echo "${p#pod/}"
            return 0
        fi
    done
    return 1
}

restore_openbao() {
    local init key keys cutoff tmp active bucket
    init="${OPENBAO_INIT_FILE:-$HOME/alveola-ops/openbao-init-$(kubectl -n "$NS_PLATFORM" get configmap backup-config -o jsonpath='{.data.BACKUP_ENV}').json}"
    [[ -s "$init" ]] || die "OPENBAO_INIT_FILE: нет ${init} — корневой токен OpenBao (вывод инициализации, install.sh)"
    bao_fetch
    bucket="$(kubectl -n "$NS_PLATFORM" get configmap backup-config -o jsonpath='{.data.BACKUP_S3_BUCKET}')"
    keys="$(bao_aws s3api list-objects-v2 --bucket "$bucket" --prefix openbao/ --query 'Contents[].Key' --output text | tr '\t' '\n' | grep '\.snap$' | sort)"
    case "$RESTORE_TARGET" in
        latest|backup) key="$(tail -1 <<<"$keys")" ;;
        time)
            [[ -n "${RESTORE_TIME:-}" ]] || die "RESTORE_TIME обязателен при RESTORE_TARGET=time"
            # Ключ снимка — openbao/ГГГГ/ММ/ДД/ЧЧММСС.snap (UTC): сравнение строк.
            cutoff="openbao/$(date -u -d "@$(epoch "$RESTORE_TIME")" +%Y/%m/%d/%H%M%S 2>/dev/null ||
                date -u -r "$(epoch "$RESTORE_TIME")" +%Y/%m/%d/%H%M%S).snap"
            key="$(awk -v c="$cutoff" '$0 <= c' <<<"$keys" | tail -1)"
            ;;
        *) die "RESTORE_TARGET: latest, backup или time" ;;
    esac
    [[ -n "$key" ]] || die "снимков OpenBao в s3://${bucket}/openbao/ нет${cutoff:+ не позже ${cutoff}}"
    log "OpenBao: снимок s3://${bucket}/${key}"
    tmp="$(mktemp)"
    bao_aws s3 cp --no-progress "s3://${bucket}/${key}" /tmp/openbao.snap >/dev/null
    kubectl -n "$NS_PLATFORM" exec openbao-restore-fetch -- cat /tmp/openbao.snap > "$tmp"
    kubectl -n "$NS_PLATFORM" delete pod openbao-restore-fetch --wait=false >/dev/null
    [[ -s "$tmp" ]] || { rm -f "$tmp"; die "снимок не выгружен"; }
    active="$(bao_active)" || { rm -f "$tmp"; die "нет главного узла OpenBao (bao status)"; }
    log "OpenBao: восстановление снимка ($(wc -c < "$tmp" | tr -d ' ') байт) через ${active}"
    { python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["root_token"])' "$init"; cat "$tmp"; } |
        kubectl -n "$NS_PLATFORM" exec -i "$active" -c openbao -- \
            sh -c 'read -r BAO_TOKEN; export BAO_TOKEN; exec bao operator raft snapshot restore -force /dev/stdin'
    rm -f "$tmp"
    kubectl -n "$NS_PLATFORM" wait pod -l app.kubernetes.io/name=openbao --for=condition=Ready --timeout=300s >/dev/null
    state_set openbaoSnapshot "$key"
    log "OpenBao восстановлен на ${key#openbao/}; действуют токены снимка"
}

cmd_restore() {
    local line name id stopped destroyed
    [[ "${RESTORE_OPERATOR:-}" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] ||
        die "RESTORE_OPERATOR: идентификатор учётной записи оператора восстановления (UUID)"
    line="$(last_pg_backup)"
    app_stop
    if [[ "$RESTORE_SCOPE" == "openbao" ]]; then
        restore_openbao
        app_start
        replay_deletions
        return 0
    fi
    if [[ "$RESTORE_SCOPE" != "clickhouse" ]]; then
        restore_postgres
    else
        log "PostgreSQL не восстанавливается (RESTORE_SCOPE=clickhouse)"
    fi
    if [[ "$RESTORE_SCOPE" != "postgres" ]]; then
        restore_clickhouse
        replay_telemetry
    else
        log "ClickHouse не восстанавливается (RESTORE_SCOPE=postgres)"
    fi
    if [[ "$RESTORE_SCOPE" != "clickhouse" ]]; then
    verify_isolation
    if kubectl -n "$NS_IDENTITY" get deployment/keycloak >/dev/null 2>&1; then
        log "перезапуск Keycloak: соединения с базой keycloak — к восстановленному кластеру"
        kubectl -n "$NS_IDENTITY" rollout restart deployment/keycloak >/dev/null
        kubectl -n "$NS_IDENTITY" rollout status deployment/keycloak --timeout=10m
    else
        log "Keycloak не установлен: перезапуск не нужен (install.sh поставит его на восстановленную базу)"
    fi
    fi
    app_start
    # И при восстановлении одного ClickHouse: копия, снятая до удаления
    # организации, вернула её показания — сага удаления исполняется заново.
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
