#!/usr/bin/env python3
"""Локализация обработки ПДн в манифестах окружений (R1.8.4, NFR-COMPL-1;
152-ФЗ, ч. 5 ст. 18: запись, систематизация, накопление, хранение,
уточнение и извлечение ПДн граждан РФ — в базах данных на территории РФ).

Читает отрисованные манифесты (helm template, kubectl kustomize) и ищет в
строковых значениях адреса, по которым кластер передаёт данные: URL
(`схема://[пользователь@]узел`) в любом месте строки и `узел:порт` всей
строкой, а также имя узла без схемы и порта всей строкой (KC_SMTP_HOST).
Это переменные окружения, аргументы, ConfigMap, ресурсы операторов. Узел
допустим, если он:
  - внутри кластера: имя без точки (Service своего пространства имён),
    `<service>.<namespace>` для пространства имён из манифестов или
    CLUSTER_NAMESPACES, `*.svc`, `*.cluster.local`, `localhost`, частный,
    петлевой или неуказанный IP-адрес;
  - в домене платформы или облака в РФ — ALLOWED_DOMAINS.
Остальное — нарушение: адрес вне РФ (или неизвестно где) в конфигурации
окружения значит, что данные уходят туда без строки перечня процессов
обработки и решения о трансграничной передаче (ст. 12).

Не проверяются: имена образов (реестр — источник кода, а не получатель
данных), метки и аннотации, адреса, которых нет в конфигурации, — конечные
точки Web Push задаёт браузер пользователя (трансграничная передача
оформлена уведомлением notification/port.CrossBorderNoticeText, R1.8.4,
раздел 4.7).

Использование:
  python3 scripts/check-localization.py <файл|->...
  python3 scripts/check-localization.py --self-test
"""
import io
import ipaddress
import re
import sys
from urllib.parse import urlsplit

try:
    import yaml
except ImportError:
    print("требуется PyYAML: pip install pyyaml", file=sys.stderr)
    sys.exit(2)

# Домены с узлами в РФ: домен платформы (серверы и почтовый релей —
# Selectel) и облако Selectel (S3 ru-1/ru-3, реестр образов). Внешний
# получатель данных добавляется сюда только вместе со строкой перечня
# процессов обработки (R1.8.4, раздел 4.2).
ALLOWED_DOMAINS = ("alveola.ru", "selcloud.ru")

# Пространства имён кластера, которых может не быть в отрисованных
# манифестах (операторы и мониторинг ставит install.sh). С R2.1.1 —
# пространства имён платформы по 12-deployment-plan.md, раздел 1.1
# (deploy/staging/namespaces.yaml; чарт отрисовывается с -n gateway и
# называет соседей полными именами), сетка Istio (istio-system, R2.0.2) и
# контроллер Argo Rollouts (argo-rollouts, R2.0.5). alveola — пространство
# имён пилота R0–R1 до переноса данных в кластер R2 (R2.0.1, раздел 1.4).
CLUSTER_NAMESPACES = {"alveola", "monitoring", "kyverno", "cnpg-system",
                      "cert-manager", "traefik", "kube-system", "argocd",
                      "gateway", "identity", "tenant", "devices", "telemetry",
                      "monitoring-rules", "notifications", "platform-admin",
                      "scheduler", "platform-services", "data", "observability",
                      "istio-system", "argo-rollouts"}

# Ключи, значения которых — не адреса получателей данных.
SKIP_KEYS = {"metadata", "image", "apiVersion", "kind", "imagePullPolicy"}

# Ключи, значения которых похожи на имя узла, но называют файл, объект или
# группу API: subPath, ключ Secret, fieldPath, имя модуля оператора.
# Параметры Kafka `*.class` называют класс Java (R2.2.1). Объекты топологии
# RabbitMQ (Binding, Queue, R2.4.1) называют обменники и очереди.
NAME_KEYS = {"name", "key", "subPath", "path", "fieldPath", "group", "apiGroup", "apiGroups",
             "source", "destination", "x-dead-letter-exchange"}

URL_RE = re.compile(r"\b[a-z][a-z0-9+.-]*://[^\s\"'`<>]+")
HOSTPORT_RE = re.compile(r"^([A-Za-z0-9_.-]+):[0-9]{1,5}$")
# Имя узла с точкой; последняя метка не число — номер версии не имя узла.
BARE_HOST_RE = re.compile(r"^[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z][A-Za-z0-9-]*$")
NON_NET_SCHEMES = {"file", "unix", "data", "urn"}
# Подстановки времени выполнения ($(VAR), ${VAR}, {{ … }}).
PLACEHOLDER_RE = re.compile(r"[${}%]")


def host_allowed(host, namespaces):
    host = host.strip("[]").rstrip(".").lower()
    if not host or PLACEHOLDER_RE.search(host):
        return True
    try:
        ip = ipaddress.ip_address(host)
        return ip.is_private or ip.is_loopback or ip.is_unspecified or ip.is_link_local
    except ValueError:
        pass
    labels = host.split(".")
    if len(labels) == 1:
        return True
    if host.endswith(".svc") or host.endswith(".cluster.local"):
        return True
    if len(labels) == 2 and labels[1] in namespaces:
        return True
    return any(host == d or host.endswith("." + d) for d in ALLOWED_DOMAINS)


