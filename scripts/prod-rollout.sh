#!/usr/bin/env bash
#
# Выкат монолита в prod (R2.5.7; 11-cicd-and-environments.md, раздел 3.2):
# Rollout alveola со стратегией blueGreen (чарт deploy/helm/alveola,
# values-prod.yaml). Переключение, анализ до переключения и удержание
# прежней версии делает контроллер Argo Rollouts; скрипт — выпуск Helm,
# проверка новой версии через alveola-preview и ожидание результата.
# Заменяет scripts/blue-green.sh (слоты alveola-blue/alveola-green R0.10.5).
#
# Использование (KUBECONFIG — кластер prod; в CI — учётная запись
# ci-deployer, R0.0.4, шаг 7):
#   IMAGE=… IMAGE_TAG=<SHA> [IMAGE_DIGEST=sha256:…] scripts/prod-rollout.sh deploy
#   scripts/prod-rollout.sh status
#   scripts/prod-rollout.sh rollback
#   scripts/prod-rollout.sh abort
#
#   deploy    миграции схемы (хук чарта, только расширение — 11-cicd,
#             раздел 3.1) и новая версия рядом с прежней; проверка через
#             alveola-preview (готовность, веб-клиент, API) — пока идёт
#             анализ до переключения; затем ожидание: контроллер
#             переключает Service alveola после анализа. Отказ проверки
#             или анализа — прерывание выката и откат выпуска Helm:
#             трафик не менялся. Первый выкат после слотов R0.10.5 —
#             слоты сохраняются до готовности Rollout и затем удаляются;
#             у нового Rollout нет прежней версии, и контроллер
#             переключает без анализа — поэтому первый выкат — образом,
#             который уже работает в активном слоте (13-runbook, 4.57)
#   status    фаза, версии (хеши шаблона), образы, сообщение контроллера
#   rollback  прежний выпуск Helm (без хуков): в окне удержания
#             (scaleDownDelaySeconds, 15 минут) прежняя версия ещё
#             запущена, и rollbackWindow переключает на неё без анализа
#   abort     прервать идущий выкат: трафик остаётся на прежней версии
#
# Переменные:
#   NAMESPACE      пространство имён (gateway, R2.1.1)
#   RELEASE        выпуск Helm и Rollout (alveola)
#   CHART          чарт (deploy/helm/alveola)
#   VALUES         файлы значений через пробел (deploy/helm/alveola/values-prod.yaml)
#   HELM           команда helm (helm)
#   HELM_DRIVER    хранилище выпусков Helm (configmap — как в Makefile:
#                  учётная запись конвейера не читает Secret, R0.0.4)
#   TIMEOUT        предел ожидания операций Helm (10m)
#   ROLLOUT_WAIT   предел ожидания выката, с (1800: анализ — до 7 минут)

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
NS="${NAMESPACE:-gateway}"
RELEASE="${RELEASE:-alveola}"
CHART="${CHART:-$ROOT/deploy/helm/alveola}"
VALUES="${VALUES:-$ROOT/deploy/helm/alveola/values-prod.yaml}"
HELM="${HELM:-helm}"
TIMEOUT="${TIMEOUT:-10m}"
ROLLOUT_WAIT="${ROLLOUT_WAIT:-1800}"
export HELM_DRIVER="${HELM_DRIVER:-configmap}"

log() { printf '==> %s\n' "$*" >&2; }
die() { printf 'prod-rollout.sh: %s\n' "$*" >&2; exit 1; }
k() { kubectl -n "$NS" "$@"; }
ro() { k get "rollout.argoproj.io/$RELEASE" -o "jsonpath=$1" 2>/dev/null || true; }

# observed — контроллер обработал текущую спецификацию (observedGeneration
# у Rollout — строка).
observed() { [[ "$(ro '{.status.observedGeneration}')" == "$(ro '{.metadata.generation}')" ]]; }

