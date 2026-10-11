#!/usr/bin/env bash
#
# Удаление неактуальных версий объектов бакета копий старше срока хранения
# (R0.10.4; M-73: копии живут не дольше 35 дней).
#
# В бакете с версионированием (prod, R0.0.4, шаг 8) удаление объекта —
# barman-cloud по окну восстановления, clickhouse-backup по числу копий —
# только добавляет метку удаления, а сами данные остаются неактуальной
# версией и хранятся (и оплачиваются) бессрочно: правило «время жизни
# объектов» Selectel версии не удаляет. Скрипт удаляет:
#   1) неактуальные версии, созданные раньше срока: Object Lock (Compliance,
#      35 дней) к этому моменту их уже не держит;
#   2) метки удаления старше срока, если под ними не осталось версий:
#      метку над живой версией удалять нельзя — она «воскресила» бы
#      удалённую копию.
# Актуальные версии не трогаются никогда: что хранить, решают barman и
# clickhouse-backup. В бакете без версионирования (staging) делать нечего.
#
# Выполняется заданием backup-prune (backup.yaml) в образе amazon/aws-cli.
#
# Переменные (ConfigMap backup-config и Secret backup-s3):
#   BACKUP_S3_BUCKET, BACKUP_S3_ENDPOINT, BACKUP_S3_REGION
#   AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY
#   BACKUP_PRUNE_DAYS  срок, дней (35)

set -euo pipefail

: "${BACKUP_S3_BUCKET:?}" "${BACKUP_S3_ENDPOINT:?}" "${BACKUP_S3_REGION:?}"
days="${BACKUP_PRUNE_DAYS:-35}"
bucket="$BACKUP_S3_BUCKET"
# Граница — без долей секунды и пояса: LastModified сравнивается как строка
# ISO 8601 по первым 19 символам (оба значения — UTC).
cutoff="$(date -u -d "${days} days ago" +%Y-%m-%dT%H:%M:%S)"

s3api() { aws --endpoint-url "$BACKUP_S3_ENDPOINT" --region "$BACKUP_S3_REGION" s3api "$@"; }

versioning="$(s3api get-bucket-versioning --bucket "$bucket" --query Status --output text)"
if [[ "$versioning" != "Enabled" && "$versioning" != "Suspended" ]]; then
    echo "бакет ${bucket}: версионирование выключено — неактуальных версий нет"
    exit 0
fi

deleted=0
failed=0
remove() { # ключ, версия
    if s3api delete-object --bucket "$bucket" --key "$1" --version-id "$2" >/dev/null; then
        deleted=$((deleted + 1))
    else
        failed=$((failed + 1))
    fi
}

# 1. Неактуальные версии старше срока. Вывод text — строки «ключ<TAB>версия
# <TAB>время»; пустой перечень CLI печатает как None. Обратные кавычки в
# запросах — литералы JMESPath, а не подстановка оболочки.
# shellcheck disable=SC2016
while IFS=$'\t' read -r key version modified; do
    [[ -z "$key" || "$key" == "None" ]] && continue
    if [[ "${modified:0:19}" < "$cutoff" ]]; then
        remove "$key" "$version"
    fi
done < <(s3api list-object-versions --bucket "$bucket" \
    --query 'Versions[?IsLatest==`false`].[Key,VersionId,LastModified]' --output text)

# 2. Метки удаления старше срока: неактуальная — удаляется всегда (под ней
# есть более новая версия, состояние объекта не меняется); актуальная —
# только если других версий ключа не осталось.
while IFS=$'\t' read -r key version latest modified; do
    [[ -z "$key" || "$key" == "None" ]] && continue
    [[ "${modified:0:19}" < "$cutoff" ]] || continue
    if [[ "$latest" == "True" ]]; then
        left="$(s3api list-object-versions --bucket "$bucket" --prefix "$key" \
            --query "length(Versions[?Key=='${key}'] || \`[]\`)" --output text)"
        [[ "$left" == "0" ]] || continue
    fi
    remove "$key" "$version"
done < <(s3api list-object-versions --bucket "$bucket" \
    --query 'DeleteMarkers[].[Key,VersionId,IsLatest,LastModified]' --output text)

echo "бакет ${bucket}: удалено версий и меток старше ${days} дн. (${cutoff}Z): ${deleted}, отказов: ${failed}"
[[ "$failed" -eq 0 ]]
