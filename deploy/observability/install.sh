#!/usr/bin/env bash
#
# Стек наблюдаемости пространства имён observability (R2.6.1;
# 12-deployment-plan.md, раздел 1.1; 13a-technology-stack.md, раздел 7):
# OTel Collector, Tempo, Loki, Prometheus с Alertmanager и
# kube-state-metrics, Grafana — чартами закреплённых версий со значениями
# deploy/observability/values; сетевые политики — networkpolicy.yaml;
# правила, маршруты Alertmanager, срок хранения журналов и дашборды —
# deploy/monitoring. Выполняет администратор кластера с административным
# kubeconfig (ClusterRole Prometheus и Collector). Повторный запуск
# безопасен: существующие секреты не перезаписываются, правила, дашборды
# и выпуски чартов обновляются.
#
# Использование (prod; staging — бакеты и пул ru-1):
#   KUBECONFIG=~/.kube/alveola-prod.yaml \
#   OBS_S3_ENDPOINT=s3.ru-6.storage.selcloud.ru OBS_S3_REGION=ru-6 \
#   OBS_S3_LOGS_BUCKET=alveola-logs-prod OBS_S3_TRACES_BUCKET=alveola-traces-prod \
#   OBS_S3_ACCESS_KEY_ID=<…> OBS_S3_SECRET_ACCESS_KEY=<…> \
#     deploy/observability/install.sh
#
# Переменные:
#   OBS_S3_ENDPOINT, OBS_S3_REGION
#                         адрес (без схемы) и регион объектного хранилища
#                         бакетов стека — пул кластера (deploy/tofu, выход
#                         observability: бакеты и регион)
#   OBS_S3_LOGS_BUCKET, OBS_S3_TRACES_BUCKET
#                         бакеты журналов Loki и трасс Tempo (тот же выход)
#   OBS_S3_ACCESS_KEY_ID, OBS_S3_SECRET_ACCESS_KEY
#                         ключ сервисного пользователя с доступом к обоим
#                         бакетам (создаёт администратор в панели).
#                         Все OBS_S3_* обязательны при первом запуске
#                         (Secret observability-s3), затем — только для
#                         смены: существующий Secret не перезаписывается,
#                         смена — kubectl delete secret и повторный запуск
#   OBS_ONCALL_CALL_URL, OBS_ONCALL_CHAT_URL, OBS_TICKETS_URL
#                         адреса вебхуков вызова дежурного (телефония),
#                         мессенджера дежурных и трекера задач (R2.6.2;
#                         deploy/monitoring/alertmanager/alveola.yaml) —
#                         Secret alveola-oncall при первом запуске; без них
#                         Secret не создаётся (предупреждение), смена — как
#                         у observability-s3
#   OBS_STATUS_WEBHOOK_URL
#                         адрес вебхука сводки состояния вместо адреса
#                         сервиса admin в deploy/monitoring/alertmanager/
#                         alveola.yaml (R2.5.6). По умолчанию (R2.5.7)
#                         выбирается сам: Service admin в platform-admin
#                         есть — его адрес; нет, а Service alveola в
#                         gateway есть (prod, пока сводку ведёт монолит) —
#                         http://alveola.gateway.svc:9090/alertmanager/webhook
#   GRAFANA_ADMIN_PASSWORD
#                         пароль администратора Grafana при первом запуске
#                         (по умолчанию — случайный; Secret grafana-admin)
#   VALUES_OVERLAY_DIR    каталог с файлами <компонент>.yaml (prometheus,
#                         grafana, tempo, loki, otel-collector), которые
#                         накладываются поверх values — ресурсы и адреса
#                         стенда проверки (scripts/test-observability.sh)
#   HELM_TIMEOUT          предел ожидания готовности выпуска (10m)

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
HERE="$ROOT/deploy/observability"
NS=observability
HELM_TIMEOUT="${HELM_TIMEOUT:-10m}"

# Версии чартов (R2.6.1). Prometheus 3.x, Loki 3.x — 13a, раздел 2;
# Grafana и Tempo — свежие выпуски тех же линий (раздел 2 обновлён в R2.6.1).
PROMETHEUS_CHART=29.36.1     # Prometheus v3.15.0
GRAFANA_CHART=13.3.1         # Grafana 13.2.3
TEMPO_CHART=2.4.0            # Tempo 2.10.8
LOKI_CHART=18.15.1           # Loki 3.7.8
OTEL_COLLECTOR_CHART=0.175.1 # Collector contrib 0.161.0

REPO_PROMETHEUS=https://prometheus-community.github.io/helm-charts
REPO_GRAFANA=https://grafana-community.github.io/helm-charts
REPO_OTEL=https://open-telemetry.github.io/opentelemetry-helm-charts

