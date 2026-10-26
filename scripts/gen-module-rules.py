#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Порождает deploy/monitoring/prometheus/modules.rules.yaml — записи
Prometheus «запросы, ошибки и задержка HTTP по модулям ядра» и «клиентский
API» из путей контракта alveola-api.yaml (R1.7.1, US-801).

Зачем генератор. Весь HTTP-трафик монолита R0–R1 — одна гистограмма
otelhttp http_server_request_duration_seconds; модуль, обслуживающий
запрос, виден только по метке http_route (шаблон маршрута,
13a-technology-stack.md, раздел 3.1). Перечень шаблонов модуля, записанный
вручную, разошёлся бы с контрактом при первой новой операции: запросы
нового пути выпали бы из панелей и из оповещений AL-GW-* молча. Генератор
относит к модулю каждый путь контракта и отказывает, если путь не подошёл
ни под одно правило, — новый путь требует решения, а не теряется.

Метка http_route — путь из контракта с префиксом /api/v1 (servers
контракта; httpin.BaseURL), без метода: otelhttp отделяет метод в метку
http_request_method. Поэтому модуль определяется путём; два метода одного
пути относятся к одному модулю (DELETE /me — заявка субъекта модуля tenant
— учитывается вместе с GET /me модуля identity).

Записи (00-conventions.md, раздел 13: alveola:<показатель>:<окно>):

  alveola:http_requests:rate5m{module}           запросы в секунду
  alveola:http_errors:rate5m{module}             ответы 5xx в секунду
  alveola:http_errors:ratio_rate5m{module}       доля ответов 5xx
  alveola:http_latency_seconds:p95_5m{module}    P95 успешных (не 5xx)
  alveola:http_latency_seconds:p99_5m{module}    P99 успешных
  alveola:api_*                                  то же без метки — клиентский
                                                 API: пути сервера api
                                                 контракта (без /support/** и
                                                 точки входа устройств)
  alveola:api_{requests,errors}:rate{30m,1h,2h,6h,1d,3d}
  alveola:api_errors:ratio_rate{30m,1h,2h,6h,1d,3d}
                                                 окна скорости расходования
                                                 бюджета (07-slo-catalog.md,
                                                 раздел 2.1; R1.7.3, R2.6.2:
                                                 показатель api-availability
                                                 deploy/monitoring/slo)
  alveola:api_{requests,errors}_by_revision:rate15m{rollouts_pod_template_hash}
                                                 то же по ревизии пода за 15
                                                 минут — анализ выката
                                                 (11-cicd, раздел 3.2; R2.6.2)

Использование (из корня репозитория):
  python3 scripts/gen-module-rules.py           записать файл (make gen-monitoring)
  python3 scripts/gen-module-rules.py --check   сверить файл с контрактом
"""
import pathlib
import re
import sys

try:
    import yaml
except ImportError:  # pragma: no cover
    print("требуется PyYAML: pip install pyyaml", file=sys.stderr)
    sys.exit(2)

ROOT = pathlib.Path(__file__).resolve().parents[1]
SPEC = ROOT / "docs/phases/phase-b-requirements-and-contracts/api/alveola-api.yaml"
OUT = ROOT / "deploy/monitoring/prometheus/modules.rules.yaml"
BASE_URL = "/api/v1"
METHODS = ("get", "post", "put", "patch", "delete")
HISTOGRAM = "http_server_request_duration_seconds"

# Модули ядра (00-conventions.md, раздел 2.1) в порядке панелей. Модули без
# собственных путей (Telemetry Ingestion, Scheduling) показываются на
# дашборде своими метриками, а не HTTP.
MODULES = {
    "identity": "Identity & Access: вход, профиль",
    "tenant": "Tenant Management: организация, участники, площадки, заявки на данные",
    "device": "Device Identity и Runtime: устройства организации, команды, состояние",
    "provisioning": "Device Provisioning: точка входа устройств",
    "telemetry": "Telemetry Aggregation: текущие показания и история",
    "monitoring": "Monitoring & Rules: правила и тревоги",
    "notification": "Notifications: каналы, предпочтения, журнал доставки",
    "admin": "Platform Admin & Audit: консоль поддержки, журнал, состояние платформы",
}

# Путь контракта → модуль: первое совпавшее правило. Порядок существенен:
# история показаний лежит под путём устройства, но обслуживается Telemetry
# Aggregation.
RULES = [
    (r"^/devices/", "provisioning"),        # сервер device контракта (Р-9)
    (r"^/support/", "admin"),               # сервер admin контракта (T-71)
    (r"^/status$", "admin"),                # сводка состояния платформы (FR-36)
    (r"^/organizations/\{orgId\}/audit-log$", "admin"),
    (r"^/auth/", "identity"),
    (r"^/me$", "identity"),
    (r"^/me/", "tenant"),                   # права субъекта данных (R1.5.5)
    (r"^/organizations/\{orgId\}/telemetry/", "telemetry"),
    (r"^/organizations/\{orgId\}/devices/\{deviceId\}/telemetry/", "telemetry"),
    (r"^/organizations/\{orgId\}/devices", "device"),
    (r"^/organizations/\{orgId\}/(rules|alerts)", "monitoring"),
    (r"^/organizations/\{orgId\}/notifications/", "notification"),
    (r"^/organizations", "tenant"),
    (r"^/invitations/", "tenant"),
    (r"^/billing/", "tenant"),              # подписка — Tenant Management (R3)
]

# Пути, которые обслуживает не клиентский слушатель (servers контракта):
# консоль поддержки и точка входа устройств. В клиентский API (AL-GW-*,
# 07-slo-catalog.md, раздел 3) они не входят.
NOT_CLIENT = (r"^/support/", r"^/devices/")

# Окна скорости расходования бюджета клиентского API кроме 5 минут
# (07-slo-catalog.md, раздел 2.1; R1.7.3): пары критического уровня 1 ч /
# 5 мин и 6 ч / 30 мин, предупреждения — 1 сут / 2 ч и 3 сут / 6 ч (R2.6.2).
BURN_WINDOWS = ("30m", "1h", "2h", "6h", "1d", "3d")
# Метка ревизии пода (хэш шаблона Argo Rollouts; переразметка задания
# alveola, deploy/observability/values/prometheus.yaml) и окно анализа
# постепенного выката (11-cicd, раздел 3.2: 15 минут).
REVISION = "rollouts_pod_template_hash"
REVISION_WINDOW = "15m"


def module_of(path: str) -> str:
    for pattern, module in RULES:
        if re.search(pattern, path):
            return module
    raise SystemExit(f"путь контракта {path} не отнесён ни к одному модулю: дополните RULES в {__file__}")


def contract_paths() -> list[str]:
    doc = yaml.safe_load(SPEC.read_text(encoding="utf-8"))
    return sorted(p for p, ops in doc["paths"].items() if any(m in ops for m in METHODS))


def re_escape(s: str) -> str:
    """Экранирование метасимволов RE2 (re.escape экранирует и дефис — шумно)."""
    return re.sub(r"([\\.+*?()|\[\]{}^$])", r"\\\1", s)


def selector(paths: list[str]) -> str:
    """Матчер метки http_route по точному перечню шаблонов. Фигурные скобки
    экранируются: в строке PromQL обратная косая черта удваивается."""
    alts = "|".join(re_escape(BASE_URL + p).replace("\\", "\\\\") for p in paths)
    return f'http_route=~"{alts}"'


def rate_pair(record_prefix: str, sel: str, lbl: dict, window: str) -> list[dict]:
    """Запросы и ответы 5xx в секунду за окно window."""
    count = f"{HISTOGRAM}_count"
    return [
        {"record": f"alveola:{record_prefix}_requests:rate{window}",
         "expr": f"sum(rate({count}{{{sel}}}[{window}]))", **lbl},
        # Без ответов 5xx за окно ряда ошибок нет вовсе, и доля ошибок
        # пропала бы с панели вместо нуля: «or 0 * запросы».
        {"record": f"alveola:{record_prefix}_errors:rate{window}",
         "expr": (f'sum(rate({count}{{{sel},http_response_status_code=~"5.."}}[{window}]))\n'
                  f"  or 0 * sum(rate({count}{{{sel}}}[{window}]))"), **lbl},
    ]


def rate_pair_by_revision(record_prefix: str, sel: str) -> list[dict]:
    """Запросы и ответы 5xx в секунду по ревизии пода за окно анализа выката."""
    count = f"{HISTOGRAM}_count"
    w = REVISION_WINDOW
    return [
        {"record": f"alveola:{record_prefix}_requests_by_revision:rate{w}",
         "expr": f"sum by ({REVISION}) (rate({count}{{{sel}}}[{w}]))"},
        {"record": f"alveola:{record_prefix}_errors_by_revision:rate{w}",
         "expr": (f'sum by ({REVISION}) (rate({count}{{{sel},http_response_status_code=~"5.."}}[{w}]))\n'
                  f"  or 0 * sum by ({REVISION}) (rate({count}{{{sel}}}[{w}]))")},
    ]


def rule_set(record_prefix: str, sel: str, labels: dict) -> list[dict]:
    lbl = {"labels": dict(labels)} if labels else {}
    bucket = f"{HISTOGRAM}_bucket"
    return rate_pair(record_prefix, sel, lbl, "5m") + [
        {"record": f"alveola:{record_prefix}_latency_seconds:p95_5m",
         "expr": (f"histogram_quantile(0.95,\n"
                  f'  sum by (le) (rate({bucket}{{{sel},http_response_status_code!~"5.."}}[5m])))'), **lbl},
        {"record": f"alveola:{record_prefix}_latency_seconds:p99_5m",
         "expr": (f"histogram_quantile(0.99,\n"
                  f'  sum by (le) (rate({bucket}{{{sel},http_response_status_code!~"5.."}}[5m])))'), **lbl},
    ]


class Literal(str):
    """Строка, которую YAML выводит блоком «|»."""


class Dumper(yaml.SafeDumper):
    """Вложенные списки с отступом (как в остальных файлах правил), без
    якорей YAML: одинаковые метки модулей повторяются, а не ссылаются."""

    def increase_indent(self, flow=False, indentless=False):
        return super().increase_indent(flow, False)

    def ignore_aliases(self, data):
        return True


def literal_presenter(dumper, data):
    style = "|" if "\n" in data else None
    return dumper.represent_scalar("tag:yaml.org,2002:str", data, style=style)


Dumper.add_representer(Literal, literal_presenter)

HEADER = """\
# СГЕНЕРИРОВАНО scripts/gen-module-rules.py из путей alveola-api.yaml — не
# править вручную: make gen-monitoring (входит в make gen; make gen-check
# сверяет файл с контрактом).
#
# Запросы, ответы 5xx и задержка HTTP по модулям ядра (метка module) и по
# клиентскому API (alveola:api_*, без консоли поддержки и точки входа
# устройств) — источник панелей дашборда deploy/monitoring/grafana и
# оповещений AL-GW-* (R1.7.1, US-801; 07-slo-catalog.md, раздел 3).
# Исходный ряд — гистограмма otelhttp http_server_request_duration_seconds
# (13a-technology-stack.md, раздел 3.1); модуль — по точному перечню
# шаблонов маршрута (http_route) путей контракта.
"""


def render() -> str:
    by_module: dict[str, list[str]] = {m: [] for m in MODULES}
    client: list[str] = []
    for path in contract_paths():
        by_module[module_of(path)].append(path)
        if not any(re.search(p, path) for p in NOT_CLIENT):
            client.append(path)

    rules: list[dict] = []
    for module, paths in by_module.items():
        if paths:
            rules += rule_set("http", selector(paths), {"module": module})
    rules += rule_set("api", selector(client), {})
    # Окна скорости расходования бюджета клиентского API
    # (07-slo-catalog.md, раздел 2.1) и по ревизии пода (R2.6.2).
    for window in BURN_WINDOWS:
        rules += rate_pair("api", selector(client), {}, window)
    rules += rate_pair_by_revision("api", selector(client))
    rules += [
        {"record": "alveola:http_errors:ratio_rate5m",
         "expr": "alveola:http_errors:rate5m / alveola:http_requests:rate5m"},
    ]
    for window in ("5m",) + BURN_WINDOWS:
        rules.append({"record": f"alveola:api_errors:ratio_rate{window}",
                      "expr": f"alveola:api_errors:rate{window} / alveola:api_requests:rate{window}"})
    for r in rules:
        r["expr"] = Literal(r["expr"])
    doc = {"groups": [{"name": "alveola-modules", "interval": "1m", "rules": rules}]}
    body = yaml.dump(doc, Dumper=Dumper, allow_unicode=True, sort_keys=False, width=10_000)
    return HEADER + body


def main() -> int:
    text = render()
    if "--check" in sys.argv[1:]:
        current = OUT.read_text(encoding="utf-8") if OUT.exists() else ""
        if current != text:
            print(f"{OUT.relative_to(ROOT)} расходится с контрактом: выполните make gen-monitoring", file=sys.stderr)
            return 1
        print(f"{OUT.relative_to(ROOT)} соответствует контракту")
        return 0
    OUT.write_text(text, encoding="utf-8")
    print(f"записан {OUT.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
