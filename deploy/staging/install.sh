#!/usr/bin/env bash
#
# Хранилища, брокер, SMTP-заглушка и Keycloak staging (R0.3.9, R0.4.1):
# операторы CloudNativePG и Altinity, секреты, ConfigMap брокера и
# областей Keycloak, манифесты deploy/staging. Выполняет администратор
# кластера с административным kubeconfig (R0.0.4, шаг 4) — у конвейера
# нет прав на CRD и кластерные ресурсы. Повторный запуск безопасен: существующие секреты
# не перезаписываются, манифесты применяются заново.
#
# Использование:
#   KUBECONFIG=~/.kube/alveola-staging.yaml \
#   STAGING_DEVICE_CIDRS=203.0.113.0/24 \
#     deploy/staging/install.sh
#
# Переменные:
#   NAMESPACE             пространство имён приложения (alveola, R0.0.4)
#   STAGING_DEVICE_CIDRS  сети тестовых устройств через запятую: только
#                         им открыт слушатель устройств 1883 (на R0 —
#                         без TLS); пусто — балансировщик без ограничения
#                         источников, с предупреждением
#   SKIP_OPERATORS=1      не ставить операторы (уже стоят)

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
NS="${NAMESPACE:-alveola}"
CNPG_VERSION="1.30.1"
ALTINITY_VERSION="0.27.4"

log() { printf '==> %s\n' "$*" >&2; }

kubectl get namespace "$NS" >/dev/null

# --- 1. Операторы (кластерные ресурсы) ---------------------------------
if [[ "${SKIP_OPERATORS:-}" != "1" ]]; then
    log "CloudNativePG $CNPG_VERSION"
    # server-side: объём CRD превышает предел аннотации client-side apply.
    kubectl apply --server-side --force-conflicts -f \
        "https://github.com/cloudnative-pg/cloudnative-pg/releases/download/v${CNPG_VERSION}/cnpg-${CNPG_VERSION}.yaml"
    kubectl -n cnpg-system rollout status deployment/cnpg-controller-manager --timeout=300s

    log "Altinity ClickHouse Operator $ALTINITY_VERSION"
    kubectl apply -f \
        "https://raw.githubusercontent.com/Altinity/clickhouse-operator/release-${ALTINITY_VERSION}/deploy/operator/clickhouse-operator-install-bundle.yaml"
    kubectl -n kube-system rollout status deployment/clickhouse-operator --timeout=300s
fi

# --- 2. Секреты ----------------------------------------------------------
# Пароли создаются здесь и в репозиторий не попадают. Существующий секрет
# не перезаписывается: смена пароля — отдельная процедура (13-runbook.md).
secret_exists() { kubectl -n "$NS" get secret "$1" >/dev/null 2>&1; }
secret_value() { kubectl -n "$NS" get secret "$1" -o "jsonpath={.data.$2}" | base64 -d; }
# ensure_key дописывает ключ в существующий секрет, если его там нет:
# задачи, вводящие новый раздел конфигурации (R0.4.2+), добавляют его
# приложению без пересоздания секрета (существующие значения не меняются).
ensure_key() {
    local secret="$1" key="$2" value="$3"
    if [[ -z "$(kubectl -n "$NS" get secret "$secret" -o "jsonpath={.data.${key}}")" ]]; then
        log "секрет $secret: ключ $key"
        kubectl -n "$NS" patch secret "$secret" --type merge \
            -p "{\"stringData\":{\"${key}\":\"${value}\"}}"
    fi
}
rand() { openssl rand -hex 24; }

if ! secret_exists alveola-pg-owner; then
    log "секрет alveola-pg-owner"
    kubectl -n "$NS" create secret generic alveola-pg-owner --type=kubernetes.io/basic-auth \
        --from-literal=username=alveola_owner --from-literal=password="$(rand)"
fi
if ! secret_exists alveola-pg-app; then
    log "секрет alveola-pg-app"
    kubectl -n "$NS" create secret generic alveola-pg-app --type=kubernetes.io/basic-auth \
        --from-literal=username=alveola --from-literal=password="$(rand)"
fi
if ! secret_exists alveola-ch; then
    log "секрет alveola-ch"
    kubectl -n "$NS" create secret generic alveola-ch --from-literal=password="$(rand)"
fi
if ! secret_exists redis; then
    log "секрет redis"
    kubectl -n "$NS" create secret generic redis --from-literal=password="$(rand)"
