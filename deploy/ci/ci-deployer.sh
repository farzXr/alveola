#!/usr/bin/env bash
#
# Права конвейера в кластере без долгоживущего токена (R1.8.1; NFR-SEC-8,
# мера M-65 08-threat-model-and-data-protection.md). Заменяет
# ~/alveola-ops/make-ci-kubeconfig.sh (R0.0.4, шаг 7): Role ci-deployer —
# те же правила (R0.0.4; ресурсы Traefik — R1.1.2), но привязана не к
# сервисной учётной записи с бессрочным токеном в секрете GitHub, а к
# пользователю OIDC — заданию GitHub Actions окружения <env> репозитория
# <owner/repo>. Токен выпускает GitHub на время задания
# (scripts/ci-kube-token.sh), API-сервер проверяет его как токен своего
# OIDC-провайдера.
#
# До запуска (администратор, один раз на кластер): в панели Selectel —
# Managed Kubernetes → кластер → Настройки → OIDC-провайдер → Подключить:
#   Issuer URL      https://token.actions.githubusercontent.com
#   Client ID       alveola-<env> (alveola-staging, alveola-prod)
#   Username claim  sub
#   Groups claim    groups (в токене GitHub его нет — групп нет)
# и политики допуска Kyverno (deploy/staging/install.sh, раздел 1а).
#
# Использование (административный kubeconfig, R0.0.4, шаг 4):
#   KUBECONFIG=~/.kube/alveola-staging.yaml deploy/ci/ci-deployer.sh staging <owner>/<repo> gateway
#
# С R2.1.1 приложение — в пространстве имён gateway (12-deployment-plan.md,
# раздел 1.1). В staging выкатывает ArgoCD (deploy/argocd): конвейеру —
# Role ci-deployer в argocd с правом менять только приложение alveola
# (что именно в нём можно менять — политика допуска alveola-ci-argocd), и
# Role ci-port-forward в пространствах имён соседей (CI_PORT_FORWARD_NAMESPACES):
# задания E2E и нагрузки пробрасывают порты брокера, SMTP-заглушки,
# PostgreSQL, step-ca и служебные порты сервисов (метрики нагрузки), не
# получая прав на запись. Служебные подкоманды E2E (R0.10.2) с R2.5.7
# выполняются в поде сервиса devices (Role ci-exec, CI_EXEC_NAMESPACES):
# монолита в staging нет (R2.5.6), а импорт устройств и прошивки — у devices.
#
# Выкат с R2.5.7 — объект Rollout (Argo Rollouts): Role ci-deployer
# создаёт Rollout и AnalysisTemplate и читает AnalysisRun; поды Rollout
# создаёт контроллер выката, поэтому образы и Secret Rollout проверяет та
# же политика alveola-ci-deployer (deploy/policy/ci-deployer.yaml).
#
# Аргументы: <staging|prod> <owner/repo> <пространство имён> [<пространство имён> ...]
#
# Переменные:
#   CI_OIDC_ISSUER     издатель токенов (https://token.actions.githubusercontent.com)
#   CI_OIDC_PREFIX     префикс имени пользователя, который добавляет
#                      API-сервер (по умолчанию «<издатель>#» — правило
#                      Kubernetes для утверждения, отличного от email);
#                      фактическое имя показывает шаг «kubectl auth whoami»
#                      задания — при расхождении задать его здесь
#   CI_OIDC_AUDIENCE   Client ID провайдера кластера (alveola-<env>)
#   CI_KEEP_LEGACY=1   не удалять прежнюю сервисную учётную запись
#                      ci:ci-deployer и её токен (переход)
#   CI_POLICY_CHECK=0  не проверять политику допуска (только учебный
#                      кластер без Kyverno)
#   CI_PORT_FORWARD_NAMESPACES
#                      пространства имён, где конвейеру staging разрешён
#                      kubectl port-forward к сервисам (по умолчанию
#                      «data devices notifications platform-services
#                      telemetry monitoring-rules»; в prod не создаётся)
#   CI_EXEC_NAMESPACES пространства имён, где конвейеру staging разрешён
#                      kubectl exec в поды (по умолчанию «devices»:
#                      служебные подкоманды E2E; в prod не создаётся)
#   CI_ARGOCD_NAMESPACE пространство имён ArgoCD (argocd; только staging)
#
# Повторный запуск приводит права к этому описанию. В stdout — значения
# переменных окружения GitHub (vars) для scripts/ci-kubeconfig.sh.

