#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Проверка дашбордов Grafana deploy/monitoring/grafana/*.json (R1.7.1).

Дашборд — код: панель, построенная на ряде, которого приложение не
отдаёт, выглядит в Grafana как «нет данных» и не отличается от простоя
модуля. Поэтому каждый запрос панели сверяется с тем, что действительно
экспортируется:

1.  Устройство дашборда: uid и title; переменная источника данных
    datasource (тип prometheus), на которую ссылаются все панели и
    запросы; уникальные id панелей; сетка в 24 колонки; у панели — хотя
    бы один запрос, refId уникальны; аннотация «Выпуски» по записи
    alveola:release_started:5m (11-cicd-and-environments.md, раздел 6).
2.  Синтаксис PromQL каждого запроса — promtool check rules по временному
    файлу правил с этими выражениями.
3.  Каждое имя ряда в запросе существует:
      - инструмент OpenTelemetry в коде Go (internal/, cmd/): имя — первый
        аргумент Int64Counter, Float64Histogram и т. п. (литерал или
        константа пакета), имя ряда — по правилам экспортёра Prometheus:
        единица «s» даёт суффикс _seconds, счётчик — _total (если имя ими
        ещё не оканчивается), гистограмма — ряды _bucket, _sum, _count.
        Правила закреплены тестом TestMetricsHandler_PrometheusNames
        (internal/platform/otel);
      - ряды otelhttp (http_server_request_duration_seconds и др.) с
        метками, закреплёнными тестом TestTrace_MetricLabels
        (internal/platform/httpx);
      - target_info — атрибуты ресурса (internal/platform/otel);
      - запись (record) правил deploy/monitoring/prometheus/*.rules.yaml;
      - ряды внешних источников по префиксу (EXTERNAL).
4.  Метки в селекторах {…} рядов из кода и otelhttp — из тех, что ряд
    действительно несёт: ключи attribute.* того же файла Go, где
    объявлен инструмент, и метки цели опроса (job, instance).
5.  То же (пункты 3 и 4) — для выражений правил
    deploy/monitoring/prometheus/*.rules.yaml (записи и оповещения,
    R1.7.3): правило на несуществующем ряде молчит всегда, и отказ, о
    котором оно должно сообщить, проходит незамеченным.

Использование: python3 scripts/check-dashboards.py (из корня; PROMTOOL —
путь к promtool, по умолчанию из PATH). Входит в make lint (lint-dashboards).
"""
import glob
import json
import os
import re
import subprocess
import sys
import tempfile

try:
    import yaml
except ImportError:  # pragma: no cover
    print("требуется PyYAML: pip install pyyaml", file=sys.stderr)
    sys.exit(2)

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DASHBOARDS = os.path.join(ROOT, "deploy/monitoring/grafana/*.json")
RULES = os.path.join(ROOT, "deploy/monitoring/prometheus/*.rules.yaml")
GO_DIRS = ("internal", "cmd")
DATASOURCE = "${datasource}"
RELEASES = "alveola:release_started:5m"

# Метки цели опроса, которые Prometheus добавляет к каждому ряду: job и
# instance — всегда; namespace, pod и rollouts_pod_template_hash (хэш
# шаблона пода Argo Rollouts, R2.5.7) — переразметкой задания alveola
# (deploy/observability/values/prometheus.yaml, R2.6.1).
TARGET_LABELS = {"job", "instance", "namespace", "pod", "rollouts_pod_template_hash"}
# Метки области инструментирования экспортёра OpenTelemetry.
SCOPE_LABELS = {"otel_scope_name", "otel_scope_version", "otel_scope_schema_url"}

# Ряды otelhttp (go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp,
# httpx.Trace) и их метки — закреплены TestTrace_MetricLabels.
OTELHTTP_LABELS = {"http_request_method", "http_response_status_code", "http_route",
                   "network_protocol_name", "network_protocol_version", "server_address", "server_port", "url_scheme"}
OTELHTTP_HISTOGRAMS = ("http_server_request_duration_seconds", "http_server_request_body_size_bytes",
                       "http_server_response_body_size_bytes")

# target_info — атрибуты ресурса (otel.New: service.*, deployment.environment.name
# и атрибуты SDK по умолчанию).
TARGET_INFO_LABELS = {"service_name", "service_version", "service_instance_id", "deployment_environment_name",
                      "telemetry_sdk_language", "telemetry_sdk_name", "telemetry_sdk_version"}

# Ряды внешних источников (задания опроса — deploy/monitoring/README.md):
# метки не проверяются — их задаёт чужой код.
EXTERNAL = (
    "emqx_", "kube_", "kubelet_", "barman_cloud_", "cnpg_", "keycloak_", "go_", "process_", "up",
    # Экспортёр Kafka и метрики воркеров Connect (R2.2.5).
    "kafka_topic_", "kafka_consumergroup_", "kafka_connect_",
    # Брокер очереди уведомлений (R2.4.1, задание rabbitmq).
    "rabbitmq_",
)

# Агрегации пишутся и как «sum by (…) (…)» — без скобки сразу за именем.
AGGREGATIONS = {"sum", "min", "max", "avg", "group", "stddev", "stdvar", "count", "count_values", "bottomk",
                "topk", "quantile", "limitk", "limit_ratio"}
KEYWORDS = {"by", "without", "on", "ignoring", "group_left", "group_right", "bool", "and", "or", "unless",
            "offset", "atan2", "inf", "nan"} | AGGREGATIONS
GROUPING = {"by", "without", "on", "ignoring", "group_left", "group_right"}

INSTRUMENT_RE = re.compile(r"\.(Int64|Float64)(Observable)?(Counter|UpDownCounter|Histogram|Gauge)\(")
ATTR_RE = re.compile(r'attribute\.(?:String|Int|Int64|Bool|Float64)\("([^"]+)"')
UNIT_RE = re.compile(r'metric\.WithUnit\("([^"]*)"\)')
TOKEN_RE = re.compile(r'"(?:\\.|[^"\\])*"|`[^`]*`|\'(?:\\.|[^\'\\])*\'|[A-Za-z_:][A-Za-z0-9_:]*|\d[\w.]*|=~|!~|!=|==|.',
                      re.S)


def call_args(src, start):
    """Текст аргументов вызова с открывающей скобкой в позиции start-1."""
    depth, i = 1, start
    while i < len(src) and depth:
        c = src[i]
        if c in ('"', "`"):  # строка Go: скобки внутри не считаются
            i += 1
            while i < len(src) and src[i] != c:
                i += 2 if c == '"' and src[i] == "\\" else 1
        elif c == "(":
            depth += 1
        elif c == ")":
            depth -= 1
        i += 1
    return src[start:i - 1]


def prom_name(name, unit, kind):
    """Имя ряда по правилам экспортёра Prometheus OpenTelemetry."""
    if unit not in ("", "s"):
        raise SystemExit(f"единица {unit!r} инструмента {name}: правило перевода в имя ряда не описано в {__file__}")
    if unit == "s" and not name.endswith("_seconds"):
        name += "_seconds"
    if kind == "counter" and not name.endswith("_total"):
        name += "_total"
    return name


def go_catalog():
    """{имя ряда: (вид, {метки}, файл)} по инструментам OpenTelemetry в коде."""
    catalog = {}
    for top in GO_DIRS:
        for path in glob.glob(os.path.join(ROOT, top, "**", "*.go"), recursive=True):
            if path.endswith("_test.go") or "/mocks/" in path:
                continue
            src = open(path, encoding="utf-8").read()
            found = list(INSTRUMENT_RE.finditer(src))
            if not found:
                continue
            labels = {k.replace(".", "_") for k in ATTR_RE.findall(src)}
            for m in found:
                args = call_args(src, m.end())
                first = args.split(",")[0].strip()
                if first.startswith('"'):
                    name = first.strip('"')
                else:
                    name = resolve_const(os.path.dirname(path), first)
                unit = (UNIT_RE.search(args) or [None, ""])[1]
                kind = {"Histogram": "histogram", "Counter": "counter"}.get(m.group(3), "gauge")
                rel = os.path.relpath(path, ROOT)
                catalog[prom_name(name, unit, kind)] = (kind, labels, rel)
    return catalog


def resolve_const(pkg_dir, ident):
    pat = re.compile(r"^\s*(?:const\s+)?" + re.escape(ident) + r"\s*(?:string\s*)?=\s*\"([^\"]+)\"", re.M)
    for path in glob.glob(os.path.join(pkg_dir, "*.go")):
        m = pat.search(open(path, encoding="utf-8").read())
        if m:
            return m.group(1)
    raise SystemExit(f"{pkg_dir}: не найдено значение константы {ident} — имя инструмента")


def rules_catalog():
    """{запись: {метки}} — статические метки правила, группировка by (…) и
    метки сопоставления on (…) бинарной операции: результат сохраняет их
    (R2.6.2, скорость расходования — доля / on (slo) (1 − цель))."""
    records = {}
    for path in sorted(glob.glob(RULES)):
        doc = yaml.safe_load(open(path, encoding="utf-8")) or {}
        for group in doc.get("groups", []):
            for rule in group.get("rules", []):
                if "record" not in rule:
                    continue
                labels = set((rule.get("labels") or {}).keys())
                for grp in re.findall(r"\b(?:by|on)\s*\(([^)]*)\)", rule["expr"]):
                    labels |= {x.strip() for x in grp.split(",") if x.strip() and x.strip() != "le"}
                records.setdefault(rule["record"], set()).update(labels)
    return records


def rule_exprs():
    """[(где, выражение)] всех правил файлов правил."""
    out = []
    for path in sorted(glob.glob(RULES)):
        rel = os.path.relpath(path, ROOT)
        doc = yaml.safe_load(open(path, encoding="utf-8")) or {}
        for group in doc.get("groups", []):
            for rule in group.get("rules", []):
                name = rule.get("record") or rule.get("alert")
                out.append((f"{rel}: {name}", rule["expr"]))
    return out


def selectors(expr):
    """[(имя ряда, {ключи меток селектора})] выражения PromQL."""
    toks = [t for t in TOKEN_RE.findall(expr) if not t.isspace()]
    out, i, n = [], 0, len(toks)
    while i < n:
        t = toks[i]
        if t == "[":  # диапазон или подзапрос
            while i < n and toks[i] != "]":
                i += 1
        elif t.lower() in GROUPING and i + 1 < n and toks[i + 1] == "(":
            while i < n and toks[i] != ")":
                i += 1
        elif re.fullmatch(r"[A-Za-z_:][A-Za-z0-9_:]*", t) and t.lower() not in KEYWORDS:
            nxt = toks[i + 1] if i + 1 < n else ""
            if nxt != "(":
                keys = set()
                if nxt == "{":
                    i += 2
                    while i < n and toks[i] != "}":
                        if re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", toks[i]) and i + 1 < n and toks[i + 1] in ("=", "!=", "=~", "!~"):
                            keys.add(toks[i])
                        i += 1
                out.append((t, keys))
        elif t == "{":  # селектор без имени ряда
            while i < n and toks[i] != "}":
                i += 1
        i += 1
    return out


def promtool_check(exprs, problems):
    rules = [{"record": f"dashboard:check_{i}", "expr": e} for i, (_, e) in enumerate(exprs)]
    with tempfile.NamedTemporaryFile("w", suffix=".rules.yaml", delete=False, encoding="utf-8") as f:
        yaml.safe_dump({"groups": [{"name": "dashboards", "rules": rules}]}, f, allow_unicode=True)
        tmp = f.name
    try:
        p = subprocess.run([os.environ.get("PROMTOOL", "promtool"), "check", "rules", tmp],
                           capture_output=True, text=True)
    finally:
        os.unlink(tmp)
    if p.returncode != 0:
        for line in (p.stdout + p.stderr).splitlines():
            m = re.search(r"dashboard:check_(\d+)", line)
            where = exprs[int(m.group(1))][0] if m else ""
            if line.strip() not in ("", "FAILED:") and "SUCCESS" not in line and not line.startswith("Checking"):
                problems.append(f"promtool: {where} {line.strip()}")


def check_dashboard(path, problems, exprs):
    rel = os.path.relpath(path, ROOT)
    d = json.load(open(path, encoding="utf-8"))
    for key in ("uid", "title"):
        if not d.get(key):
            problems.append(f"{rel}: нет {key}")
    variables = {v.get("name"): v for v in d.get("templating", {}).get("list", [])}
    ds = variables.get("datasource")
    if not ds or ds.get("type") != "datasource" or ds.get("query") != "prometheus":
        problems.append(f"{rel}: нет переменной datasource типа datasource с query prometheus")

    ann = [a for a in d.get("annotations", {}).get("list", []) if not a.get("builtIn")]
    if not any(a.get("expr", "").strip() == RELEASES for a in ann):
        problems.append(f"{rel}: нет аннотации выпусков по {RELEASES}")
    for a in ann:
        if a.get("datasource", {}).get("uid") != DATASOURCE:
            problems.append(f"{rel}: аннотация «{a.get('name')}» не через {DATASOURCE}")
        if a.get("expr"):
            exprs.append((f"{rel}: аннотация «{a.get('name')}»", a["expr"]))

    ids = set()
    for p in d.get("panels", []):
        where = f"{rel}: панель {p.get('id')} «{p.get('title')}»"
        if p.get("id") in ids:
            problems.append(f"{where}: id повторяется")
        ids.add(p.get("id"))
        g = p.get("gridPos", {})
        if not g or g.get("x", 0) + g.get("w", 0) > 24 or g.get("w", 0) <= 0 or g.get("h", 0) <= 0:
            problems.append(f"{where}: gridPos вне сетки в 24 колонки")
        if p.get("type") == "row":
            continue
        if p.get("datasource", {}).get("uid") != DATASOURCE:
            problems.append(f"{where}: источник данных не {DATASOURCE}")
        targets = p.get("targets") or []
        if not targets:
            problems.append(f"{where}: нет запросов")
        refs = [t.get("refId") for t in targets]
        if len(set(refs)) != len(refs):
            problems.append(f"{where}: refId повторяются")
        for t in targets:
            if t.get("datasource", {}).get("uid", DATASOURCE) != DATASOURCE:
                problems.append(f"{where}: запрос {t.get('refId')} не через {DATASOURCE}")
            if not t.get("expr", "").strip():
                problems.append(f"{where}: пустой запрос {t.get('refId')}")
                continue
            exprs.append((f"{where}, запрос {t.get('refId')}", t["expr"]))


def check_series(exprs, go, records, problems):
    for where, expr in exprs:
        for name, keys in selectors(expr):
            known = None
            if name in records:
                known = records[name] | TARGET_LABELS
            elif name == "target_info":
                known = TARGET_INFO_LABELS | TARGET_LABELS
            elif any(name == h + s for h in OTELHTTP_HISTOGRAMS for s in ("_bucket", "_sum", "_count")):
                known = OTELHTTP_LABELS | SCOPE_LABELS | TARGET_LABELS | ({"le"} if name.endswith("_bucket") else set())
            elif name.startswith(EXTERNAL):
                continue
            else:
                base = re.sub(r"_(bucket|sum|count)$", "", name)
                if name in go and go[name][0] != "histogram":
                    kind, labels, _ = go[name]
                    known = labels | SCOPE_LABELS | TARGET_LABELS
                elif base in go and go[base][0] == "histogram" and base != name:
                    kind, labels, _ = go[base]
                    known = labels | SCOPE_LABELS | TARGET_LABELS | ({"le"} if name.endswith("_bucket") else set())
            if known is None:
                problems.append(f"{where}: ряда {name} нет ни в коде, ни в записях правил")
                continue
            extra = keys - known
            if extra:
                problems.append(f"{where}: у ряда {name} нет меток {sorted(extra)} (есть: {sorted(known)})")


def main():
    problems, exprs = [], []
    files = sorted(glob.glob(DASHBOARDS))
    if not files:
        problems.append("нет дашбордов deploy/monitoring/grafana/*.json")
    for path in files:
        check_dashboard(path, problems, exprs)
    go = go_catalog()
    records = rules_catalog()
    check_series(exprs, go, records, problems)
    check_series(rule_exprs(), go, records, problems)
    if exprs:
        promtool_check(exprs, problems)
    for p in problems:
        print("ОШИБКА:", p)
    print(f"дашбордов: {len(files)}, запросов: {len(exprs)}, инструментов в коде: {len(go)}, замечаний: {len(problems)}")
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
