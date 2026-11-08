#!/usr/bin/env bash
#
# Переигрывание очереди неразобранных на Kafka (13-runbook.md, раздел
# 4.10; R2.5.7): разовое задание образа приложения с подкомандой
# alveola dlq replay. Владелец подкоманды — это задание, а не процесс
# serve: с R2.5.6 в staging пода монолита нет, а в prod задание не зависит
# от того, какая версия Rollout сейчас активна.
#
# Задание получает только то, что нужно подкоманде: CA кластера Kafka и
# пароль принципала dlq-replay (ключи Secret alveola-kafka, install.sh);
# к PostgreSQL подкоманда не подключается — строка подключения в задании
# служебная, без пароля (pg.dsn обязателен при загрузке конфигурации).
# Метки — выпуска alveola: сетевая политика чарта открывает поду DNS и
# слушатель Kafka 9093, а networkPolicyPeers слушателя — его подам
# (deploy/staging/kafka.yaml).
#
# Использование (KUBECONFIG — кластер окружения; сначала подсчёт, затем
# то же окно с --apply):
#   APP_ENV=staging scripts/dlq-replay.sh --topic telemetry.validated.v1 \
#       --from 2026-11-01T10:00:00Z --to 2026-11-01T11:00:00Z --consumer monitoring.readings
#   APP_ENV=staging scripts/dlq-replay.sh … --apply --rate 50
#
# Переменные:
#   APP_ENV     окружение (staging, prod) — app.env конфигурации; обязательна
#   NAMESPACE   пространство имён приложения (gateway)
#   IMAGE       образ приложения; по умолчанию — образ процесса serve
#               (Rollout или Deployment alveola), иначе — приложения
#               ArgoCD alveola (staging: image.repository и image.tag)
#   BROKERS     адреса Kafka (alveola-kafka-bootstrap.telemetry.svc:9093)
#   SCHEMA_REGISTRY
#               адрес реестра схем (http://schema-registry.telemetry.svc:8080;
#               конфигурация вне dev без него не загружается)
#   TIMEOUT     предел ожидания задания, с (3600)

set -euo pipefail

NS="${NAMESPACE:-gateway}"
BROKERS="${BROKERS:-alveola-kafka-bootstrap.telemetry.svc:9093}"
SCHEMA_REGISTRY="${SCHEMA_REGISTRY:-http://schema-registry.telemetry.svc:8080}"
TIMEOUT="${TIMEOUT:-3600}"

log() { printf '==> %s\n' "$*" >&2; }
die() { printf 'dlq-replay.sh: %s\n' "$*" >&2; exit 1; }

[[ $# -gt 0 ]] || { awk 'NR > 2 && /^set -euo/ { exit } NR > 2 { sub(/^# ?/, ""); print }' "$0" >&2; exit 2; }
case "${APP_ENV:-}" in
    staging | prod) ;;
    *) die "APP_ENV: staging или prod" ;;
esac

image="${IMAGE:-}"
if [[ -z "$image" ]]; then
    for kind in rollout.argoproj.io deployment; do
        image="$(kubectl -n "$NS" get "$kind/alveola" -o 'jsonpath={.spec.template.spec.containers[?(@.name=="alveola")].image}' 2>/dev/null || true)"
        [[ -n "$image" ]] && break
    done
fi
if [[ -z "$image" ]]; then
    p='{.spec.source.helm.parameters[?(@.name=="image.%s")].value}'
    # shellcheck disable=SC2059 # шаблон jsonpath с одним %s
    repo="$(kubectl -n argocd get application alveola -o "jsonpath=$(printf "$p" repository)" 2>/dev/null || true)"
    # shellcheck disable=SC2059
    tag="$(kubectl -n argocd get application alveola -o "jsonpath=$(printf "$p" tag)" 2>/dev/null || true)"
    [[ -n "$tag" ]] && image="${repo:-cr.selcloud.ru/alveola/alveola}:${tag}"
fi
[[ -n "$image" ]] || die "образ приложения не найден: задайте IMAGE"