# wait_rollout — до фазы Healthy (0) либо Degraded (1: прерван анализом
# или проверкой, либо не стал готов за progressDeadlineSeconds).
wait_rollout() {
    local deadline=$((SECONDS + ROLLOUT_WAIT)) phase=""
    while ((SECONDS < deadline)); do
        if observed; then
            phase="$(ro '{.status.phase}')"
            case "$phase" in
                Healthy) log "Rollout $RELEASE: Healthy, версия $(ro '{.status.stableRS}')"; return 0 ;;
                Degraded) log "Rollout $RELEASE: Degraded — $(ro '{.status.message}')"; return 1 ;;
            esac
        fi
        sleep 5
    done
    log "Rollout $RELEASE: не завершён за ${ROLLOUT_WAIT} с (фаза ${phase:-?}: $(ro '{.status.message}'))"
    return 1
}

values_args() {
    local f
    for f in $VALUES; do printf -- '-f\n%s\n' "$f"; done
}

abort() {
    k patch "rollout.argoproj.io/$RELEASE" --subresource=status --type=merge -p '{"status":{"abort":true}}' >&2
}

# rollback — прежний выпуск Helm без хуков (миграции не откатываются:
# схема — расширение, прежняя версия на ней работает).
rollback() {
    log "откат выпуска $RELEASE к прежней ревизии"
    "$HELM" rollback "$RELEASE" -n "$NS" --no-hooks --wait=legacy --timeout "$TIMEOUT" >&2
    wait_rollout
}

# smoke — новая версия через Service alveola-preview: тот же процесс,
# что получит трафик после анализа.
smoke() {
    local svc="$1" pf port_http=18900 port_ops=18909 fail=0 h ok=0
    log "проверка новой версии через Service ${svc}"
    k port-forward "service/${svc}" "${port_http}:8000" "${port_ops}:9090" >/dev/null 2>&1 &
    pf=$!
    trap 'kill "$pf" 2>/dev/null || true' RETURN
    for _ in $(seq 1 60); do
        if curl -fsS -o /dev/null "http://127.0.0.1:${port_ops}/readyz" 2>/dev/null; then ok=1; break; fi
        sleep 2
    done
    ((ok == 1)) || { log "  ОШИБКА /readyz не ответил за 120 с"; return 1; }
    check() { # описание, образец (шаблон оболочки), фактическое значение
        # shellcheck disable=SC2053 # образец — намеренно шаблон (*no-cache*)
        if [[ "$3" == $2 ]]; then
            printf '  ok    %s: %s\n' "$1" "$3" >&2
        else
            printf '  ОШИБКА %s: ожидалось %s, получено %s\n' "$1" "$2" "$3" >&2
            fail=1
        fi
    }
    h="$(curl -s -D - -o /dev/null "http://127.0.0.1:${port_http}/")"
    check "веб-клиент /" "*200*" "$(printf '%s' "$h" | head -1 | tr -d '\r')"
    check "CSP веб-клиента" "*default-src 'self'*" "$(printf '%s' "$h" | grep -i '^content-security-policy:' | tr -d '\r')"
    h="$(curl -s -D - -o /dev/null "http://127.0.0.1:${port_http}/sw.js")"
    check "sw.js Cache-Control" "*no-cache*" "$(printf '%s' "$h" | grep -i '^cache-control:' | tr -d '\r')"
    h="$(curl -s -D - -o /dev/null "http://127.0.0.1:${port_http}/manifest.webmanifest")"
    check "MIME манифеста" "*application/manifest+json*" "$(printf '%s' "$h" | grep -i '^content-type:' | tr -d '\r')"
    check "API без сессии /api/v1/me" "401" "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:${port_http}/api/v1/me")"
    ((fail == 0))
}

