#!/usr/bin/env bash
#
# Синее-зелёное развёртывание монолита в prod (R0.10.5;
# 11-cicd-and-environments.md, раздел 3.2: потребители сообщений
# выкатываются переключением, а не по доле трафика). Чарт
# deploy/helm/alveola в режиме rollout.strategy=blueGreen держит два
# Deployment — alveola-blue и alveola-green; Service alveola направляет
# трафик в активный слот, alveola-preview — в неактивный.
#
# Использование (KUBECONFIG — кластер prod; в CI — учётная запись
# ci-deployer, R0.0.4, шаг 7):
#   scripts/blue-green.sh status
#   IMAGE=… IMAGE_TAG=<SHA> [IMAGE_DIGEST=sha256:…] scripts/blue-green.sh deploy
#   scripts/blue-green.sh smoke
#   scripts/blue-green.sh switch
#   scripts/blue-green.sh rollback
#   scripts/blue-green.sh finalize
#
# Порядок выката (make deploy-prod = deploy → smoke → switch):
#   deploy    миграции схемы (хук чарта, только расширение — 11-cicd,
#             раздел 3.1: прежняя версия работает на новой схеме) и
#             новая версия в неактивном слоте; ждёт готовности его подов;
#             трафик не трогает
#   smoke     проверка неактивного слота через alveola-preview: готовность,
#             веб-клиент и его заголовки, ответ API (первая установка —
#             единственного слота через Service alveola)
#   switch    трафик — в неактивный слот (смена селектора Service);
#             прежний слот остаётся запущенным: откат — мгновенный
#             (первая установка — переключать некуда, ничего не делает)
#   rollback  трафик — назад в прежний слот (если он выключен — сначала
#             включается и ждёт готовности)
#   finalize  выключить неактивный слот (0 реплик) после окна наблюдения
#
# Переменные:
#   NAMESPACE      пространство имён (gateway, R2.1.1)
#   RELEASE        выпуск Helm (alveola)
#   CHART          чарт (deploy/helm/alveola)
#   VALUES         файлы значений через пробел (deploy/helm/alveola/values-prod.yaml)
#   HELM           команда helm (helm)
#   HELM_DRIVER    хранилище выпусков Helm (configmap — как в Makefile:
#                  учётная запись конвейера не читает Secret, R0.0.4)
#   TIMEOUT        предел ожидания операций Helm (10m)

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
NS="${NAMESPACE:-gateway}"
RELEASE="${RELEASE:-alveola}"
CHART="${CHART:-$ROOT/deploy/helm/alveola}"
VALUES="${VALUES:-$ROOT/deploy/helm/alveola/values-prod.yaml}"
HELM="${HELM:-helm}"
TIMEOUT="${TIMEOUT:-10m}"
# Выпуски — в ConfigMap (Makefile, R0.3.9): запуск скрипта без make видит
# те же выпуски, что задание конвейера.
export HELM_DRIVER="${HELM_DRIVER:-configmap}"

log() { printf '==> %s\n' "$*" >&2; }
die() { printf 'blue-green.sh: %s\n' "$*" >&2; exit 1; }
k() { kubectl -n "$NS" "$@"; }

other() { if [[ "$1" == "blue" ]]; then echo green; else echo blue; fi; }

# active — слот, на который указывает Service alveola; пусто — выпуска нет.
active() { k get service "$RELEASE" -o 'jsonpath={.spec.selector.alveola\.ru/slot}' 2>/dev/null || true; }

replicas() { k get deployment "$RELEASE-$1" -o 'jsonpath={.spec.replicas}' 2>/dev/null || echo 0; }

# first_install — выпуск только что установлен (ревизия 1): второй слот ещё
# не включался, и make deploy-prod проверяет и оставляет активным
# единственный слот, а не падает на smoke.
first_install() {
    [[ "$("$HELM" status "$RELEASE" -n "$NS" -o yaml 2>/dev/null | awk '/^version:/ {print $2}')" == "1" ]]
}