# Аргументы подкоманды — массивом JSON (кавычки и пробелы — как есть).
args_json="$(python3 -c 'import json, sys; print(json.dumps(["dlq", "replay"] + sys.argv[1:]))' "$@")"
job="dlq-replay-$(date -u +%Y%m%d%H%M%S)"
log "задание ${job}: ${image} dlq replay $*"
python3 - "$job" "$image" "$args_json" "$APP_ENV" "$BROKERS" "$SCHEMA_REGISTRY" <<'PY' | kubectl -n "$NS" apply -f - >/dev/null
import json, sys
job, image, args, env, brokers, registry = (sys.argv[1], sys.argv[2], json.loads(sys.argv[3]), sys.argv[4],
                                           sys.argv[5], sys.argv[6])
labels = {"app.kubernetes.io/name": "alveola", "app.kubernetes.io/instance": "alveola",
          "app.kubernetes.io/component": "dlq-replay"}
envs = {
    "ALVEOLA_APP__ENV": env,
    "ALVEOLA_BUS__DRIVER": "kafka",
    "ALVEOLA_KAFKA__BROKERS": brokers,
    "ALVEOLA_KAFKA__CA_FILE": "/etc/alveola/kafka/ca.crt",
    "ALVEOLA_KAFKA__CREDENTIALS_DIR": "/etc/alveola/kafka",
    "ALVEOLA_KAFKA__SCHEMA_REGISTRY_URL": registry,
    # Подкоманда к PostgreSQL не подключается; без пароля.
    "ALVEOLA_PG__DSN": "postgres://dlq-replay@pg.invalid/alveola",
}
container = {
    "name": "alveola", "image": image, "imagePullPolicy": "IfNotPresent", "args": args,
    "env": [{"name": k, "value": v} for k, v in envs.items()]
           + [{"name": "ALVEOLA_APP__INSTANCE_ID", "valueFrom": {"fieldRef": {"fieldPath": "metadata.name"}}}],
    "volumeMounts": [{"name": "kafka", "mountPath": "/etc/alveola/kafka", "readOnly": True}],
    "resources": {"requests": {"cpu": "50m", "memory": "64Mi"}, "limits": {"cpu": "500m", "memory": "256Mi"}},
    "securityContext": {"allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True, "runAsNonRoot": True,
                        "runAsUser": 65532, "runAsGroup": 65532, "capabilities": {"drop": ["ALL"]},
                        "seccompProfile": {"type": "RuntimeDefault"}},
}
print(json.dumps({"apiVersion": "batch/v1", "kind": "Job", "metadata": {"name": job, "labels": labels},
    "spec": {"backoffLimit": 0, "ttlSecondsAfterFinished": 86400, "template": {
        "metadata": {"labels": labels},
        "spec": {"restartPolicy": "Never", "automountServiceAccountToken": False, "enableServiceLinks": False,
                 "imagePullSecrets": [{"name": "registry-pull"}],
                 "securityContext": {"runAsNonRoot": True, "seccompProfile": {"type": "RuntimeDefault"}},
                 "containers": [container],
                 "volumes": [{"name": "kafka", "secret": {"secretName": "alveola-kafka", "items": [
                     {"key": "ca.crt", "path": "ca.crt"}, {"key": "dlq-replay", "path": "dlq-replay"}]}}]}}}}))
PY
state=""
for _ in $(seq 1 $((TIMEOUT / 5))); do
    [[ "$(kubectl -n "$NS" get job "$job" -o 'jsonpath={.status.succeeded}')" == 1 ]] && { state=Complete; break; }
    [[ "$(kubectl -n "$NS" get job "$job" -o 'jsonpath={.status.failed}')" -ge 1 ]] 2>/dev/null && { state=Failed; break; }
    sleep 5
done
kubectl -n "$NS" logs "job/${job}" || true
[[ "$state" == Complete ]] || die "задание ${job}: ${state:-не завершено за ${TIMEOUT} с} (kubectl -n ${NS} describe job ${job})"
kubectl -n "$NS" delete job "$job" --wait=false >/dev/null