def hosts_in(value, key=""):
    for m in URL_RE.finditer(value):
        try:
            u = urlsplit(m.group(0))
            host = u.hostname
        except ValueError:
            continue
        if u.scheme.lower() not in NON_NET_SCHEMES and host:
            yield host
    for line in value.splitlines():
        m = HOSTPORT_RE.match(line.strip())
        if m:
            yield m.group(1)
        elif key not in NAME_KEYS and not key.endswith(".class") and BARE_HOST_RE.match(line.strip()):
            yield line.strip()


def walk(node, path, key=""):
    if isinstance(node, dict):
        for k, v in node.items():
            if k not in SKIP_KEYS:
                yield from walk(v, f"{path}.{k}", k)
    elif isinstance(node, list):
        for i, v in enumerate(node):
            name = v.get("name") if isinstance(v, dict) else None
            yield from walk(v, f"{path}[{name or i}]", key)
    elif isinstance(node, str):
        for h in hosts_in(node, key):
            yield path, h


def check(docs, source):
    docs = [d for d in docs if isinstance(d, dict)]
    namespaces = set(CLUSTER_NAMESPACES)
    for d in docs:
        meta = d.get("metadata") or {}
        if meta.get("namespace"):
            namespaces.add(meta["namespace"])
        if d.get("kind") == "Namespace" and meta.get("name"):
            namespaces.add(meta["name"])
    found, bad = 0, []
    for d in docs:
        meta = d.get("metadata") or {}
        ident = f"{d.get('kind')}/{meta.get('name')}"
        for path, host in walk(d, ""):
            found += 1
            if not host_allowed(host, namespaces):
                bad.append(f"{source}: {ident}{path}: {host}")
    return found, bad


SELF_TEST_OK = """
apiVersion: v1
kind: ConfigMap
metadata: {name: ok, namespace: alveola, labels: {app.kubernetes.io/name: x}}
data:
  dsn: postgres://alveola:secret@alveola-pg-rw:5432/alveola?sslmode=require
  monitoring: http://prometheus.monitoring:9090
  svc: https://keycloak.alveola.svc.cluster.local/realms/alveola
  s3: s3.ru-1.storage.selcloud.ru:443
  smtp: smtp.alveola.ru:587
  listen: 0.0.0.0:8000
  local: http://127.0.0.1:8001/healthz
  file: file:///etc/alveola/ca.pem
  bare: smtp.alveola.ru
  version: 1.27.3
  mount: {subPath: emqx.conf, key: ca.crt, group: cert-manager.io}
  replica.selector.class: org.apache.kafka.common.replica.RackAwareReplicaSelector
  binding: {source: notifications.retry, destination: notifications.critical}
  queue: {x-dead-letter-exchange: notifications.dlq}
"""
SELF_TEST_BAD = {
    "внешний S3": "s3: https://s3.eu-central-1.amazonaws.com/bucket",
    "почта вне РФ": "smtp: smtp.gmail.com:587",
    "пользователь в URL": "dsn: postgres://u:p@db.example.com:5432/x",
    "похожий домен": "api: https://alveola.ru.example.com/",
    "публичный IP": "otel: http://8.8.8.8:4318",
    "похожее имя кластера": "api: https://x.svc.example.com/",
    "узел без схемы и порта": "s3: s3.amazonaws.com",
    "адрес в параметре класса": "foo.class: https://kafka.example.com/",
    "адрес в имени обменника": "destination: https://amqp.example.com/",
}


def self_test():
    n, bad = check(yaml.safe_load_all(io.StringIO(SELF_TEST_OK)), "ok")
    errors = [f"ложное срабатывание: {b}" for b in bad]
    if n < 8:
        errors.append(f"в допустимом примере найдено {n} адресов из 8")
    for name, line in SELF_TEST_BAD.items():
        doc = f"kind: ConfigMap\nmetadata: {{name: bad}}\ndata:\n  {line}\n"
        _, bad = check(yaml.safe_load_all(io.StringIO(doc)), name)
        if not bad:
            errors.append(f"не найдено нарушение: {name} ({line})")
    for e in errors:
        print(e, file=sys.stderr)
    if not errors:
        print(f"самопроверка: допустимых {n}, нарушений найдено {len(SELF_TEST_BAD)} из {len(SELF_TEST_BAD)}")
    return 1 if errors else 0


def main(argv):
    if argv == ["--self-test"]:
        return self_test()
    if not argv:
        print(__doc__, file=sys.stderr)
        return 2
    total, bad = 0, []
    for a in argv:
        if a == "-":
            n, v = check(yaml.safe_load_all(sys.stdin), "stdin")
        else:
            with open(a, encoding="utf-8") as f:
                n, v = check(yaml.safe_load_all(f), a)
        total += n
        bad += v
    if bad:
        print("адреса вне кластера и вне доменов в РФ (152-ФЗ, ч. 5 ст. 18):", file=sys.stderr)
        for line in bad:
            print("  " + line, file=sys.stderr)
        print("допустимые домены — ALLOWED_DOMAINS в scripts/check-localization.py", file=sys.stderr)
        return 1
    print(f"локализация: адресов {total}, все внутри кластера или в РФ")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
