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
#   KUBECONFIG=~/.kube/alveola-staging.yaml deploy/ci/ci-deployer.sh staging <owner>/<repo> alveola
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

# Правила staging сверх общих: exec в под приложения (служебные
# подкоманды E2E, R0.10.2), чтение одного Secret load-staging (подготовка
# нагрузки, R0.10.5).
STAGING_RULES=""
if [[ "$ENV_NAME" == "staging" ]]; then
    STAGING_RULES="$(cat <<'RULES'
  - apiGroups: [""]
    resources: [pods/exec]
    verbs: [create]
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