values_args() {
    local f
    for f in $VALUES; do printf -- '-f\n%s\n' "$f"; done
}

# helm_upgrade — изменение выпуска: значения прошлого выпуска и файлы
# VALUES (--reset-then-reuse-values) плюс изменения команды.
helm_upgrade() {
    local args=() arg
    while IFS= read -r arg; do args+=("$arg"); done < <(values_args)
    "$HELM" upgrade --install "$RELEASE" "$CHART" -n "$NS" "${args[@]}" \
        --reset-then-reuse-values --wait --timeout "$TIMEOUT" --history-max 20 "$@"
}

cmd_status() {
    local a s
    a="$(active)"
    [[ -n "$a" ]] || { echo "выпуска $RELEASE в режиме blueGreen нет"; return 0; }
    echo "активный слот: $a (Service $RELEASE), неактивный: $(other "$a") (Service $RELEASE-preview)"
    for s in blue green; do
        printf '  %-5s реплик %s, готово %s, образ %s\n' "$s" "$(replicas "$s")" \
            "$(k get deployment "$RELEASE-$s" -o 'jsonpath={.status.readyReplicas}' 2>/dev/null || true)" \
            "$(k get deployment "$RELEASE-$s" -o 'jsonpath={.spec.template.spec.containers[0].image}' 2>/dev/null || true)"
    done
}

cmd_deploy() {
    : "${IMAGE:?IMAGE — репозиторий образа (cr.selcloud.ru/alveola/alveola)}"
    : "${IMAGE_TAG:?IMAGE_TAG — SHA коммита, образ которого прошёл staging}"
    local a target digest="${IMAGE_DIGEST:-}"
    a="$(active)"
    if [[ -z "$a" ]]; then
        # Первая установка: синий слот активен сразу, трафика ещё нет.
        log "первая установка: слот blue, образ ${IMAGE}:${IMAGE_TAG}"
        helm_upgrade --rollback-on-failure \
            --set image.repository="$IMAGE" --set image.tag="$IMAGE_TAG" --set image.digest="$digest" \
            --set rollout.activeSlot=blue \
            --set rollout.slots.blue.enabled=true --set rollout.slots.blue.tag="$IMAGE_TAG" \
            --set rollout.slots.blue.digest="$digest" \
            --set rollout.slots.green.enabled=false
        return
    fi
    target="$(other "$a")"
    log "активный слот ${a}; новая версия ${IMAGE}:${IMAGE_TAG} — в слот ${target}"
    # Миграции — хук pre-upgrade образом новой версии (image.*): до того,
    # как она получит трафик, и пока прежняя версия работает. Отказ хука
    # или неготовность подов слота — откат выпуска; трафик не менялся.
    helm_upgrade --rollback-on-failure \
        --set image.repository="$IMAGE" --set image.tag="$IMAGE_TAG" --set image.digest="$digest" \
        --set "rollout.slots.${target}.enabled=true" --set "rollout.slots.${target}.tag=${IMAGE_TAG}" \
        --set "rollout.slots.${target}.digest=${digest}"
    k rollout status "deployment/$RELEASE-$target" --timeout="$TIMEOUT"
}