cmd_status() {
    local rs
    [[ -n "$(ro '{.metadata.name}')" ]] || { echo "Rollout $RELEASE в $NS нет"; return 0; }
    echo "фаза: $(ro '{.status.phase}') $(ro '{.status.message}')"
    echo "стабильная версия: $(ro '{.status.stableRS}'), текущая: $(ro '{.status.currentPodHash}')"
    echo "Service $RELEASE → $(ro '{.status.blueGreen.activeSelector}'), $RELEASE-preview → $(ro '{.status.blueGreen.previewSelector}')"
    for rs in $(k get replicaset -l "app.kubernetes.io/instance=$RELEASE,app.kubernetes.io/component=server" -o name); do
        printf '  %s реплик %s, готово %s, образ %s\n' "${rs#*/}" \
            "$(k get "$rs" -o 'jsonpath={.spec.replicas}')" "$(k get "$rs" -o 'jsonpath={.status.readyReplicas}')" \
            "$(k get "$rs" -o 'jsonpath={.spec.template.spec.containers[0].image}')"
    done
}

cmd_deploy() {
    : "${IMAGE:?IMAGE — репозиторий образа (cr.selcloud.ru/alveola/alveola)}"
    : "${IMAGE_TAG:?IMAGE_TAG — SHA коммита, образ которого прошёл staging}"
    local args=() arg legacy=() s first=0
    while IFS= read -r arg; do args+=("$arg"); done < <(values_args)
    # Переход со слотов R0.10.5: Deployment слотов остаются (Helm не
    # удаляет объект с resource-policy keep) и обслуживают трафик, пока
    # Rollout не станет готов, — затем удаляются.
    for s in blue green; do
        if k get deployment "$RELEASE-$s" >/dev/null 2>&1; then
            legacy+=("$RELEASE-$s")
            k annotate deployment "$RELEASE-$s" helm.sh/resource-policy=keep --overwrite >&2
        fi
    done
    [[ -n "$(ro '{.metadata.name}')" ]] || first=1
    log "выкат ${IMAGE}:${IMAGE_TAG} (Rollout $RELEASE, $NS)"
    # Миграции — хук pre-upgrade образом новой версии; отказ хука или
    # неготовность прочих объектов — откат выпуска, Rollout не менялся.
    # --wait=legacy: готовность Rollout Helm не оценивает — ниже.
    "$HELM" upgrade --install "$RELEASE" "$CHART" -n "$NS" ${args[@]+"${args[@]}"} \
        --set image.repository="$IMAGE" --set image.tag="$IMAGE_TAG" --set image.digest="${IMAGE_DIGEST:-}" \
        --rollback-on-failure --wait=legacy --timeout "$TIMEOUT" --history-max 20 >&2
    local deadline=$((SECONDS + 120))
    until observed; do ((SECONDS < deadline)) || die "контроллер не обработал Rollout за 120 с"; sleep 2; done
    # Новая версия ждёт анализа рядом с прежней: проверка через preview.
    # Первый выкат — прежней нет, контроллер переключает сразу: проверка
    # через alveola после готовности.
    if ((first == 0)) && [[ "$(ro '{.status.currentPodHash}')" != "$(ro '{.status.stableRS}')" ]]; then
        if ! smoke "$RELEASE-preview"; then
            log "проверка не пройдена: прерывание выката"
            abort
            rollback || true
            die "новая версия не прошла проверку; трафик на прежней"
        fi
    fi
    if ! wait_rollout; then
        rollback || true
        die "выкат прерван ($(ro '{.status.message}')); выпуск возвращён к прежней ревизии"
    fi
    if ((first == 1)); then
        smoke "$RELEASE" || die "версия не прошла проверку после первой установки: make prod-rollback"
    fi
    if ((${#legacy[@]} > 0)); then
        log "удаление слотов R0.10.5: ${legacy[*]}"
        k delete deployment "${legacy[@]}" >&2
    fi
}

case "${1:-}" in
    status) cmd_status ;;
    deploy) cmd_deploy ;;
    rollback) rollback ;;
    abort) abort ;;
    *) awk 'NR > 2 && /^set -euo/ { exit } NR > 2 { sub(/^# ?/, ""); print }' "$0" >&2; exit 2 ;;
esac