log() { printf '== %s\n' "$*"; }
rand() { LC_ALL=C tr -dc 'A-Za-z0-9' </dev/urandom | head -c 32; }
exists() { kubectl -n "$NS" get "$1" "$2" >/dev/null 2>&1; }

kubectl get namespace "$NS" >/dev/null 2>&1 || {
    echo "нет пространства имён $NS: сначала deploy/staging/namespaces.yaml (R2.1.1)" >&2
    exit 1
}

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

log "сетевые политики $NS"
kubectl apply -f "$HERE/networkpolicy.yaml"

# --- Секреты -------------------------------------------------------------

if exists secret observability-s3; then
    log "Secret observability-s3 уже есть — не меняется"
else
    for v in OBS_S3_ENDPOINT OBS_S3_REGION OBS_S3_LOGS_BUCKET OBS_S3_TRACES_BUCKET \
        OBS_S3_ACCESS_KEY_ID OBS_S3_SECRET_ACCESS_KEY; do
        [[ -n "${!v:-}" ]] || { echo "не задана $v (первый запуск: Secret observability-s3)" >&2; exit 1; }
    done
    log "Secret observability-s3"
    kubectl -n "$NS" create secret generic observability-s3 \
        --from-literal=S3_ENDPOINT="$OBS_S3_ENDPOINT" \
        --from-literal=S3_REGION="$OBS_S3_REGION" \
        --from-literal=S3_LOGS_BUCKET="$OBS_S3_LOGS_BUCKET" \
        --from-literal=S3_TRACES_BUCKET="$OBS_S3_TRACES_BUCKET" \
        --from-literal=S3_ACCESS_KEY_ID="$OBS_S3_ACCESS_KEY_ID" \
        --from-literal=S3_SECRET_ACCESS_KEY="$OBS_S3_SECRET_ACCESS_KEY"
fi

if ! exists secret grafana-admin; then
    log "Secret grafana-admin"
    kubectl -n "$NS" create secret generic grafana-admin \
        --from-literal=admin-user=admin \
        --from-literal=admin-password="${GRAFANA_ADMIN_PASSWORD:-$(rand)}"
fi

# Ключ вебхука сводки состояния (deploy/monitoring/README.md, «Страница
# состояния платформы») — копия ALVEOLA_STATUS__WEBHOOK_TOKEN Secret
# alveola-app пространства имён gateway (deploy/staging/install.sh).
if ! exists secret alveola-status-webhook; then
    token="$(kubectl -n gateway get secret alveola-app \
        -o jsonpath='{.data.ALVEOLA_STATUS__WEBHOOK_TOKEN}' 2>/dev/null | base64 -d 2>/dev/null || true)"
    if [[ -n "$token" ]]; then
        log "Secret alveola-status-webhook (из gateway/alveola-app)"
        kubectl -n "$NS" create secret generic alveola-status-webhook --from-literal=token="$token"
    else
        echo "ПРЕДУПРЕЖДЕНИЕ: нет gateway/alveola-app — вебхук сводки состояния не получит ключ; повторите после deploy/staging/install.sh" >&2
    fi
fi

# Адреса получателей оповещений дежурных (R2.6.2): критическое — вызов и
# мессенджер, предупреждение — задача (deploy/monitoring/alertmanager/alveola.yaml).
if exists secret alveola-oncall; then
    log "Secret alveola-oncall уже есть — не меняется"
elif [[ -n "${OBS_ONCALL_CALL_URL:-}" && -n "${OBS_ONCALL_CHAT_URL:-}" && -n "${OBS_TICKETS_URL:-}" ]]; then
    log "Secret alveola-oncall"
    kubectl -n "$NS" create secret generic alveola-oncall \
        --from-literal=call-url="$OBS_ONCALL_CALL_URL" \
        --from-literal=chat-url="$OBS_ONCALL_CHAT_URL" \
        --from-literal=tickets-url="$OBS_TICKETS_URL"
else
    echo "ПРЕДУПРЕЖДЕНИЕ: не заданы OBS_ONCALL_CALL_URL, OBS_ONCALL_CHAT_URL, OBS_TICKETS_URL — вызов дежурного и задачи не отправляются" >&2
fi

# --- Правила, дашборды, производные значения ------------------------------