# smoke — проверка неактивного слота до переключения: тот же процесс, что
# получит трафик, через Service alveola-preview.
cmd_smoke() {
    local a target svc="${RELEASE}-preview" pf port_http=18900 port_ops=18909 fail=0 h
    a="$(active)"
    [[ -n "$a" ]] || die "выпуска нет"
    target="$(other "$a")"
    if [[ "$(replicas "$target")" -eq 0 ]]; then
        first_install || die "слот ${target} выключен: сначала deploy"
        target="$a"
        svc="$RELEASE"
    fi
    log "проверка слота ${target} через Service ${svc}"
    k port-forward "service/${svc}" "${port_http}:8000" "${port_ops}:9090" >/dev/null 2>&1 &
    pf=$!
    trap 'kill "$pf" 2>/dev/null || true' RETURN
    for _ in $(seq 1 30); do
        curl -fsS -o /dev/null "http://127.0.0.1:${port_ops}/readyz" 2>/dev/null && break
        sleep 1
    done
    check() { # описание, образец (шаблон оболочки), фактическое значение
        # shellcheck disable=SC2053 # образец — намеренно шаблон (*no-cache*)
        if [[ "$3" == $2 ]]; then
            printf '  ok    %s: %s\n' "$1" "$3"
        else
            printf '  ОШИБКА %s: ожидалось %s, получено %s\n' "$1" "$2" "$3"
            fail=1
        fi
    }
    check "готовность /readyz" "200" "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:${port_ops}/readyz")"
    h="$(curl -s -D - -o /dev/null "http://127.0.0.1:${port_http}/")"
    check "веб-клиент /" "*200*" "$(printf '%s' "$h" | head -1 | tr -d '\r')"
    check "CSP веб-клиента" "*default-src 'self'*" "$(printf '%s' "$h" | grep -i '^content-security-policy:' | tr -d '\r')"
    h="$(curl -s -D - -o /dev/null "http://127.0.0.1:${port_http}/sw.js")"
    check "sw.js Cache-Control" "*no-cache*" "$(printf '%s' "$h" | grep -i '^cache-control:' | tr -d '\r')"
    h="$(curl -s -D - -o /dev/null "http://127.0.0.1:${port_http}/manifest.webmanifest")"
    check "MIME манифеста" "*application/manifest+json*" "$(printf '%s' "$h" | grep -i '^content-type:' | tr -d '\r')"
    check "API без сессии /api/v1/me" "401" "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:${port_http}/api/v1/me")"
    ((fail == 0)) || die "слот ${target} не прошёл проверку: трафик не переключается"
}

cmd_switch() {
    local a target
    a="$(active)"
    [[ -n "$a" ]] || die "выпуска нет"
    target="$(other "$a")"
    if [[ "$(replicas "$target")" -eq 0 ]] && first_install; then
        log "первая установка: трафик уже на слоте ${a}, переключать некуда"
        return 0
    fi
    [[ "$(replicas "$target")" -gt 0 ]] || die "слот ${target} выключен: переключать некуда"
    k rollout status "deployment/$RELEASE-$target" --timeout="$TIMEOUT"
    log "трафик: ${a} → ${target}"
    # Без хуков: миграции уже выполнены на deploy.
    helm_upgrade --no-hooks --set rollout.activeSlot="$target"
    log "активный слот ${target}; прежний ${a} работает до finalize — откат: rollback"
}

cmd_rollback() {
    local a target
    a="$(active)"
    [[ -n "$a" ]] || die "выпуска нет"
    target="$(other "$a")"
    if [[ "$(replicas "$target")" -eq 0 ]]; then
        log "слот ${target} выключен — включение прежней версии"
        helm_upgrade --no-hooks --set "rollout.slots.${target}.enabled=true"
        k rollout status "deployment/$RELEASE-$target" --timeout="$TIMEOUT"
    fi
    log "откат трафика: ${a} → ${target}"
    helm_upgrade --no-hooks --set rollout.activeSlot="$target"
}

cmd_finalize() {
    local a target
    a="$(active)"
    [[ -n "$a" ]] || die "выпуска нет"
    target="$(other "$a")"
    log "выключение неактивного слота ${target} (активный — ${a})"
    helm_upgrade --no-hooks --set "rollout.slots.${target}.enabled=false"
}

case "${1:-}" in
    status) cmd_status ;;
    deploy) cmd_deploy ;;
    smoke) cmd_smoke ;;
    switch) cmd_switch ;;
    rollback) cmd_rollback ;;
    finalize) cmd_finalize ;;
    *) awk 'NR > 2 && /^set -euo/ { exit } NR > 2 { sub(/^# ?/, ""); print }' "$0" >&2; exit 2 ;;
esac
