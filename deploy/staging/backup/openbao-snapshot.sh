#!/usr/bin/env bash
#
# Выгрузка снимка raft OpenBao в бакет копий (R2.1.4; R2.0.1, раздел 1.4:
# каждые 5 минут) и удаление снимков старше срока хранения (M-73: копии
# живут не дольше 35 дней).
#
# Снимок снимает контейнер инициализации задания openbao-snapshot
# (openbao.yaml) в SNAPSHOT_FILE. Ключ объекта —
# openbao/<ГГГГ>/<ММ>/<ДД>/<ЧЧММСС>.snap (UTC): лексикографический порядок
# ключей — порядок времени, restore.sh openbao берёт последний не позже
# точки восстановления.
#
# Удаление старых — раз в час (первый запуск часа): перечень объектов
# префикса за 35 дней — около 10 000 ключей. В бакете с версионированием
# удаление оставляет неактуальную версию; её убирает backup-prune
# (prune.sh) по тому же сроку.
#
# Переменные (ConfigMap backup-config и Secret backup-s3 — копии в
# platform-services, install.sh и external-secrets):
#   BACKUP_S3_BUCKET, BACKUP_S3_ENDPOINT, BACKUP_S3_REGION, BACKUP_S3_SSE
#   AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY
#   SNAPSHOT_FILE       файл снимка
#   SNAPSHOT_KEEP_DAYS  срок хранения, дней (35)

set -euo pipefail

: "${BACKUP_S3_BUCKET:?}" "${BACKUP_S3_ENDPOINT:?}" "${BACKUP_S3_REGION:?}" "${SNAPSHOT_FILE:?}"
days="${SNAPSHOT_KEEP_DAYS:-35}"
aws_() { aws --endpoint-url "$BACKUP_S3_ENDPOINT" --region "$BACKUP_S3_REGION" "$@"; }

[[ -s "$SNAPSHOT_FILE" ]] || { echo "снимок пуст: $SNAPSHOT_FILE" >&2; exit 1; }
key="openbao/$(date -u +%Y/%m/%d/%H%M%S).snap"
sse=()
if [[ -n "${BACKUP_S3_SSE:-}" ]]; then
    sse=(--sse "$BACKUP_S3_SSE")
fi
aws_ s3 cp --no-progress "${sse[@]}" "$SNAPSHOT_FILE" "s3://${BACKUP_S3_BUCKET}/${key}"
echo "снимок: s3://${BACKUP_S3_BUCKET}/${key} ($(wc -c < "$SNAPSHOT_FILE") байт)"

if [[ "$(date -u +%M)" -ge 5 ]]; then
    exit 0
fi
cutoff="$(date -u -d "${days} days ago" +%Y-%m-%dT%H:%M:%S)"
removed=0
# shellcheck disable=SC2016
while IFS=$'\t' read -r k modified; do
    [[ -z "$k" || "$k" == "None" ]] && continue
    if [[ "${modified:0:19}" < "$cutoff" ]]; then
        aws_ s3api delete-object --bucket "$BACKUP_S3_BUCKET" --key "$k" >/dev/null
        removed=$((removed + 1))
    fi
done < <(aws_ s3api list-objects-v2 --bucket "$BACKUP_S3_BUCKET" --prefix openbao/ \
    --query 'Contents[].[Key, LastModified]' --output text)
echo "снимков старше ${days} дней удалено: ${removed}"