fi
if ! secret_exists emqx; then
    log "секрет emqx"
    tmp="$(mktemp)"
    trap 'rm -f "$tmp"' EXIT
    printf 'user_id,password,is_superuser\nalveola-ingestion,%s,false\n' "$(rand)" > "$tmp"
    kubectl -n "$NS" create secret generic emqx \
        --from-literal=node-cookie="$(rand)" \
        --from-literal=dashboard-password="$(rand)" \
        --from-literal=device-token-secret="$(rand)" \
        --from-file=auth-bootstrap.csv="$tmp"
fi

# Keycloak (R0.4.1): владелец базы keycloak, администратор области master
# (только первый запуск) и секреты клиентов областей (подстановки
# KC_*_CLIENT_SECRET, deploy/keycloak/README.md).
if ! secret_exists keycloak-db; then
    log "секрет keycloak-db"
    kubectl -n "$NS" create secret generic keycloak-db --type=kubernetes.io/basic-auth \
        --from-literal=username=keycloak --from-literal=password="$(rand)"
fi
if ! secret_exists keycloak-admin; then
    log "секрет keycloak-admin"
    kubectl -n "$NS" create secret generic keycloak-admin \
        --from-literal=username=admin --from-literal=password="$(rand)"
fi
if ! secret_exists keycloak-clients; then
    log "секрет keycloak-clients"
    kubectl -n "$NS" create secret generic keycloak-clients \
        --from-literal=bff="$(rand)" --from-literal=support="$(rand)" --from-literal=admin="$(rand)"
fi

# Секреты приложения собираются из секретов хранилищ: пароль задаётся в
# одном месте. TLS к PostgreSQL CloudNativePG включает сам (sslmode=require).
owner_pw="$(secret_value alveola-pg-owner password)"
app_pw="$(secret_value alveola-pg-app password)"
ch_pw="$(secret_value alveola-ch password)"
mqtt_pw="$(secret_value emqx auth-bootstrap\\.csv | awk -F, '$1 == "alveola-ingestion" {print $2}')"
token_secret="$(secret_value emqx device-token-secret)"
pg_host="alveola-pg-rw.${NS}.svc"

if ! secret_exists alveola-app; then
    log "секрет alveola-app"
    # ALVEOLA_MQTT__DEVICE_TOKEN_SECRET — для выпуска токенов тестовых
    # устройств подкомандой alveola device token (kubectl exec); с
    # R1.1.4 устройства получают сертификаты, и ключ удаляется.
    kubectl -n "$NS" create secret generic alveola-app \
        --from-literal=ALVEOLA_PG__DSN="postgres://alveola:${app_pw}@${pg_host}:5432/alveola?sslmode=require" \
        --from-literal=ALVEOLA_CH__PASSWORD="$ch_pw" \
        --from-literal=ALVEOLA_MQTT__PASSWORD="$mqtt_pw" \
        --from-literal=ALVEOLA_MQTT__DEVICE_TOKEN_SECRET="$token_secret" \
        --from-literal=ALVEOLA_CRYPTO__MASTER_KEY="$(openssl rand -base64 32)"
fi
# Вход через BFF (R0.4.2): секрет клиента alveola-bff и пароль Redis
# (хранилище сессий).
ensure_key alveola-app ALVEOLA_OIDC__CLIENT_SECRET "$(secret_value keycloak-clients bff)"
ensure_key alveola-app ALVEOLA_REDIS__PASSWORD "$(secret_value redis password)"
# Административный API Keycloak (R0.4.3): секрет клиента alveola-admin.
ensure_key alveola-app ALVEOLA_KEYCLOAK_ADMIN__CLIENT_SECRET "$(secret_value keycloak-clients admin)"
# Ключ имитовставки кодов привязки устройств (R0.5.1). Создаётся один раз:
# смена ключа делает недействительными все выпущенные коды.
ensure_key alveola-app ALVEOLA_CRYPTO__HMAC_KEY "$(openssl rand -base64 32)"
if ! secret_exists alveola-migrate; then
    log "секрет alveola-migrate"
    owner_dsn="postgres://alveola_owner:${owner_pw}@${pg_host}:5432/alveola?sslmode=require"
    kubectl -n "$NS" create secret generic alveola-migrate \
        --from-literal=ALVEOLA_PG__MIGRATE_DSN="$owner_dsn" \
        --from-literal=ALVEOLA_PG__DSN="$owner_dsn" \
        --from-literal=ALVEOLA_CH__PASSWORD="$ch_pw"
