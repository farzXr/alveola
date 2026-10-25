#!/bin/sh
#
# Суточная копия ClickHouse (R0.10.4; по шардам — R2.1.3): заказывает у
# clickhouse-backup первой реплики каждого шарда (контейнер в поде
# ClickHouse, clickhouse.yaml, сервер REST API на 7171) операцию
# create_remote — снимок таблиц шарда и выгрузку в каталог шарда бакета
# копий (clickhouse/shard-<N>) — и ждёт завершения всех. Задание
# завершается ошибкой, если копия хотя бы одного шарда не выгружена: отказ
# виден в состоянии CronJob и в AL-BACKUP-AGE (T-75: незамеченный провал
# копирования). Копии шардов называются одинаково — восстановление
# (restore.sh) берёт одноимённые копии всех шардов.
#
# Выполняется заданием clickhouse-backup (backup.yaml) в образе curl; тот
# же скрипт — для копии по требованию:
#   kubectl -n data create job --from=cronjob/clickhouse-backup <имя>
#
# Переменные:
#   CH_BACKUP_URLS    адреса REST API clickhouse-backup первых реплик шардов
#                     через пробел (по умолчанию — шарды 0 и 1 кластера
#                     alveola); CH_BACKUP_URL — один адрес (R0–R1)
#   BACKUP_NAME       имя копии (по умолчанию daily-<время UTC>)
#   BACKUP_TIMEOUT    предел ожидания, с (по умолчанию 3600)

set -eu

urls="${CH_BACKUP_URLS:-${CH_BACKUP_URL:-http://chi-alveola-alveola-0-0:7171 http://chi-alveola-alveola-1-0:7171}}"
name="${BACKUP_NAME:-daily-$(date -u +%Y%m%dT%H%M%SZ)}"
timeout="${BACKUP_TIMEOUT:-3600}"

# Операции асинхронные: ответ — идентификатор операции, состояние — по
# /backup/status?operationid=… Шарды копируются одновременно: каждый — со
# своего узла в свой каталог бакета.
ops=""
for api in $urls; do
    resp="$(curl -fsS --retry 5 --retry-connrefused -X POST "${api}/backup/create_remote?name=${name}")"
    echo "create_remote ${name} (${api}): ${resp}"
    id="$(printf '%s' "$resp" | sed -n 's/.*"operation_id":"\([^"]*\)".*/\1/p')"
    if [ -z "$id" ]; then
        echo "clickhouse-backup ${api} не принял операцию" >&2
        exit 1
    fi
    ops="${ops} ${api}|${id}"
done

waited=0
while [ "$waited" -lt "$timeout" ]; do
    pending=""
    for op in $ops; do
        api="${op%|*}"
        id="${op#*|}"
        status="$(curl -fsS "${api}/backup/status?operationid=${id}")"
        case "$status" in
            *'"status":"success"'*)
                echo "копия ${name} (${api}) выгружена: ${status}"
                ;;
            *'"status":"error"'*)
                echo "копия ${name} (${api}) не создана: ${status}" >&2
                exit 1
                ;;
            *)
                pending="${pending} ${op}"
                ;;
        esac
    done
    ops="$pending"
    if [ -z "$ops" ]; then
        echo "копия ${name} выгружена со всех шардов"
        exit 0
    fi
    sleep 10
    waited=$((waited + 10))
done
echo "копия ${name} не завершилась за ${timeout} с:${ops}" >&2
exit 1
