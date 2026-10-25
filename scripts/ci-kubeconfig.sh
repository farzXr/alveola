#!/usr/bin/env bash
#
# kubeconfig задания GitHub Actions без секрета (R1.8.1; M-65): адрес и
# корень API-сервера — переменные окружения GitHub (vars, не secrets —
# это не учётные данные), учётные данные — модуль scripts/ci-kube-token.sh,
# который на каждый запрос токена берёт OIDC-токен задания. Прежний секрет
# окружения KUBE_CONFIG (бессрочный токен ci-deployer, R0.0.4) не нужен.
#
# Использование (шаг задания с permissions: id-token: write):
#   scripts/ci-kubeconfig.sh "$RUNNER_TEMP/kube/config"
#   echo "KUBECONFIG=$RUNNER_TEMP/kube/config" >> "$GITHUB_ENV"
#
# Переменные:
#   KUBE_API_SERVER     адрес API-сервера (https://…:6443)
#   KUBE_CA_DATA        корень API-сервера, base64 (certificate-authority-data
#                       административного kubeconfig)
#   KUBE_OIDC_AUDIENCE  Client ID OIDC-провайдера кластера (alveola-staging,
#                       alveola-prod) — аудитория токена
#   KUBE_NAMESPACE      пространство имён по умолчанию (gateway, R2.1.1)
# Значения выводит deploy/ci/ci-deployer.sh.

set -euo pipefail

out="${1:?использование: $0 <путь kubeconfig>}"
: "${KUBE_API_SERVER:?нет KUBE_API_SERVER (переменная окружения GitHub, deploy/ci/ci-deployer.sh)}"
: "${KUBE_CA_DATA:?нет KUBE_CA_DATA (переменная окружения GitHub, deploy/ci/ci-deployer.sh)}"
: "${KUBE_OIDC_AUDIENCE:?нет KUBE_OIDC_AUDIENCE (переменная окружения GitHub, deploy/ci/ci-deployer.sh)}"
namespace="${KUBE_NAMESPACE:-gateway}"
plugin="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/ci-kube-token.sh"

install -d -m 700 "$(dirname "$out")"
umask 077
# Аудитория передаётся модулю через env kubeconfig: kubectl и helm
# вызывают его с окружением своего процесса и этими переменными сверху.
cat > "$out" <<KCFG
apiVersion: v1
kind: Config
clusters:
  - name: alveola
    cluster:
      server: ${KUBE_API_SERVER}
      certificate-authority-data: ${KUBE_CA_DATA}
users:
  - name: github-actions
    user:
      exec:
        apiVersion: client.authentication.k8s.io/v1
        command: ${plugin}
        env:
          - name: KUBE_OIDC_AUDIENCE
            value: ${KUBE_OIDC_AUDIENCE}
        interactiveMode: Never
        provideClusterInfo: false
contexts:
  - name: alveola
    context:
      cluster: alveola
      user: github-actions
      namespace: ${namespace}
current-context: alveola
KCFG
echo "kubeconfig: $out (OIDC GitHub Actions, аудитория ${KUBE_OIDC_AUDIENCE})" >&2
