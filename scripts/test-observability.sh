#!/usr/bin/env bash
#
# Проверка стека наблюдаемости на учебном кластере (R2.6.1; 13a, раздел 7):
# поднимает k3d с одним узлом, пространствами имён и сетевыми политиками
# платформы (deploy/staging/namespaces.yaml, networkpolicy.yaml), S3 стенда
# (RustFS) и ставит стек тем же deploy/observability/install.sh, что
# staging и prod, с малыми ресурсами (test/observability/values). Источник
# запросов — test/observability/emitter (пакеты otel и httpx приложения)
# в gateway с сетевой политикой чарта deploy/helm/alveola.
#
# Проверяется через API (Prometheus, Tempo, Loki, Grafana, Alertmanager):
#   - цели опроса и правила загружены, ошибок вычисления правил нет;
#   - exemplar гистограммы задержки несёт trace_id, трасса с этим trace_id
#     есть в Tempo, а записи журнала с ним — в Loki (корреляция метрика →
#     трасса → журнал), журнал размечен пространством имён;
#   - tail sampling: трассы с ошибкой сохранены, успешные — не все;
#   - ПДн: атрибуты с адресом почты вырезаны, телефоны и адреса в
#     значениях и теле записи замаскированы;
#   - Grafana: источники данных отвечают через прокси, ссылки exemplar и
#     derived fields сохранены, дашборды загружены;
#   - сетевые политики: Collector недоступен из пространства имён вне
#     перечня, данные проходят по разрешённым путям;
#   - US-802 (R2.6.2): при доле ответов 5xx ниже порога AL-GW-AVAIL молчит;
#     доля поднята выше порога (POST /emit источника) — оповещение
#     срабатывает в Prometheus за 5 минут, приходит в Alertmanager и
#     доставляется получателям: сводке состояния, мессенджеру дежурных и
#     (в часы реакции 08:00–23:00 МСК) вызову — их вебхуки на стенде
#     указывают на источник запросов.
#
# Нужны Docker, k3d, helm, kubectl, go, curl, python3 и доступ в интернет
# (образы чартов). kubeconfig пользователя не читается и не меняется:
# доступ к кластеру — файлом $OBS_STATE_DIR/kubeconfig.
#
# Переменные:
#   OBS_CLUSTER      имя кластера k3d (alveola-obs)
#   OBS_STATE_DIR    каталог состояния стенда (dist/test-observability)
#   OBS_K3S_IMAGE    образ k3s (rancher/k3s:v1.35.4-k3s1)
#   OBS_PORT_BASE    начало диапазона локальных портов port-forward (19130)
#   OBS_KEEP=1       не удалять кластер после проверки
#   OBS_REUSE=1      не пересоздавать кластер и стек (повторная проверка)

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CLUSTER="${OBS_CLUSTER:-alveola-obs}"
STATE="${OBS_STATE_DIR:-$ROOT/dist/test-observability}"
K3S_IMAGE="${OBS_K3S_IMAGE:-rancher/k3s:v1.35.4-k3s1}"
BASE="${OBS_PORT_BASE:-19130}"
RUSTFS_IMAGE=rustfs/rustfs:1.0.1
EMITTER_IMAGE=alveola-obs-emitter:dev
NS=observability

P_GRAFANA=$((BASE + 0))
P_LOKI=$((BASE + 1))
P_TEMPO=$((BASE + 2))
P_PROM=$((BASE + 3))
P_AM=$((BASE + 4))
P_EMIT=$((BASE + 5))

log() { printf '==> %s\n' "$*" >&2; }
failures=0
pass() { printf 'ok    %s\n' "$*"; }
fail() { printf 'FAIL  %s\n' "$*"; failures=$((failures + 1)); }

mkdir -p "$STATE"
export KUBECONFIG="$STATE/kubeconfig"

pf_pids=()
cleanup() {
    for p in ${pf_pids[@]+"${pf_pids[@]}"}; do kill "$p" 2>/dev/null || true; done
    if [[ "${OBS_KEEP:-}" == "1" ]]; then
        log "кластер оставлен: KUBECONFIG=$KUBECONFIG; удалить — k3d cluster delete $CLUSTER"
        return
    fi
    k3d cluster delete "$CLUSTER" >/dev/null 2>&1 || true
    docker image rm "$EMITTER_IMAGE" >/dev/null 2>&1 || true
}
trap cleanup EXIT