log "ConfigMap alveola-prometheus-rules (deploy/monitoring/prometheus)"
rules=()
for f in "$ROOT"/deploy/monitoring/prometheus/*.rules.yaml; do
    rules+=("--from-file=$f")
done
kubectl -n "$NS" create configmap alveola-prometheus-rules "${rules[@]}" \
    --dry-run=client -o yaml | kubectl apply -f -

log "ConfigMap alveola-dashboards (deploy/monitoring/grafana)"
kubectl -n "$NS" create configmap alveola-dashboards \
    --from-file="$ROOT/deploy/monitoring/grafana/" --dry-run=client -o yaml \
    | kubectl label --local -f - grafana_dashboard=1 -o yaml \
    | kubectl apply -f -

# Маршруты Alertmanager — файл deploy/monitoring/alertmanager/alveola.yaml
# целиком (его проверяет make lint-alerts), значением alertmanager.config.
# OBS_STATUS_WEBHOOK_URL заменяет адрес вебхука сводки состояния; без неё
# — сервис admin либо, пока его нет, монолит (R2.5.7: prod до выката
# сервисов). Повторный запуск после выката admin переводит вебхук на него.
status_url="http://admin.platform-admin.svc:9090/alertmanager/webhook"
if [[ -z "${OBS_STATUS_WEBHOOK_URL:-}" ]] && ! kubectl -n platform-admin get service admin >/dev/null 2>&1 \
    && kubectl -n gateway get service alveola >/dev/null 2>&1; then
    OBS_STATUS_WEBHOOK_URL="http://alveola.gateway.svc:9090/alertmanager/webhook"
    log "вебхук сводки состояния — монолит (Service admin в platform-admin нет): ${OBS_STATUS_WEBHOOK_URL}"
fi
{
    echo "alertmanager:"
    echo "  config:"
    sed -e "s|${status_url}|${OBS_STATUS_WEBHOOK_URL:-$status_url}|" -e 's/^/    /' \
        "$ROOT/deploy/monitoring/alertmanager/alveola.yaml"
} >"$WORK/alertmanager.yaml"
grep -q -- "- url: ${OBS_STATUS_WEBHOOK_URL:-$status_url}\$" "$WORK/alertmanager.yaml" \
    || { echo "адрес вебхука сводки состояния не найден в alveola.yaml" >&2; exit 1; }

# Срок хранения журналов — фрагмент deploy/monitoring/loki/retention.yaml
# (ключи compactor и limits_config) в loki.* значений чарта.
{
    echo "loki:"
    sed 's/^/  /' "$ROOT/deploy/monitoring/loki/retention.yaml"
} >"$WORK/loki-retention.yaml"

# overlay <компонент> — -f файла стенда, если он есть.
overlay() {
    if [[ -n "${VALUES_OVERLAY_DIR:-}" && -f "$VALUES_OVERLAY_DIR/$1.yaml" ]]; then
        printf -- '-f\n%s\n' "$VALUES_OVERLAY_DIR/$1.yaml"
    fi
}

install() {
    local release="$1" chart="$2" repo="$3" version="$4"
    shift 4
    log "выпуск $release ($chart $version)"
    # Выпуск, оставшийся в состоянии pending-* после оборванного запуска
    # (обрыв соединения с API, прерванный install.sh), блокирует любую
    # следующую операцию («another operation is in progress»): первая
    # установка снимается, обновление откатывается к прежней версии.
    local pending
    pending="$(helm list -n "$NS" --pending --filter "^${release}\$" -o json)"
    case "$pending" in
        *'"pending-install"'*) log "  $release: прерванная установка — удаление"
            helm uninstall "$release" -n "$NS" --wait ;;
        *'"pending-'*) log "  $release: прерванное обновление — откат"
            helm rollback "$release" -n "$NS" --wait ;;
    esac
    local extra=()
    while IFS= read -r line; do extra+=("$line"); done < <(overlay "$release")
    helm upgrade --install "$release" "$chart" --repo "$repo" --version "$version" \
        -n "$NS" -f "$HERE/values/$release.yaml" "$@" ${extra[@]+"${extra[@]}"} \
        --wait --timeout "$HELM_TIMEOUT"
}

# Порядок: хранилища, затем Collector (экспортирует в них), Prometheus,
# Grafana (источники данных — все предыдущие).
install loki loki "$REPO_GRAFANA" "$LOKI_CHART" -f "$WORK/loki-retention.yaml"
install tempo tempo "$REPO_GRAFANA" "$TEMPO_CHART"
install otel-collector opentelemetry-collector "$REPO_OTEL" "$OTEL_COLLECTOR_CHART"
install prometheus prometheus "$REPO_PROMETHEUS" "$PROMETHEUS_CHART" -f "$WORK/alertmanager.yaml"
install grafana grafana "$REPO_GRAFANA" "$GRAFANA_CHART"

log "готово: kubectl -n $NS port-forward svc/grafana 3000:80 (пароль — Secret grafana-admin)"
