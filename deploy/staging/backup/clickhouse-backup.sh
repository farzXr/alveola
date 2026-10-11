#!/bin/sh
#
# Суточная копия ClickHouse (R0.10.4): заказывает у clickhouse-backup в поде
# ClickHouse (clickhouse.yaml, сервер REST API на 7171) операцию
# create_remote — снимок таблиц и выгрузку в бакет копий — и ждёт её
# завершения. Задание завершается ошибкой, если копия не выгружена: отказ
# виден в состоянии CronJob и в AL-BACKUP-AGE (T-75: незамеченный провал
# копирования).
#
# Выполняется заданием clickhouse-backup (backup.yaml) в образе curl; тот
# же скрипт — для копии по требованию:
#   kubectl -n alveola create job --from=cronjob/clickhouse-backup <имя>
#
# Переменные:
#   CH_BACKUP_URL     адрес REST API clickhouse-backup (сервис clickhouse-backup)
#   BACKUP_NAME       имя копии (по умолчанию daily-<время UTC>)
#   BACKUP_TIMEOUT    предел ожидания, с (по умолчанию 3600)

set -eu

api="${CH_BACKUP_URL:-http://clickhouse-backup:7171}"
name="${BACKUP_NAME:-daily-$(date -u +%Y%m%dT%H%M%SZ)}"
timeout="${BACKUP_TIMEOUT:-3600}"

# Операция асинхронная: ответ — идентификатор операции, состояние — по
# /backup/status?operationid=…
resp="$(curl -fsS --retry 5 --retry-connrefused -X POST "${api}/backup/create_remote?name=${name}")"
echo "create_remote ${name}: ${resp}"
id="$(printf '%s' "$resp" | sed -n 's/.*"operation_id":"\([^"]*\)".*/\1/p')"
if [ -z "$id" ]; then
    echo "clickhouse-backup не принял операцию" >&2
    exit 1
fi

waited=0
while [ "$waited" -lt "$timeout" ]; do
    status="$(curl -fsS "${api}/backup/status?operationid=${id}")"
    case "$status" in
        *'"status":"success"'*)
            echo "копия ${name} выгружена: ${status}"
            exit 0
            ;;
        *'"status":"error"'*)
            echo "копия ${name} не создана: ${status}" >&2
            exit 1
            ;;
    esac
    sleep 10
    waited=$((waited + 10))
done
echo "копия ${name} не завершилась за ${timeout} с" >&2
exit 1
