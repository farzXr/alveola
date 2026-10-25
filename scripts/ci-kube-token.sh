#!/usr/bin/env bash
#
# Модуль учётных данных kubectl и helm (exec credential plugin) для
# заданий GitHub Actions (R1.8.1; M-65 08-threat-model-and-data-protection.md):
# OIDC-токен задания вместо бессрочного токена учётной записи ci-deployer.
# Токен выпускает GitHub на время задания (переменные
# ACTIONS_ID_TOKEN_REQUEST_URL и ACTIONS_ID_TOKEN_REQUEST_TOKEN появляются
# только при «permissions: id-token: write»), API-сервер кластера проверяет
# его как токен своего OIDC-провайдера (Selectel: «Доступ к кластеру через
# OIDC-провайдера», deploy/ci/ci-deployer.sh). Аудитория — Client ID
# провайдера кластера (KUBE_OIDC_AUDIENCE).
#
# kubectl вызывает модуль сам (scripts/ci-kubeconfig.sh) и повторяет вызов,
# когда срок из expirationTimestamp истёк: выкат дольше срока токена GitHub
# получает новый токен без участия задания.
#
# Вывод — ExecCredential client.authentication.k8s.io/v1 в stdout; ошибки —
# в stderr. Нужны curl и jq (есть на раннерах ubuntu).

set -euo pipefail

: "${ACTIONS_ID_TOKEN_REQUEST_URL:?нет ACTIONS_ID_TOKEN_REQUEST_URL: заданию нужны permissions: id-token: write}"
: "${ACTIONS_ID_TOKEN_REQUEST_TOKEN:?нет ACTIONS_ID_TOKEN_REQUEST_TOKEN: заданию нужны permissions: id-token: write}"
: "${KUBE_OIDC_AUDIENCE:?нет KUBE_OIDC_AUDIENCE: Client ID OIDC-провайдера кластера}"

# Значение аудитории — в параметре запроса, поэтому кодируется.
audience="$(jq -rn --arg v "$KUBE_OIDC_AUDIENCE" '$v|@uri')"
response="$(curl -sSf --retry 3 --max-time 30 \
    -H "Authorization: bearer ${ACTIONS_ID_TOKEN_REQUEST_TOKEN}" \
    "${ACTIONS_ID_TOKEN_REQUEST_URL}&audience=${audience}")"
token="$(jq -er '.value' <<<"$response")"

# Срок — из утверждения exp: kubectl не повторяет запрос токена, пока
# expirationTimestamp не наступил. Часть JWT — base64url без выравнивания.
payload="$(cut -d. -f2 <<<"$token" | tr '_-' '/+')"
while (( ${#payload} % 4 )); do payload+="="; done
exp="$(base64 -d <<<"$payload" 2>/dev/null | jq -er '.exp')"
expires="$(jq -rn --argjson t "$exp" '$t|todate')"

jq -n --arg token "$token" --arg expires "$expires" '{
    apiVersion: "client.authentication.k8s.io/v1",
    kind: "ExecCredential",
    status: {token: $token, expirationTimestamp: $expires}
}'