set -euo pipefail

if [[ $# -lt 3 ]]; then
    echo "использование: $0 <staging|prod> <owner/repo> <namespace> [<namespace> ...]" >&2
    exit 2
fi
ENV_NAME="$1"
REPO="$2"
shift 2
NAMESPACES=("$@")
case "$ENV_NAME" in staging|prod) ;; *) echo "окружение: staging или prod, а не $ENV_NAME" >&2; exit 2 ;; esac
[[ "$REPO" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || { echo "репозиторий: <owner>/<repo>, а не $REPO" >&2; exit 2; }

ISSUER="${CI_OIDC_ISSUER:-https://token.actions.githubusercontent.com}"
PREFIX="${CI_OIDC_PREFIX-${ISSUER}#}"
AUDIENCE="${CI_OIDC_AUDIENCE:-alveola-${ENV_NAME}}"
# Утверждение sub токена задания с environment: «repo:<owner>/<repo>:environment:<env>».
# Задание без environment получает другой sub (…:ref:refs/heads/main) и
# прав не имеет: выкат — только из окружения с его правилами ветки и
# одобрения (R0.0.4, шаг 7).
CI_USER="${PREFIX}repo:${REPO}:environment:${ENV_NAME}"

log() { printf '==> %s\n' "$*" >&2; }

# Правила staging сверх общих: чтение одного Secret load-staging
# (подготовка нагрузки, R0.10.5). exec в под монолита (служебные подкоманды
# E2E, R0.10.2) с R2.5.7 не нужен: монолита в staging нет, подкоманды — в
# поде devices (Role ci-exec ниже).
STAGING_RULES=""
if [[ "$ENV_NAME" == "staging" ]]; then
    STAGING_RULES="$(cat <<'RULES'
  - apiGroups: [""]
    resources: [secrets]
    resourceNames: [load-staging]
    verbs: [get]
RULES
)"
fi

for ns in "${NAMESPACES[@]}"; do
    kubectl get namespace "$ns" >/dev/null
    log "Role ci-deployer в $ns"
    # Правила — R0.0.4, раздел 4.1 (обоснование каждого) и R1.1.2
    # (traefik.io). Secret, ресурсов операторов хранилищ, копий и RBAC нет.
    kubectl apply -f - >&2 <<YAML
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: ci-deployer
  namespace: ${ns}
rules:
  - apiGroups: [""]
    resources: [configmaps, services, serviceaccounts]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [apps]
    resources: [deployments]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [batch]
    resources: [jobs]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [policy]
    resources: [poddisruptionbudgets]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [networking.k8s.io]
    resources: [networkpolicies, ingresses]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [traefik.io]
    resources: [ingressroutetcps, serverstransporttcps]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [argoproj.io]
    resources: [rollouts, analysistemplates]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [argoproj.io]
    resources: [analysisruns]
    verbs: [get, list, watch]
  # Прерывание выката (status.abort; scripts/prod-rollout.sh abort).
  - apiGroups: [argoproj.io]
    resources: [rollouts/status]
    verbs: [get, patch]
  - apiGroups: [""]
    resources: [pods, events, endpoints]
    verbs: [get, list, watch]
  - apiGroups: [apps]
    resources: [replicasets]
    verbs: [get, list, watch]
  - apiGroups: [""]
    resources: [pods/portforward]
    verbs: [create]
${STAGING_RULES}
YAML
    # Привязка — к пользователю OIDC. Прежняя привязка того же имени к
    # сервисной учётной записи заменяется (subjects — целиком), привязка
    # к admin из первой версии R0.0.4 удаляется.
    log "RoleBinding ci-deployer → $CI_USER"
    kubectl apply -f - >&2 <<YAML
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: ci-deployer
  namespace: ${ns}
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: ci-deployer
subjects:
  - apiGroup: rbac.authorization.k8s.io
    kind: User
    name: "${CI_USER}"
YAML
    kubectl -n "$ns" delete rolebinding ci-deployer-admin --ignore-not-found >&2

    # Проверки от имени пользователя конвейера (имперсонация —
    # административный kubeconfig): выкат разрешён, Secret не читаются,
    # политика допуска отвергает чужой образ именно для этого имени —
    # иначе условие учётной записи в alveola-ci-deployer его не узнаёт.
    [[ "$(kubectl -n "$ns" auth can-i create deployments --as="$CI_USER")" == "yes" ]] \
        || { echo "$CI_USER не может создавать Deployment в $ns" >&2; exit 1; }
    [[ "$(kubectl -n "$ns" auth can-i get secrets --as="$CI_USER" || true)" == "no" ]] \
        || { echo "$CI_USER читает Secret в $ns" >&2; exit 1; }
    if [[ "${CI_POLICY_CHECK:-1}" == "1" ]]; then
        if out="$(kubectl -n "$ns" create deployment ci-policy-probe --image=docker.io/library/busybox:1.37 \
                --dry-run=server --as="$CI_USER" 2>&1)"; then
            echo "политика alveola-ci-deployer не отвергла чужой образ от имени $CI_USER в $ns:" >&2
            echo "$out" >&2
            echo "установите политики (deploy/staging/install.sh) и проверьте условие учётной записи" >&2
            exit 1
        fi
        grep -q "только образы реестра платформы" <<<"$out" \
            || { echo "пробный выкат отвергнут не политикой допуска: $out" >&2; exit 1; }
        log "$ns: выкат разрешён, Secret недоступны, чужой образ отвергнут политикой"
    fi
done

if [[ "$ENV_NAME" == "staging" ]]; then
    exec_ns=" ${CI_EXEC_NAMESPACES-devices} "
    # Проброс портов к соседям (R2.1.1): только чтение подов и сервисов и
    # pods/portforward — без exec (кроме CI_EXEC_NAMESPACES), Secret и записи.
    for ns in ${CI_PORT_FORWARD_NAMESPACES-data devices notifications platform-services telemetry monitoring-rules}; do
        kubectl get namespace "$ns" >/dev/null
        log "Role ci-port-forward в $ns"
        kubectl apply -f - >&2 <<YAML
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: ci-port-forward
  namespace: ${ns}
rules:
  - apiGroups: [""]
    resources: [pods, services]
    verbs: [get, list]
  - apiGroups: [""]
    resources: [pods/portforward]
    verbs: [create]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: ci-port-forward
  namespace: ${ns}
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: ci-port-forward
subjects:
  - apiGroup: rbac.authorization.k8s.io
    kind: User
    name: "${CI_USER}"
YAML
        [[ "$(kubectl -n "$ns" auth can-i create pods/portforward --as="$CI_USER")" == "yes" ]] \
            || { echo "$CI_USER не может пробрасывать порты в $ns" >&2; exit 1; }
        [[ "$exec_ns" == *" $ns "* || "$(kubectl -n "$ns" auth can-i create pods/exec --as="$CI_USER" || true)" == "no" ]] \
            || { echo "$CI_USER выполняет команды в подах $ns" >&2; exit 1; }
    done

    # Служебные подкоманды E2E (импорт устройств, прошивки) — в поде
    # сервиса devices: exec и чтение подов, без Secret и записи.
    for ns in ${CI_EXEC_NAMESPACES-devices}; do
        kubectl get namespace "$ns" >/dev/null
        log "Role ci-exec в $ns"
        kubectl apply -f - >&2 <<YAML
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: ci-exec
  namespace: ${ns}
rules:
  - apiGroups: [""]
    resources: [pods, services]
    verbs: [get, list]
  - apiGroups: [""]
    resources: [pods/exec]
    verbs: [create]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: ci-exec
  namespace: ${ns}
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: ci-exec
subjects:
  - apiGroup: rbac.authorization.k8s.io
    kind: User
    name: "${CI_USER}"
YAML
        [[ "$(kubectl -n "$ns" auth can-i create pods/exec --as="$CI_USER")" == "yes" ]] \
            || { echo "$CI_USER не может выполнять команды в подах $ns" >&2; exit 1; }
        [[ "$(kubectl -n "$ns" auth can-i get secrets --as="$CI_USER" || true)" == "no" ]] \
            || { echo "$CI_USER читает Secret в $ns" >&2; exit 1; }
    done

    # Приложение ArgoCD alveola (deploy/argocd/staging/application.yaml):
    # чтение и изменение только его (resourceNames), без создания и
    # удаления приложений и без Secret ArgoCD (учётные данные репозитория).
    argocd_ns="${CI_ARGOCD_NAMESPACE:-argocd}"
    kubectl get namespace "$argocd_ns" >/dev/null
    log "Role ci-deployer в $argocd_ns (приложение alveola)"
    kubectl apply -f - >&2 <<YAML
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: ci-deployer
  namespace: ${argocd_ns}
rules:
  - apiGroups: [argoproj.io]
    resources: [applications]
    resourceNames: [alveola, notification, telemetry-ingestion, telemetry-aggregation, monitoring, device-runtime, devices,
      tenant, identity, admin, scheduler, gateway]
    verbs: [get, watch, patch]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: ci-deployer
  namespace: ${argocd_ns}
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: ci-deployer
subjects:
  - apiGroup: rbac.authorization.k8s.io
    kind: User
    name: "${CI_USER}"
YAML
    [[ "$(kubectl -n "$argocd_ns" auth can-i patch applications.argoproj.io/alveola --as="$CI_USER")" == "yes" ]] \
        || { echo "$CI_USER не может менять приложение alveola" >&2; exit 1; }
    [[ "$(kubectl -n "$argocd_ns" auth can-i create applications.argoproj.io --as="$CI_USER" || true)" == "no" ]] \
        || { echo "$CI_USER создаёт приложения ArgoCD" >&2; exit 1; }
    [[ "$(kubectl -n "$argocd_ns" auth can-i get secrets --as="$CI_USER" || true)" == "no" ]] \
        || { echo "$CI_USER читает Secret в $argocd_ns" >&2; exit 1; }
    if [[ "${CI_POLICY_CHECK:-1}" == "1" ]] && kubectl -n "$argocd_ns" get application alveola >/dev/null 2>&1; then
        if out="$(kubectl -n "$argocd_ns" patch application alveola --type merge --dry-run=server --as="$CI_USER" \
                -p '{"spec":{"source":{"helm":{"parameters":[{"name":"image.repository","value":"docker.io/library/busybox"},{"name":"image.tag","value":"1.37"}]}}}}' 2>&1)"; then
            echo "политика alveola-ci-argocd не отвергла чужой образ в приложении alveola от имени $CI_USER:" >&2
            echo "$out" >&2
            exit 1
        fi
        grep -q "alveola-ci-argocd" <<<"$out" \
            || { echo "пробное изменение приложения отвергнуто не политикой допуска: $out" >&2; exit 1; }
        log "$argocd_ns: приложение alveola меняется, чужой образ отвергнут политикой"
    fi
fi

if [[ "${CI_KEEP_LEGACY:-}" != "1" ]]; then
    # Бессрочный токен R0.0.4 — удалить: после перехода он не нужен, а
    # секрет KUBE_CONFIG окружения GitHub его содержит.
    log "удаление сервисной учётной записи ci:ci-deployer и её токена"
    kubectl -n ci delete secret ci-deployer-token --ignore-not-found >&2
    kubectl -n ci delete serviceaccount ci-deployer --ignore-not-found >&2
fi

SERVER="$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')"
CA="$(kubectl config view --minify --raw -o jsonpath='{.clusters[0].cluster.certificate-authority-data}')"
cat <<VARS
# Переменные окружения GitHub ${ENV_NAME} (Settings → Environments → ${ENV_NAME} →
# Environment variables) — для scripts/ci-kubeconfig.sh; секрет KUBE_CONFIG удалить:
#   gh variable set KUBE_API_SERVER --env ${ENV_NAME} --body '${SERVER}'
#   gh variable set KUBE_CA_DATA --env ${ENV_NAME} --body '<значение ниже>'
#   gh variable set KUBE_OIDC_AUDIENCE --env ${ENV_NAME} --body '${AUDIENCE}'
#   gh secret delete KUBE_CONFIG --env ${ENV_NAME}
KUBE_API_SERVER=${SERVER}
KUBE_CA_DATA=${CA}
KUBE_OIDC_AUDIENCE=${AUDIENCE}
CI_USER=${CI_USER}
VARS
