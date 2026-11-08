#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Тесты scripts/check-scrape.py: настоящие файлы дерева, копия с одной порчей.

Каждый тест воспроизводит дефект, который проверка обязана ловить, в том числе
оба случая, ради которых она написана: rabbitmq и kafka — правило есть, задания
или разрешения нет. Запускается в make lint-alerts перед самой проверкой.

Использование: python3 scripts/test-check-scrape.py пространство=манифест ...
"""
import importlib.util
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)
RENDERED = []

spec = importlib.util.spec_from_file_location("check_scrape", os.path.join(HERE, "check-scrape.py"))
check_scrape = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check_scrape)

VALUES = "deploy/observability/values/prometheus.yaml"
OBS_POLICY = "deploy/observability/networkpolicy.yaml"
STAGING_POLICY = "deploy/staging/networkpolicy.yaml"
KAFKA = "deploy/staging/kafka.yaml"
CONNECT_RULES = "deploy/monitoring/prometheus/kafka-connect.rules.yaml"


class Tree:
    def __init__(self):
        self.root = tempfile.mkdtemp(prefix="check-scrape-")
        for sub in ("deploy/monitoring/prometheus", "deploy/observability", "deploy/staging"):
            shutil.copytree(os.path.join(ROOT, sub), os.path.join(self.root, sub))

    def edit(self, rel, old, new):
        path = os.path.join(self.root, rel)
        with open(path, encoding="utf-8") as f:
            text = f.read()
        if old not in text:
            raise AssertionError("фрагмента нет в %s: %s" % (rel, old))
        with open(path, "w", encoding="utf-8") as f:
            f.write(text.replace(old, new, 1))

    def errors(self):
        return check_scrape.check(self.root, RENDERED)

    def close(self):
        shutil.rmtree(self.root)


class CheckScrape(unittest.TestCase):
    def setUp(self):
        self.tree = Tree()
        self.addCleanup(self.tree.close)

    def assertCaught(self, needle):
        errors = self.tree.errors()
        self.assertTrue(any(needle in e for e in errors), "%r нет в %s" % (needle, errors))

    def test_tree_is_clean(self):
        self.assertEqual(self.tree.errors(), [])

    def test_metric_without_source(self):
        self.tree.edit(CONNECT_RULES, "sum(kafka_connect_connector_status{", "sum(strange_metric{")
        self.assertCaught("strange_metric")

    def test_record_not_declared(self):
        self.tree.edit(CONNECT_RULES, "unless on () count(kafka_connect_connector_task_status{status=\"running\"}) > 0",
                       "unless on () alveola:typo:deployed")
        self.assertCaught("alveola:typo:deployed")

    def test_rabbitmq_job_missing(self):
        # Первый дефект: правило AL-NOTIF-QUEUE есть, задания rabbitmq нет.
        self.tree.edit(VALUES, "  - job_name: rabbitmq\n", "  - job_name: rabbitmq-x\n")
        self.assertCaught("задания опроса rabbitmq нет")

    def test_kafka_exporter_job_missing(self):
        # Второй дефект: то же с kafka-exporter.
        self.tree.edit(VALUES, "  - job_name: kafka-exporter\n", "  - job_name: kafka-exporter-x\n")
        self.assertCaught("задания опроса kafka-exporter нет")

    def test_egress_missing(self):
        # И правило, и задание есть, а allow-prometheus к цели нет.
        self.tree.edit(OBS_POLICY, "              strimzi.io/name: alveola-kafka-exporter\n      ports:\n        - port: 9404",
                       "              strimzi.io/name: alveola-kafka-exporter\n      ports:\n        - port: 9405")
        self.assertCaught("allow-prometheus не разрешает исходящее к telemetry")

    def test_ingress_missing(self):
        self.tree.edit(STAGING_POLICY, """              kubernetes.io/metadata.name: observability
      ports:
        - port: 15692""", """              kubernetes.io/metadata.name: observability
      ports:
        - port: 15693""")
        self.assertCaught("политика notifications не разрешает входящее")

    def test_ingress_on_other_pod_does_not_count(self):
        self.tree.edit(KAFKA, """      strimzi.io/name: alveola-kafka-exporter
  policyTypes: ["Ingress", "Egress"]""", """      strimzi.io/name: alveola-kafka-other
  policyTypes: ["Ingress", "Egress"]""")
        self.assertCaught("политика telemetry не разрешает входящее")

    def test_hbone_required_between_mesh_pods(self):
        # Порт приложения разрешён, HBONE нет: так выглядит правило «как до сетки».
        self.tree.edit(OBS_POLICY, """              app.kubernetes.io/name: keycloak
      ports:
        - port: 9000
        - port: 15008""", """              app.kubernetes.io/name: keycloak
      ports:
        - port: 9000""")
        self.assertCaught("порт HBONE")

    def test_static_target_through_service(self):
        # Дефект R2.3.1: опрос через Service на трёх узлах.
        self.tree.edit(VALUES, """  - job_name: emqx-stats
    metrics_path: /api/v5/prometheus/stats
    kubernetes_sd_configs:
      - role: pod
        namespaces:
          names: [devices]
    relabel_configs:
      - source_labels: [__meta_kubernetes_pod_label_app_kubernetes_io_name, __meta_kubernetes_pod_container_port_name]
        regex: emqx;dashboard
        action: keep
      - source_labels: [__meta_kubernetes_namespace]
        target_label: namespace
      - source_labels: [__meta_kubernetes_pod_name]
        target_label: pod
