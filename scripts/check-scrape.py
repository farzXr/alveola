#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Сверка «метрика правила → задание опроса → разрешение в сетевой политике».

Оповещение по метрике без цели опроса молчит, а не падает: сравнение над пустым
набором пусто. Дефект этого класса случился дважды (rabbitmq, kafka): правило
есть, задания или разрешения в политике нет, и всё зелёное. Проверка статическая,
кластер не нужен:

1.  Каждая метрика выражений deploy/monitoring/prometheus/*.rules.yaml имеет
    источник (SOURCES), а запись вида alveola:* объявлена правилом record.
2.  Задание источника есть в extraScrapeConfigs значений Prometheus и описано в
    TARGETS; задания и записи TARGETS сходятся в обе стороны.
3.  Цель задания находится обнаружением подов, а не адресом Service: счётчики у
    узлов свои, опрос через Service попадал бы на случайный узел.
4.  Условие keep задания отбирает поды, описанные в TARGETS: опечатка в метке
    иначе оставляет ноль целей.
5.  Политики разрешают соединение: исходящее allow-prometheus и входящее
    политики цели. Если обе стороны в сетке, соединение идёт на HBONE 15008, а не
    на порт приложения, и проверяется он.
6.  Где под описан в манифестах (не создан оператором), порт из TARGETS совпадает
    с портом контейнера.

Статикой НЕ ловится: метрика, которую экспортёр на деле не отдаёт (проверяет
только опрос на стенде); ошибка в TARGETS, повторённая в значениях (поды Strimzi,
CNPG и RabbitMQ создаёт оператор, их меток в манифестах нет); обрыв не по сетевой
политике. Сверить можно только то, что записано: цель, задание и политика
согласованы между собой, но не с живым кластером.

Использование: python3 scripts/check-scrape.py [пространство=манифест ...]
  манифесты — отрисованные чарты; Makefile отрисовывает их как в lint-helm.
"""
import glob
import os
import re
import sys

import yaml

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
RULES = "deploy/monitoring/prometheus/*.rules.yaml"
VALUES = "deploy/observability/values/prometheus.yaml"
NAMESPACES = "deploy/staging/namespaces.yaml"
POLICY_FILES = ("deploy/staging/*.yaml", "deploy/observability/networkpolicy.yaml")

HBONE = 15008
NONE_LABEL = "istio.io/dataplane-mode"
SOURCE = {"namespace": "observability", "labels": {"app.kubernetes.io/name": "prometheus"}}

# Метрики, которые никто не опрашивает: их порождает сам Prometheus.
BUILTIN = {"up", "ALERTS", "ALERTS_FOR_STATE", "scrape_samples_scraped"}

# Откуда берётся метрика: префикс → задание, первое совпадение. Метрика без
# совпадения — ошибка: новому источнику нужна строка здесь и запись в TARGETS.
SOURCES = (
    ("alveola_", "alveola"),
    ("http_server_", "alveola"),
    ("process_", "alveola"),
    ("target_info", "alveola"),
    ("emqx_rule_", "emqx"),
    ("emqx_", "emqx-stats"),
    ("kafka_connect_", "kafka-connect"),
    ("kafka_consumergroup_", "kafka-exporter"),
    ("kafka_topic_", "kafka-exporter"),
    ("rabbitmq_", "rabbitmq"),
    ("cnpg_", "cnpg"),
    ("barman_cloud_", "cnpg"),
    ("keycloak_", "keycloak"),
    ("kube_", "kube-state-metrics"),
    ("kubelet_", "kubelet"),
    ("otelcol_", "otel-collector"),
)

# Цели заданий: как поды выглядят в кластере. external — адрес вне подов, только
# исходящее по порту.
TARGETS = {
    # Точка входа api.<домен>: монолит (prod) и сервис gateway (R2.5.6).
    "alveola": [
        {
            "namespace": "gateway", "port": 9090, "port_name": "ops",
            "labels": {"app.kubernetes.io/name": "alveola", "app.kubernetes.io/instance": "alveola"},
            "annotations": {"prometheus.io/scrape": "true"},
        },
        {
            "namespace": "gateway", "port": 9090, "port_name": "ops",
            "labels": {"app.kubernetes.io/name": "gateway", "app.kubernetes.io/instance": "gateway"},
            "annotations": {"prometheus.io/scrape": "true"},
        },
    ],
    # Выделенные сервисы (R2.5.2–R2.5.6): одно задание, цель на сервис и на
    # публикатор отношений сервиса.
    "alveola-services": [
        {
            "namespace": "notifications", "port": 9090, "port_name": "ops",
            "labels": {"app.kubernetes.io/name": "notification", "app.kubernetes.io/instance": "notification"},
            "annotations": {"prometheus.io/scrape": "true"},
        },
        {
            "namespace": "telemetry", "port": 9090, "port_name": "ops",
            "labels": {"app.kubernetes.io/name": "telemetry-ingestion",
                       "app.kubernetes.io/instance": "telemetry-ingestion"},
            "annotations": {"prometheus.io/scrape": "true"},
        },
        {
            "namespace": "telemetry", "port": 9090, "port_name": "ops",
            "labels": {"app.kubernetes.io/name": "telemetry-aggregation",
                       "app.kubernetes.io/instance": "telemetry-aggregation"},
            "annotations": {"prometheus.io/scrape": "true"},
        },
        {
            "namespace": "monitoring-rules", "port": 9090, "port_name": "ops",
            "labels": {"app.kubernetes.io/name": "monitoring", "app.kubernetes.io/instance": "monitoring"},
            "annotations": {"prometheus.io/scrape": "true"},
        },
        {
            "namespace": "devices", "port": 9090, "port_name": "ops",
            "labels": {"app.kubernetes.io/name": "device-runtime", "app.kubernetes.io/instance": "device-runtime"},
            "annotations": {"prometheus.io/scrape": "true"},
        },
        {
            "namespace": "devices", "port": 9090, "port_name": "ops",
            "labels": {"app.kubernetes.io/name": "devices", "app.kubernetes.io/instance": "devices"},
            "annotations": {"prometheus.io/scrape": "true"},
        },
        {
            "namespace": "devices", "port": 9090, "port_name": "ops",
            "labels": {"app.kubernetes.io/name": "devices-outbox-publisher", "app.kubernetes.io/instance": "devices"},
            "annotations": {"prometheus.io/scrape": "true"},
        },
        {
            "namespace": "tenant", "port": 9090, "port_name": "ops",
            "labels": {"app.kubernetes.io/name": "tenant", "app.kubernetes.io/instance": "tenant"},
            "annotations": {"prometheus.io/scrape": "true"},
        },
        {
            "namespace": "tenant", "port": 9090, "port_name": "ops",
            "labels": {"app.kubernetes.io/name": "tenant-outbox-publisher", "app.kubernetes.io/instance": "tenant"},
            "annotations": {"prometheus.io/scrape": "true"},
        },
        {
            "namespace": "identity", "port": 9090, "port_name": "ops",
            "labels": {"app.kubernetes.io/name": "identity", "app.kubernetes.io/instance": "identity"},
            "annotations": {"prometheus.io/scrape": "true"},
        },
        {
            "namespace": "platform-admin", "port": 9090, "port_name": "ops",
            "labels": {"app.kubernetes.io/name": "admin", "app.kubernetes.io/instance": "admin"},
            "annotations": {"prometheus.io/scrape": "true"},
        },
        {
            "namespace": "scheduler", "port": 9090, "port_name": "ops",
            "labels": {"app.kubernetes.io/name": "scheduler", "app.kubernetes.io/instance": "scheduler"},
            "annotations": {"prometheus.io/scrape": "true"},
        },
    ],
    "emqx": {
        "namespace": "devices", "port": 18083, "port_name": "dashboard",
        "labels": {"app.kubernetes.io/name": "emqx", NONE_LABEL: "none"},
    },
    "emqx-stats": {
        "namespace": "devices", "port": 18083, "port_name": "dashboard",
        "labels": {"app.kubernetes.io/name": "emqx", NONE_LABEL: "none"},
    },
    "cnpg": {
        "namespace": "data", "port": 9187, "port_name": "metrics",
        "labels": {"cnpg.io/cluster": "alveola-pg"},
    },
    "keycloak": {
        "namespace": "identity", "port": 9000, "port_name": "management",
        "labels": {"app.kubernetes.io/name": "keycloak"},
    },
    "kube-state-metrics": {
        "namespace": "observability", "port": 8080, "port_name": "http",
        "labels": {"app.kubernetes.io/name": "kube-state-metrics"},
    },
    "otel-collector": {
        "namespace": "observability", "port": 8888, "port_name": "metrics",
        "labels": {"app.kubernetes.io/name": "opentelemetry-collector"},
    },
    "rabbitmq": {
        "namespace": "notifications", "port": 15692, "port_name": "prometheus",
        "labels": {"app.kubernetes.io/name": "alveola-rabbitmq", NONE_LABEL: "none"},
    },
    "kafka-exporter": {
        "namespace": "telemetry", "port": 9404, "port_name": "tcp-prometheus",
        "labels": {"strimzi.io/cluster": "alveola", "strimzi.io/name": "alveola-kafka-exporter",
                   NONE_LABEL: "none"},
    },
    "kafka-connect": {
        "namespace": "telemetry", "port": 9404, "port_name": "tcp-prometheus",
        "labels": {"strimzi.io/cluster": "mqtt-bridge", "strimzi.io/kind": "KafkaConnect",
                   NONE_LABEL: "none"},
    },
    "kubelet": {"external": True, "port": 10250},
}

KEYWORDS = {
    "by", "without", "on", "ignoring", "group_left", "group_right", "offset", "bool",
    "and", "or", "unless", "inf", "nan",
}


def load_yaml_docs(path):
    with open(path, encoding="utf-8") as f:
        return [d for d in yaml.safe_load_all(f) if isinstance(d, dict)]


def metrics_of(expr):
    """Имена рядов выражения PromQL: без строк, селекторов, окон и функций."""
    s = re.sub(r'"(?:[^"\\]|\\.)*"', '""', expr)
    s = re.sub(r"\{[^{}]*\}", " ", s)
    s = re.sub(r"\[[^\]]*\]", " ", s)
    s = re.sub(r"\b(?:by|without|on|ignoring|group_left|group_right)\s*\([^)]*\)", " ", s)
    s = re.sub(r"\boffset\s+\S+", " ", s)
    names = set()
    for m in re.finditer(r"[A-Za-z_:][A-Za-z0-9_:]*(\s*\()?", s):
        if m.group(1) or m.group(0).strip().lower() in KEYWORDS:
            continue
        names.add(m.group(0).strip())
    return names


def read_rules(root):
    """→ ({метрика: {правило}}, {имена record})."""
    used, records = {}, set()
    for path in sorted(glob.glob(os.path.join(root, RULES))):
        for doc in load_yaml_docs(path):
            for group in doc.get("groups", []):
                for rule in group.get("rules", []):
                    name = rule.get("alert") or rule.get("record")
                    if "record" in rule:
                        records.add(rule["record"])
                    for metric in metrics_of(str(rule["expr"])):
                        used.setdefault(metric, set()).add(name)
    return used, records


def source_of(metric):
    if metric in BUILTIN or metric.startswith("prometheus_"):
        return ""
    for prefix, job in SOURCES:
        if metric.startswith(prefix):
            return job
    return None


def meta_labels(target, role):
    """Мета-метки обнаружения цели."""
    kind = "service" if role == "service" else "pod"
    meta = {}
    for key, value in target.get("labels", {}).items():
        meta["__meta_kubernetes_%s_label_%s" % (kind, re.sub(r"[^a-zA-Z0-9_]", "_", key))] = value
    for key, value in target.get("annotations", {}).items():
        meta["__meta_kubernetes_%s_annotation_%s" % (kind, re.sub(r"[^a-zA-Z0-9_]", "_", key))] = value
    port_meta = "__meta_kubernetes_service_port_name" if role == "service" else "__meta_kubernetes_pod_container_port_name"
    meta[port_meta] = target.get("port_name", "")
    return meta


def check_job(job, cfg, target):
    errors = []
    if "static_configs" in cfg:
        return ["задание %s: цель задана адресом, а не обнаружением подов (опрос через Service попадает на случайный узел)" % job]
    sd = (cfg.get("kubernetes_sd_configs") or [{}])[0]
    role = sd.get("role")
    if target.get("external"):
        return errors
    names = (sd.get("namespaces") or {}).get("names") or []
    if target["namespace"] not in names:
        errors.append("задание %s: пространство имён цели %s не в обнаружении (%s)" % (job, target["namespace"], names))
    meta = meta_labels(target, role)
    keeps = [r for r in cfg.get("relabel_configs") or [] if r.get("action") == "keep"]
    if not keeps:
        errors.append("задание %s: нет условия keep, опрашивались бы все поды пространства имён" % job)
    for rule in keeps:
        joined = rule.get("separator", ";").join(meta.get(s, "") for s in rule.get("source_labels", []))
        if not re.fullmatch(rule.get("regex", "(.*)"), joined):
            errors.append("задание %s: keep %r не отбирает цель (значения %r)" % (job, rule.get("regex"), joined))
    return errors


def selector_matches(selector, labels):
    if selector is None:
        return True
    for key, value in (selector.get("matchLabels") or {}).items():
        if labels.get(key) != value:
            return False
    for expr in selector.get("matchExpressions") or []:
        present = expr["key"] in labels
        op = expr["operator"]
        if op == "Exists" and not present:
            return False
        if op == "DoesNotExist" and present:
            return False
        if op == "In" and labels.get(expr["key"]) not in expr.get("values", []):
            return False
        if op == "NotIn" and labels.get(expr["key"]) in expr.get("values", []):
            return False
    return True


def peer_matches(peer, own_ns, other, ns_labels):
    if "ipBlock" in peer:
        return False
    if "namespaceSelector" in peer:
        if not selector_matches(peer["namespaceSelector"], ns_labels(other["namespace"])):
            return False
    elif other["namespace"] != own_ns:
        return False
    return selector_matches(peer.get("podSelector"), other["labels"])


def port_allowed(ports, number, name):
    if not ports:
        return True
    for p in ports:
        value = p.get("port")
        if value is None or value == number or (name and value == name):
            return True
        if isinstance(value, int) and p.get("endPort") and value <= number <= p["endPort"]:
            return True
    return False


def allowed(policies, direction, pod, peer_pod, number, name, ns_labels):
    """Есть ли политика в пространстве pod, разрешающая соединение с peer_pod."""
    key, side = ("egress", "to") if direction == "Egress" else ("ingress", "from")
    for policy in policies:
        if policy["namespace"] != pod["namespace"]:
            continue
        spec = policy["spec"]
        if direction not in spec.get("policyTypes", ["Ingress"]):
            continue
        if not selector_matches(spec.get("podSelector") or {}, pod["labels"]):
            continue
        for rule in spec.get(key) or []:
            peers = rule.get(side)
            if not port_allowed(rule.get("ports"), number, name):
                continue
            if not peers or any(peer_matches(p, pod["namespace"], peer_pod, ns_labels) for p in peers):
                return True
    return False


def read_policies(root, rendered):
    out = []

    def add(doc, default_ns):
        if doc.get("kind") == "NetworkPolicy":
            out.append({"namespace": doc["metadata"].get("namespace", default_ns),
                        "name": doc["metadata"]["name"], "spec": doc["spec"]})

    for pattern in POLICY_FILES:
        for path in sorted(glob.glob(os.path.join(root, pattern))):
            try:
                docs = load_yaml_docs(path)
            except yaml.YAMLError:
                continue
            for doc in docs:
                add(doc, "")
    for namespace, path in rendered:
        for doc in load_yaml_docs(path):
            add(doc, namespace)
    return out


def pod_templates(root, rendered):
    """(метки, порты контейнеров) шаблонов подов из манифестов."""
    out = []
    paths = sorted(glob.glob(os.path.join(root, "deploy/staging/*.yaml"))) + [p for _, p in rendered]
    for path in paths:
        try:
            docs = load_yaml_docs(path)
        except yaml.YAMLError:
            continue
        for doc in docs:
            template = (doc.get("spec") or {}).get("template") if isinstance(doc.get("spec"), dict) else None
            if not isinstance(template, dict) or "containers" not in (template.get("spec") or {}):
                continue
            ports = {}
            for container in template["spec"]["containers"]:
                for port in container.get("ports") or []:
                    if port.get("name"):
                        ports[port["name"]] = port.get("containerPort")
            out.append(((template.get("metadata") or {}).get("labels") or {}, ports))
    return out


def in_mesh(pod, ns_labels):
    if pod["labels"].get(NONE_LABEL) == "none":
        return False
    return ns_labels(pod["namespace"]).get(NONE_LABEL) == "ambient"


def check(root, rendered):
    errors = []
    used, records = read_rules(root)
    values = load_yaml_docs(os.path.join(root, VALUES))[0]
    jobs = {c["job_name"]: c for c in yaml.safe_load(values["extraScrapeConfigs"])}
    namespaces = {d["metadata"]["name"]: d["metadata"].get("labels") or {}
                  for d in load_yaml_docs(os.path.join(root, NAMESPACES)) if d.get("kind") == "Namespace"}

    def ns_labels(name):
        return {**namespaces.get(name, {}), "kubernetes.io/metadata.name": name}

    policies = read_policies(root, rendered)
    templates = pod_templates(root, rendered)

    needed = {}
    for metric, rules in sorted(used.items()):
        if ":" in metric:
            if metric not in records:
                errors.append("запись %s (%s) не объявлена правилом record" % (metric, ", ".join(sorted(rules))))
            continue
        job = source_of(metric)
        if job is None:
            errors.append("метрика %s (%s): неизвестный источник, добавьте строку в SOURCES" % (metric, ", ".join(sorted(rules))))
        elif job:
            needed.setdefault(job, set()).add(metric)

    for job in sorted(set(jobs) - set(TARGETS)):
        errors.append("задание %s не описано в TARGETS" % job)
    for job in sorted(set(TARGETS) - set(jobs)):
        errors.append("запись TARGETS %s: задания в %s нет" % (job, VALUES))
    for job, metrics in sorted(needed.items()):
        if job not in jobs:
            errors.append("метрики %s: задания опроса %s нет" % (", ".join(sorted(metrics)), job))

    source = SOURCE
    for job, cfg in sorted(jobs.items()):
        targets = TARGETS.get(job)
        if targets is None:
            continue
        for target in targets if isinstance(targets, list) else [targets]:
            errors.extend(check_target(job, cfg, target, source, policies, templates, ns_labels))
    return errors


def check_target(job, cfg, target, source, policies, templates, ns_labels):
    """Одна цель задания: обнаружение, keep, политики, порт в манифесте."""
    errors = []
    errors.extend(check_job(job, cfg, target))
    if target.get("external"):
        if not allowed(policies, "Egress", source, {"namespace": "", "labels": {}}, target["port"], "", ns_labels):
            errors.append("задание %s: нет исходящего правила на порт %d" % (job, target["port"]))
        return errors
    pod = {"namespace": target["namespace"], "labels": target["labels"]}
    mesh = in_mesh(source, ns_labels) and in_mesh(pod, ns_labels)
    number, name = (HBONE, "") if mesh else (target["port"], target["port_name"])
    how = " (обе стороны в сетке, порт HBONE)" if mesh else ""
    if not allowed(policies, "Egress", source, pod, number, name, ns_labels):
        errors.append("задание %s: allow-prometheus не разрешает исходящее к %s на порт %d%s" % (job, target["namespace"], number, how))
    if not allowed(policies, "Ingress", pod, source, number, name, ns_labels):
        errors.append("задание %s: политика %s не разрешает входящее от Prometheus на порт %d%s" % (job, target["namespace"], number, how))
    for labels, ports in templates:
        if selector_matches({"matchLabels": {k: v for k, v in target["labels"].items() if k != NONE_LABEL}}, labels) and labels:
            if target["port_name"] in ports and ports[target["port_name"]] != target["port"]:
                errors.append("задание %s: порт %s в манифесте %s, в TARGETS %d" % (job, target["port_name"], ports[target["port_name"]], target["port"]))
    return errors


def main(argv):
    rendered = []
    for arg in argv:
        namespace, _, path = arg.partition("=")
        if not path:
            print("аргумент — пространство=манифест: %s" % arg, file=sys.stderr)
            return 2
        rendered.append((namespace, path))
    errors = check(ROOT, rendered)
    for e in errors:
        print("ОТКАЗ:", e)
    if errors:
        print("сверка опроса: %d замечаний" % len(errors))
        return 1
    print("сверка опроса: метрики, задания и политики согласованы")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
