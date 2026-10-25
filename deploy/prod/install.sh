#!/usr/bin/env bash
#
# Пилотный prod (R0.10.5): хранилища, брокер, Keycloak, Ingress-контроллер
# Traefik и выпуск сертификатов Let's Encrypt (ClusterIssuer cert-manager)
# — тем же deploy/staging/install.sh, что staging, с манифестами
# deploy/prod и бакетом копий prod. Выполняет администратор с
# административным kubeconfig prod (R0.0.4, шаг 4); повторный запуск
# безопасен.
#
# Использование:
#   KUBECONFIG=~/.kube/alveola-prod.yaml \
#   STAGING_DEVICE_CIDRS=<сети пилотных площадок через запятую> \
#   BACKUP_S3_BUCKET=alveola-<суффикс>-backups-prod \
#   BACKUP_S3_ACCESS_KEY=<…> BACKUP_S3_SECRET_KEY=<…> \
#   SMTP_USERNAME=<…> SMTP_PASSWORD=<…> \
#   FIRMWARE_S3_ACCESS_KEY=<…> FIRMWARE_S3_SECRET_KEY=<…> \
#   FIRMWARE_SIGNING_KEYS=<sb-pub-0.pem и sb-pub-1.pem одним файлом> \
#   REGISTRY_URL=cr.selcloud.ru GITHUB_REPOSITORY=<владелец>/<репозиторий> \
#     deploy/prod/install.sh
#
# Переменные — как у deploy/staging/install.sh. STAGING_DEVICE_CIDRS
# (имя — с R0.3.9) в prod обязательна: слушатель устройств 8883 защищён
# mTLS (R1.1.4) и списком отзыва (R1.1.5), а сеть площадок — третья линия:
# сертификат, похищенный вместе с устройством, без неё работает из любой
# сети до отвязки устройства владельцем.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"

log() { printf '==> %s\n' "$*" >&2; }

: "${STAGING_DEVICE_CIDRS:?в prod слушатель устройств открывается только сетям пилотных площадок: STAGING_DEVICE_CIDRS}"
: "${BACKUP_S3_BUCKET:?BACKUP_S3_BUCKET — бакет копий prod (R0.0.4, шаг 8)}"

# Хранилища, брокер, Keycloak, копии, Traefik и ClusterIssuer — общий
# сценарий staging и prod.
BACKUP_ENV=prod MANIFESTS="$ROOT/deploy/prod" "$ROOT/deploy/staging/install.sh"

log "внешний адрес Traefik (DNS api.alveola.ru и auth.alveola.ru — на него):"
kubectl -n traefik get service traefik -o jsonpath='{.status.loadBalancer.ingress[0].ip}{"\n"}'