fi
# Задача миграций получает тот же config чарта, что и serve (R0.3.9), а с
# адресом возврата BFF (oidc.redirect_url) проверка конфигурации требует
# и секрет клиента: без него alveola migrate отказывает при загрузке
# конфигурации, и выкат не проходит хук миграций.
ensure_key alveola-migrate ALVEOLA_OIDC__CLIENT_SECRET "$(secret_value keycloak-clients bff)"
# Ключи задачи миграций (R0.10.8): миграция 0100803 переносит адреса
# учётных записей в шифротекст ключом организации и имитовставку — теми же
# ключами, что у приложения (копии значений alveola-app).
ensure_key alveola-migrate ALVEOLA_CRYPTO__MASTER_KEY "$(secret_value alveola-app ALVEOLA_CRYPTO__MASTER_KEY)"
ensure_key alveola-migrate ALVEOLA_CRYPTO__HMAC_KEY "$(secret_value alveola-app ALVEOLA_CRYPTO__HMAC_KEY)"

# --- 3. Конфигурация брокера — из deploy/emqx, как в dev и тестах --------
log "ConfigMap emqx-config"
kubectl -n "$NS" create configmap emqx-config \
    --from-file=emqx.conf="$ROOT/deploy/emqx/emqx.conf" \
    --from-file=acl.conf="$ROOT/deploy/emqx/acl.conf" \
    --dry-run=client -o yaml | kubectl apply -f -

# --- 3а. Области Keycloak — из deploy/keycloak, как в dev и тестах --------
log "ConfigMap keycloak-realms"
kubectl -n "$NS" create configmap keycloak-realms \
    --from-file=alveola-realm.json="$ROOT/deploy/keycloak/alveola-realm.json" \
    --from-file=alveola-platform-realm.json="$ROOT/deploy/keycloak/alveola-platform-realm.json" \
    --dry-run=client -o yaml | kubectl apply -f -

# --- 4. Манифесты -------------------------------------------------------
log "манифесты deploy/staging"
kubectl apply -k "$ROOT/deploy/staging"

# Перезапуск брокера при смене конфигурации: хеш файлов — в аннотации
# шаблона пода (смена ConfigMap сама под не перезапускает).
config_sha="$(cat "$ROOT/deploy/emqx/emqx.conf" "$ROOT/deploy/emqx/acl.conf" | openssl dgst -sha256 | awk '{print $NF}')"
kubectl -n "$NS" patch statefulset emqx --type merge \
    -p "{\"spec\":{\"template\":{\"metadata\":{\"annotations\":{\"alveola.ru/config-sha256\":\"${config_sha}\"}}}}}"

if [[ -n "${STAGING_DEVICE_CIDRS:-}" ]]; then
    ranges="$(printf '"%s",' ${STAGING_DEVICE_CIDRS//,/ })"
    kubectl -n "$NS" patch service emqx-devices --type merge \
        -p "{\"spec\":{\"loadBalancerSourceRanges\":[${ranges%,}]}}"
else
    log "ВНИМАНИЕ: STAGING_DEVICE_CIDRS не задан — слушатель устройств 1883 (без TLS на R0) открыт любому адресу"
fi

# --- 5. Готовность -------------------------------------------------------
log "ожидание готовности"
kubectl -n "$NS" wait cluster.postgresql.cnpg.io/alveola-pg --for=condition=Ready --timeout=600s
kubectl -n "$NS" rollout status statefulset/emqx --timeout=300s
kubectl -n "$NS" rollout status statefulset/redis --timeout=300s
kubectl -n "$NS" rollout status deployment/mailpit --timeout=300s
kubectl -n "$NS" rollout status deployment/keycloak --timeout=600s
for _ in $(seq 1 60); do
    status="$(kubectl -n "$NS" get chi alveola -o jsonpath='{.status.status}' 2>/dev/null || true)"
    [[ "$status" == "Completed" ]] && break
    sleep 5
done
[[ "$status" == "Completed" ]] || { echo "ClickHouseInstallation alveola не готов: ${status:-нет статуса}" >&2; exit 1; }
kubectl -n "$NS" rollout status statefulset/chi-alveola-alveola-0-0 --timeout=300s
log "готово: хранилища и Keycloak staging работают; приложение — helm upgrade --install (R0.3.9, раздел 3)"
