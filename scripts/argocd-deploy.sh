#!/usr/bin/env bash
#
# Выкат образа в staging через ArgoCD (R2.1.1; 12-deployment-plan.md,
# раздел 2; deploy/argocd/staging/application.yaml): задаёт тег образа
# приложению alveola и ждёт, пока ArgoCD синхронизирует выпуск с этим
# тегом — задача миграций (хук PreSync) завершилась, Deployment обновлён,
# поды нового образа готовы. Заменяет helm upgrade задания deploy-staging
# (make deploy-staging): учётная запись конвейера меняет только объект
# Application (Role ci-deployer в argocd), что именно — проверяет политика
# допуска alveola-ci-argocd (deploy/policy/ci-deployer.yaml).
#
# Использование (KUBECONFIG — кластер staging):
#   IMAGE=cr.selcloud.ru/alveola/alveola IMAGE_TAG=<SHA> scripts/argocd-deploy.sh
#
# Отказ синхронизации (миграции, неготовые поды, отказ политики допуска) —
# код выхода 1 с сообщением ArgoCD. Отката нет и не нужно: при отказе
# хука PreSync Deployment не меняется, при неготовых подах новой версии
# прежние продолжают работать (стратегия RollingUpdate), а следующий
# выкат исправленного коммита — тот же сценарий.
#
# Переменные:
#   IMAGE              репозиторий образа (обязателен)
#   IMAGE_TAG          тег — полный SHA коммита (обязателен)
#   ARGOCD_NAMESPACE   пространство имён ArgoCD (argocd)
#   ARGOCD_APP         приложение (alveola)
#   TIMEOUT            предел ожидания, секунды (900)

set -euo pipefail

: "${IMAGE:?IMAGE обязателен: репозиторий образа}"
: "${IMAGE_TAG:?IMAGE_TAG обязателен: тег образа (SHA коммита)}"
NS="${ARGOCD_NAMESPACE:-argocd}"
APP="${ARGOCD_APP:-alveola}"
TIMEOUT="${TIMEOUT:-900}"

log() { printf '==> %s\n' "$*" >&2; }
die() { printf 'argocd-deploy.sh: %s\n' "$*" >&2; exit 1; }
app() { kubectl -n "$NS" get application "$APP" -o "jsonpath=$1"; }

[[ "$IMAGE_TAG" =~ ^[0-9a-f]{40}$ ]] || die "IMAGE_TAG — полный SHA коммита (40 знаков), а не ${IMAGE_TAG}"

# Параметры — целиком (слияние JSON заменяет список): репозиторий и тег.
log "приложение ${APP}: образ ${IMAGE}:${IMAGE_TAG}"
kubectl -n "$NS" patch application "$APP" --type merge -p "{\"spec\":{\"source\":{\"helm\":{\"parameters\":[
  {\"name\":\"image.repository\",\"value\":\"${IMAGE}\"},
  {\"name\":\"image.tag\",\"value\":\"${IMAGE_TAG}\"}]}}}}" >/dev/null

# Готово, когда последняя операция синхронизации — с этим тегом и
# завершилась успешно, приложение синхронизировано и здорово. Ревизия Git
# здесь не сравнивается: ArgoCD опрашивает репозиторий сам, и коммит с
# этим образом может прийти в ветку позже тега (выкат и слияние —
# одного коммита).
deadline=$(($(date +%s) + TIMEOUT))
last=""
while :; do
    params="$(app '{.status.operationState.syncResult.source.helm.parameters[?(@.name=="image.tag")].value}' 2>/dev/null || true)"
    phase="$(app '{.status.operationState.phase}' 2>/dev/null || true)"
    sync="$(app '{.status.sync.status}' 2>/dev/null || true)"
    health="$(app '{.status.health.status}' 2>/dev/null || true)"
    state="операция: ${phase:-нет} (тег ${params:-нет}), синхронизация: ${sync:-нет}, состояние: ${health:-нет}"
    [[ "$state" != "$last" ]] && log "$state"
    last="$state"
    if [[ "$params" == "$IMAGE_TAG" ]]; then
        case "$phase" in
            Succeeded)
                if [[ "$sync" == "Synced" && "$health" == "Healthy" ]]; then
                    log "выкачен ${IMAGE}:${IMAGE_TAG}"
                    exit 0
                fi
                ;;
            Failed|Error)
                die "синхронизация отказала: $(app '{.status.operationState.message}')"
                ;;
        esac
    fi
    if (($(date +%s) > deadline)); then
        die "за ${TIMEOUT} с выпуск не стал готов: ${state}; $(app '{.status.operationState.message}' 2>/dev/null || true)"
    fi
    sleep 5
done