""", """  - job_name: emqx-stats
    metrics_path: /api/v5/prometheus/stats
    static_configs:
      - targets: ["emqx.devices.svc:18083"]
""")
        self.assertCaught("цель задана адресом")

    def test_keep_selects_nothing(self):
        self.tree.edit(VALUES, "regex: mqtt-bridge;KafkaConnect;tcp-prometheus", "regex: mqtt-bridge;KafkaConnect;prometheus")
        self.assertCaught("keep")

    def test_service_namespace_missing_in_discovery(self):
        # Одно задание на все выделенные сервисы: пропущенное пространство имён
        # сервисов телеметрии (R2.5.3) — отказ, хотя цель notification в нём есть.
        self.tree.edit(VALUES, "names: [notifications, telemetry, monitoring-rules, devices, tenant, identity, platform-admin, scheduler]",
                       "names: [notifications, monitoring-rules, devices, tenant, identity, platform-admin, scheduler]")
        self.assertCaught("пространство имён цели telemetry")

    def test_wrong_namespace_in_discovery(self):
        self.tree.edit(VALUES, "names: [notifications]", "names: [telemetry]")
        self.assertCaught("пространство имён цели notifications")

    def test_unknown_job(self):
        self.tree.edit(VALUES, "  - job_name: rabbitmq\n", "  - job_name: rabbitmq\n  - job_name: new-job\n    static_configs: []\n")
        self.assertCaught("задание new-job не описано")

    def test_port_differs_from_manifest(self):
        self.tree.edit("deploy/staging/emqx.yaml", "{name: dashboard, containerPort: 18083}", "{name: dashboard, containerPort: 18084}")
        self.assertCaught("порт dashboard в манифесте 18084")


class Metrics(unittest.TestCase):
    def test_names(self):
        expr = """histogram_quantile(0.95, sum by (le) (rate(a_b_bucket{x="y",z=~"q|r"}[5m] offset 1h)))
          / on (pod) group_left(node) alveola:rec:x unless ignoring (l) c_d or vector(1) and up{job="a"}"""
        self.assertEqual(check_scrape.metrics_of(expr), {"a_b_bucket", "alveola:rec:x", "c_d", "up"})

    def test_string_with_brace(self):
        self.assertEqual(check_scrape.metrics_of('m{a="}x y"}'), {"m"})


if __name__ == "__main__":
    RENDERED.extend(tuple(a.split("=", 1)) for a in sys.argv[1:])
    sys.argv = sys.argv[:1]
    unittest.main()