for p in $P_GRAFANA $P_LOKI $P_TEMPO $P_PROM $P_AM $P_EMIT; do
    if lsof -nP -iTCP:"$p" -sTCP:LISTEN >/dev/null 2>&1; then
        echo "порт $p занят: задайте OBS_PORT_BASE" >&2
        exit 1
    fi
done

# --- Кластер и стек -------------------------------------------------------

if [[ "${OBS_REUSE:-}" != "1" ]]; then
    k3d cluster delete "$CLUSTER" >/dev/null 2>&1 || true
    log "k3d $CLUSTER ($K3S_IMAGE), один узел; сетевые политики — контроллер k3s"
    k3d cluster create "$CLUSTER" --image "$K3S_IMAGE" --servers 1 --agents 0 --no-lb \
        --wait --timeout 300s \
        --kubeconfig-update-default=false --kubeconfig-switch-context=false \
        --k3s-arg "--disable=traefik@server:0" --k3s-arg "--disable=metrics-server@server:0" >&2
    k3d kubeconfig get "$CLUSTER" >"$KUBECONFIG"
    chmod 600 "$KUBECONFIG"

    log "образы стенда: RustFS и emitter"
    docker image inspect "$RUSTFS_IMAGE" >/dev/null 2>&1 || docker pull -q "$RUSTFS_IMAGE" >&2
    mkdir -p "$STATE/emitter"
    (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$(go env GOARCH)" \
        go build -trimpath -o "$STATE/emitter/emitter" ./test/observability/emitter)
    printf 'FROM scratch\nCOPY emitter /emitter\nUSER 65532\nENTRYPOINT ["/emitter"]\n' >"$STATE/emitter/Dockerfile"
    docker build -q -t "$EMITTER_IMAGE" "$STATE/emitter" >&2
    k3d image import -c "$CLUSTER" "$RUSTFS_IMAGE" "$EMITTER_IMAGE" >&2

    log "пространства имён и сетевые политики платформы"
    kubectl apply -f "$ROOT/deploy/staging/namespaces.yaml" >&2
    kubectl apply -f "$ROOT/deploy/staging/networkpolicy.yaml" >&2

    log "S3 стенда (RustFS) и бакеты"
    kubectl apply -f "$ROOT/test/observability/k8s/rustfs.yaml" >&2
    kubectl -n s3 rollout status deploy/rustfs --timeout=180s >&2
    for b in alveola-logs-test alveola-traces-test; do
        kubectl -n s3 exec deploy/rustfs -- curl -fsS -X PUT --aws-sigv4 "aws:amz:us-east-1:s3" \
            --user obs-test:obs-test-secret "http://127.0.0.1:443/$b" >&2
    done

    # install.sh повторяем при отказе: на перегруженной машине API k3s
    # рвёт соединение посреди helm install («http2: client connection
    # lost»); повторный запуск безопасен (секреты не перезаписываются,
    # выпуски обновляются).
    # Ключ вебхука сводки состояния install.sh копирует из Secret
    # приложения (gateway/alveola-app); получатели дежурных и сводки
    # состояния — приёмник уведомлений источника запросов (R2.6.2): с R2.5.6
    # сводку ведёт сервис admin, которого на стенде нет, — его адрес
    # заменяет OBS_STATUS_WEBHOOK_URL.
    kubectl -n gateway create secret generic alveola-app \
        --from-literal=ALVEOLA_STATUS__WEBHOOK_TOKEN=obs-test-token --dry-run=client -o yaml \
        | kubectl apply -f - >&2
    hook=http://alveola.gateway.svc:9090/alertmanager/webhook
    log "стек: deploy/observability/install.sh"
    for attempt in 1 2 3; do
        if OBS_S3_ENDPOINT=rustfs.s3.svc:443 OBS_S3_REGION=us-east-1 \
            OBS_S3_LOGS_BUCKET=alveola-logs-test OBS_S3_TRACES_BUCKET=alveola-traces-test \
            OBS_S3_ACCESS_KEY_ID=obs-test OBS_S3_SECRET_ACCESS_KEY=obs-test-secret \
            OBS_ONCALL_CALL_URL="$hook" OBS_ONCALL_CHAT_URL="$hook" OBS_TICKETS_URL="$hook" \
            OBS_STATUS_WEBHOOK_URL="$hook" \
            VALUES_OVERLAY_DIR="$ROOT/test/observability/values" HELM_TIMEOUT=15m \
            bash "$ROOT/deploy/observability/install.sh" >&2; then
            break
        fi
        [[ "$attempt" -lt 3 ]] || { echo "install.sh не прошёл с трёх попыток" >&2; exit 1; }
        log "install.sh: отказ, попытка $((attempt + 1))"
        sleep 10
    done

    log "emitter в gateway с сетевой политикой чарта"
    helm template alveola "$ROOT/deploy/helm/alveola" -n gateway -s templates/networkpolicy.yaml \
        -f "$ROOT/deploy/helm/alveola/values-staging.yaml" --set image.tag=test \
        | kubectl -n gateway apply -f - >&2
    kubectl apply -f "$ROOT/test/observability/k8s/emitter.yaml" >&2
    kubectl -n gateway rollout status deploy/alveola --timeout=120s >&2
fi

# --- Доступ к API -----------------------------------------------------------

forward() {
    local ns="$1" target="$2" ports="$3"
    kubectl -n "$ns" port-forward "$target" "$ports" >"$STATE/pf-${target//\//-}.log" 2>&1 &
    pf_pids+=("$!")
}
forward "$NS" svc/grafana "$P_GRAFANA:80"
forward "$NS" svc/loki "$P_LOKI:3100"
forward "$NS" svc/tempo "$P_TEMPO:3200"
forward "$NS" svc/prometheus "$P_PROM:9090"
forward "$NS" svc/alertmanager "$P_AM:9093"
forward gateway svc/alveola "$P_EMIT:9090"
for p in $P_GRAFANA $P_LOKI $P_TEMPO $P_PROM $P_AM $P_EMIT; do
    for _ in $(seq 1 50); do curl -s -o /dev/null "http://127.0.0.1:$p/" && break; sleep 0.2; done
done
GRAFANA_PASSWORD="$(kubectl -n "$NS" get secret grafana-admin -o jsonpath='{.data.admin-password}' | base64 -d)"

export P_GRAFANA P_LOKI P_TEMPO P_PROM P_AM P_EMIT GRAFANA_PASSWORD STATE ROOT

# Сбор данных: не меньше пяти ответов 500 (exemplar, трассы с ошибкой),
# ≥ 2 интервалов опроса и решение tail sampling (10 с) с запасом.
log "ожидание данных (до 4 мин)"
for _ in $(seq 1 48); do
    n="$(curl -s "http://127.0.0.1:$P_PROM/api/v1/query" --data-urlencode \
        'query=sum(http_server_request_duration_seconds_count{job="alveola",http_response_status_code="500"})' \
        | python3 -c 'import json,sys
try: r=json.load(sys.stdin)["data"]["result"]
except Exception: r=[]
print(int(float(r[0]["value"][1])) if r else 0)')"
    [[ "$n" -ge 5 ]] && break
    sleep 5
done
sleep 20

# --- Проверки -------------------------------------------------------------

python3 - <<'PY' || failures=$((failures + 1))
import base64, json, os, sys, time, urllib.parse, urllib.request

P = {k: os.environ["P_" + k] for k in ("GRAFANA", "LOKI", "TEMPO", "PROM", "AM", "EMIT")}
auth = "Basic " + base64.b64encode(("admin:" + os.environ["GRAFANA_PASSWORD"]).encode()).decode()
failures = 0


def get(port, path, params=None, headers=None):
    url = f"http://127.0.0.1:{port}{path}"
    if params:
        url += "?" + urllib.parse.urlencode(params)
    req = urllib.request.Request(url, headers=headers or {})
    with urllib.request.urlopen(req, timeout=30) as r:
        return json.load(r)


def check(ok, msg):
    global failures
    print(("ok    " if ok else "FAIL  ") + msg)
    if not ok:
        failures += 1
    return ok


def prom(q):
    return get(P["PROM"], "/api/v1/query", {"query": q})["data"]["result"]


# Цели опроса.
for job in ("alveola", "kube-state-metrics", "kubelet", "otel-collector", "prometheus"):
    r = prom(f'up{{job="{job}"}}')
    check(r and all(x["value"][1] == "1" for x in r), f"цель {job} опрашивается (up=1, целей: {len(r)})")
r = prom('http_server_request_duration_seconds_count{job="alveola"}')
check(r and all(x["metric"].get("rollouts_pod_template_hash") == "emitter1" for x in r),
      "ряды приложения несут rollouts_pod_template_hash пода (R2.5.7)")
check(r and all(x["metric"].get("namespace") == "gateway" and x["metric"].get("pod") for x in r),
      "ряды приложения несут namespace и pod")
r = prom('kubelet_volume_stats_available_bytes')
check(len(r) > 0, f"kubelet_volume_stats_* собираются (томов: {len(r)})")

# Правила.
groups = get(P["PROM"], "/api/v1/rules")["data"]["groups"]
rules = [x for g in groups for x in g["rules"]]
bad = [x["name"] for x in rules if x.get("health") == "err"]
check(len(groups) > 0 and not bad, f"правила загружены (групп {len(groups)}, правил {len(rules)}), ошибок вычисления нет {bad[:3]}")

# Exemplar → трасса → журнал.
now = time.time()
ex = get(P["PROM"], "/api/v1/query_exemplars", {
    "query": 'http_server_request_duration_seconds_bucket{job="alveola",http_response_status_code="500"}',
    "start": now - 600, "end": now})["data"]
ids = [e["labels"]["trace_id"] for s in ex for e in s["exemplars"] if "trace_id" in e["labels"]]
check(len(ids) > 0, f"exemplar ответов 500 несут trace_id (найдено {len(ids)})")
trace_found = log_found = 0
for tid in ids[-5:]:
    try:
        t = get(P["TEMPO"], f"/api/v2/traces/{tid}")
        trace_found += 1
    except Exception:
        continue
    q = '{service_name="alveola"} | trace_id="%s"' % tid
    res = get(P["LOKI"], "/loki/api/v1/query_range", {"query": q, "start": int((now - 900) * 1e9), "limit": 50})["data"]["result"]
    lines = [v[1] for s in res for v in s["values"]]
    if lines:
        log_found += 1
        sample_stream = res[0]["stream"]
check(trace_found > 0, f"трасса по trace_id exemplar есть в Tempo ({trace_found} из {len(ids[-5:])})")
check(log_found > 0, f"журнал по trace_id exemplar есть в Loki ({log_found})")
if log_found:
    check(sample_stream.get("namespace") == "gateway", f"журнал размечен namespace=gateway (метки: {sorted(sample_stream)})")

# Tail sampling: успешные трассы сохранены не все.
ok_total = prom('sum(increase(http_server_request_duration_seconds_count{job="alveola",http_route="/api/v1/status",http_response_status_code="200"}[10m]))')
ok_total = float(ok_total[0]["value"][1]) if ok_total else 0
tq = '{ resource.service.name = "alveola" && span.http.route = "/api/v1/status" && span.http.response.status_code = 200 }'
s = get(P["TEMPO"], "/api/search", {"q": tq, "start": int(now - 600), "end": int(now), "limit": 1000})
kept_ok = len(s.get("traces", []))
check(ok_total > 100 and kept_ok < 0.2 * ok_total,
      f"tail sampling: успешных трасс сохранено {kept_ok} из ~{ok_total:.0f}")
tq = '{ resource.service.name = "alveola" && span.http.response.status_code = 500 }'
s = get(P["TEMPO"], "/api/search", {"q": tq, "start": int(now - 600), "end": int(now), "limit": 1000})
err_total = prom('sum(increase(http_server_request_duration_seconds_count{job="alveola",http_response_status_code="500"}[10m]))')
err_total = float(err_total[0]["value"][1]) if err_total else 0
check(len(s.get("traces", [])) > 0 and len(s.get("traces", [])) >= 0.5 * err_total,
      f"tail sampling: трасс с ошибкой сохранено {len(s.get('traces', []))} из ~{err_total:.0f}")

# ПДн: медленное чтение устройства (сохранено политикой задержки).
tq = '{ resource.service.name = "alveola" && span.http.route = "/api/v1/devices/{id}" }'
s = get(P["TEMPO"], "/api/search", {"q": tq, "start": int(now - 900), "end": int(now), "limit": 5})
dev = s.get("traces", [])
check(len(dev) > 0, f"трасса чтения устройства (медленная, > 500 мс) сохранена ({len(dev)})")
if dev:
    body = json.dumps(get(P["TEMPO"], f"/api/v2/traces/{dev[0]['traceID']}"), ensure_ascii=False)
    check("ivan.petrov@example.ru" not in body and "user.email" not in body, "трасса: атрибут user.email вырезан")
    check("345-67-89" not in body and "****" in body, "трасса: телефон в значении атрибута замаскирован")
res = get(P["LOKI"], "/loki/api/v1/query_range", {"query": '{service_name="alveola"} |= "чтение устройства"',
                                                   "start": int((now - 900) * 1e9), "limit": 20})["data"]["result"]
lines = [v[1] for st in res for v in st["values"]]
meta = json.dumps([st["stream"] for st in res], ensure_ascii=False)
check(len(lines) > 0, f"журнал чтения устройства есть в Loki ({len(lines)})")
check(lines and all("ivan.petrov@example.ru" not in l and "****" in l for l in lines), "журнал: адрес почты в теле замаскирован")
check("79123456789" not in meta and '"phone"' not in meta, "журнал: атрибут phone вырезан")

# Grafana: источники данных через прокси, ссылки корреляции.
h = {"Authorization": auth}
for uid, path in (("prometheus", "/api/v1/query?query=up"), ("loki", "/loki/api/v1/labels"),
                  ("tempo", "/api/echo"), ("alertmanager", "/api/v2/status")):
    try:
        req = urllib.request.Request(f"http://127.0.0.1:{P['GRAFANA']}/api/datasources/proxy/uid/{uid}{path}", headers=h)
        with urllib.request.urlopen(req, timeout=30) as r:
            check(r.status == 200, f"Grafana → {uid}: прокси отвечает 200")
    except Exception as e:
        check(False, f"Grafana → {uid}: {e}")
ds = get(P["GRAFANA"], "/api/datasources/uid/prometheus", headers=h)["jsonData"]["exemplarTraceIdDestinations"]
check(ds[0].get("datasourceUid") == "tempo" and "${__value.raw}" in ds[1].get("url", ""),
      "Prometheus: exemplar → Tempo и → Loki (${__value.raw} сохранён)")
ds = get(P["GRAFANA"], "/api/datasources/uid/loki", headers=h)["jsonData"]["derivedFields"]
check(all(d.get("url") == "${__value.raw}" and d.get("datasourceUid") == "tempo" for d in ds), "Loki: derived fields → Tempo")
ds = get(P["GRAFANA"], "/api/datasources/uid/tempo", headers=h)["jsonData"]["tracesToLogsV2"]
check(ds.get("datasourceUid") == "loki" and "${__trace.traceId}" in ds.get("query", ""), "Tempo: трасса → журнал Loki по trace_id")
dash = get(P["GRAFANA"], "/api/search", {"type": "dash-db"}, headers=h)
check(len(dash) >= len([f for f in os.listdir(os.path.join(os.environ.get("ROOT", "."), "deploy/monitoring/grafana")) if f.endswith(".json")]),
      f"дашборды загружены ({[d['title'] for d in dash]})")

# Alertmanager: конфигурация загружена.
st = get(P["AM"], "/api/v2/status")
check("alveola-status" in st["config"]["original"], "Alertmanager: маршрут сводки состояния загружен")
check(all(r in st["config"]["original"] for r in ("oncall-call", "oncall-chat", "tickets", "reaction-hours")),
      "Alertmanager: получатели дежурных и часы реакции загружены (R2.6.2)")

sys.exit(1 if failures else 0)
PY

# --- US-802 (R2.6.2): доля ошибок выше порога 5 минут — оповещение -----------

log "US-802: доля ответов 5xx выше порога — AL-GW-AVAIL в Alertmanager (до 8 мин)"
python3 - <<'PY' || failures=$((failures + 1))
import datetime, json, os, sys, time, urllib.parse, urllib.request

P = {k: os.environ["P_" + k] for k in ("PROM", "AM", "EMIT")}
failures = 0
SEL = 'ALERTS{alertname="AL-GW-AVAIL",slo="api-availability"}'


def get(port, path, params=None):
    url = f"http://127.0.0.1:{port}{path}" + ("?" + urllib.parse.urlencode(params) if params else "")
    with urllib.request.urlopen(url, timeout=30) as r:
        return json.load(r)


def emit(ratio):
    req = urllib.request.Request(f"http://127.0.0.1:{P['EMIT']}/emit?error_ratio={ratio}", method="POST")
    urllib.request.urlopen(req, timeout=10).close()


def check(ok, msg):
    global failures
    print(("ok    " if ok else "FAIL  ") + msg)
    failures += 0 if ok else 1


def burn(window):
    r = get(P["PROM"], "/api/v1/query", {"query": f'alveola:slo_burn_rate:{window}{{slo="api-availability"}}'})["data"]["result"]
    return float(r[0]["value"][1]) if r else float("nan")


def state():
    r = get(P["PROM"], "/api/v1/query", {"query": SEL})["data"]["result"]
    return r[0]["metric"]["alertstate"] if r else "inactive"


# Given: доля ниже порога (0,2 % при цели 99,9 %) — тишина.
b5, b1h = burn("5m"), burn("1h")
check(state() == "inactive" and b5 < 14.4 and b1h < 14.4,
      f"доля 5xx ниже порога: AL-GW-AVAIL молчит (скорость за 5 мин {b5:.1f}, за 1 ч {b1h:.1f})")

# When: половина ответов — 500, удерживается.
emit(0.5)
t0 = time.time()
seen, fired = {}, None
while time.time() - t0 < 480:
    s = state()
    seen.setdefault(s, round(time.time() - t0))
    if s == "firing":
        fired = time.time() - t0
        break
    time.sleep(10)
check(fired is not None and fired <= 300,
      f"Then: AL-GW-AVAIL сработало через {fired and round(fired)} с после подъёма доли ошибок (≤ 300 с; переходы {seen})")

# Alertmanager принял оповещение.
am = []
for _ in range(12):
    am = get(P["AM"], "/api/v2/alerts", {"filter": 'alertname="AL-GW-AVAIL"', "active": "true"})
    if am:
        break
    time.sleep(5)
check(any(a["labels"].get("slo") == "api-availability" and a["labels"].get("severity") == "critical" for a in am),
      f"оповещение в Alertmanager (метки: {am and am[0]['labels']})")

# Уведомления получателей: сводка состояния и мессенджер — всегда, вызов —
# только в часы реакции (08:00–23:00 МСК).
msk = datetime.datetime.now(datetime.timezone(datetime.timedelta(hours=3)))
in_hours = 8 <= msk.hour < 23
want = {"alveola-status", "oncall-chat"} | ({"oncall-call"} if in_hours else set())
got = set()
for _ in range(18):
    for n in get(P["EMIT"], "/alertmanager/received"):
        if any(a["labels"].get("alertname") == "AL-GW-AVAIL" and a["labels"].get("slo") == "api-availability"
               for a in n.get("alerts", [])):
            got.add(n.get("receiver"))
    if want <= got:
        break
    time.sleep(5)
check(want <= got, f"уведомления AL-GW-AVAIL получили {sorted(got)} (ожидались {sorted(want)})")
check(in_hours or "oncall-call" not in got,
      f"вызов вне часов реакции не отправлен (сейчас {msk:%H:%M} МСК)")

emit(0.002)
sys.exit(1 if failures else 0)
PY

# Сетевая политика Collector: из пространства имён вне перечня — отказ.
log "сетевая политика: Collector из default недоступен"
if kubectl run obs-netcheck -n default --rm -i --restart=Never --image="$RUSTFS_IMAGE" \
    --image-pull-policy=Never --command -- curl -sS -m 5 -o /dev/null \
    http://otel-collector.observability.svc:4318/ >/dev/null 2>&1; then
    fail "Collector доступен из пространства имён default"
else
    pass "Collector недоступен из default (политика allow-otel-collector)"
fi

if [[ "$failures" -gt 0 ]]; then
    log "проверок не пройдено: $failures"
    exit 1
fi
log "стек наблюдаемости: все проверки пройдены"
