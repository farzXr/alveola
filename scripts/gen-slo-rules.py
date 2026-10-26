#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Порождает deploy/monitoring/prometheus/slo.rules.yaml — записи и
оповещения скорости расходования бюджета ошибок по Каталогу SLO (R2.6.2,
US-802) из deploy/monitoring/slo/catalog.yaml.

Зачем генератор. Правило multi-window multi-burn-rate (07-slo-catalog.md,
раздел 2.1) одинаково для всех показателей: доля нарушений за семь окон,
деление на бюджет (1 − цель), четыре пары окон с множителями. Вручную это
десятки почти одинаковых правил на показатель, и опечатка в одном окне
незаметна. Каталог задаёт только то, что у показателей различается:
источник, цель и оповещение критического уровня.

Записи (00-conventions.md, раздел 13: alveola:<показатель>:<окно>):

  alveola:slo_objective:ratio{slo}                  цель показателя
  alveola:slo_bad:indicator{slo}                    (sli: time) доля плохого
                                                    в момент вычисления, 0…1;
                                                    не пишется первые 2 минуты
                                                    работы Prometheus (WARMUP)
  alveola:slo_errors:ratio_rate<W>{slo}             доля нарушений за окно W
  alveola:slo_burn_rate:<W>{slo}                    скорость расходования:
                                                    доля / (1 − цель)
  alveola:slo_errors_by_revision:ratio_rate15m{slo,rollouts_pod_template_hash}
  alveola:slo_burn_rate_by_revision:15m{slo,rollouts_pod_template_hash}
                                                    по ревизии пода — анализ
                                                    постепенного выката
                                                    (11-cicd, раздел 3.2)

W — 5m, 30m, 1h, 2h, 6h, 1d, 3d. Оповещения:

  <page>         критический уровень, вызов дежурного: скорость за 1 ч и
                 5 мин выше 14,4 либо за 6 ч и 30 мин выше 6 — по всем
                 показателям с этим page (одно правило на идентификатор);
  AL-SLO-BUDGET  предупреждение, задача на разбор: за 1 сут и 2 ч выше 3
                 либо за 3 сут и 6 ч выше 1 — по всем показателям каталога.

Левый операнд and — короткое окно: значение оповещения — скорость за
короткое окно (00-conventions.md, раздел 13). Записи и оповещения — в
одной группе: правила группы вычисляются по порядку, и оповещение видит
записи того же шага.

Использование (из корня репозитория):
  python3 scripts/gen-slo-rules.py           записать файл (make gen-monitoring)
  python3 scripts/gen-slo-rules.py --check   сверить файл с каталогом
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
CATALOG = ROOT / "deploy/monitoring/slo/catalog.yaml"
OUT = ROOT / "deploy/monitoring/prometheus/slo.rules.yaml"

WINDOWS = ("5m", "30m", "1h", "2h", "6h", "1d", "3d")
# 07-slo-catalog.md, раздел 2.1: (множитель, длинное окно, короткое окно).
PAGE_PAIRS = ((14.4, "1h", "5m"), (6, "6h", "30m"))
TICKET_PAIRS = ((3, "1d", "2h"), (1, "3d", "6h"))
# for оповещений: критическое — как у AL-GW-AVAIL R1.7.3 (короткое окно
# 5 минут уже сглаживает одиночный выброс); предупреждение — задача, а не
# вызов, лишние 15 минут ничего не стоят, а дребезг на границе порога
# создавал бы задачи-дубли.
PAGE_FOR = "2m"
TICKET_FOR = "15m"
# Показатель вида «время» не вычисляется первые 2 минуты работы
# Prometheus: до первого опроса целей ряда up нет, и выражения, которые
# заменяют отсутствие единицей (api-up, keycloak-availability,
# postgres-availability), записали бы нарушение — после каждого
# перезапуска Prometheus в коротком окне оказывался бы «простой», и
# AL-GW-AVAIL со status_page объявлял бы сбой на странице состояния.
# 2 минуты — восемь интервалов опроса (15 с) с запасом на обнаружение
# целей; отсутствие точки avg_over_time не учитывает.
WARMUP = 'time() - max(process_start_time_seconds{job="prometheus"}) > 120'

SLO_RE = re.compile(r"^[a-z][a-z0-9-]*$")


class Literal(str):
    """Строка, которую YAML выводит блоком «|»."""


class Dumper(yaml.SafeDumper):
    """Вложенные списки с отступом (как в остальных файлах правил), без
    якорей YAML."""

    def increase_indent(self, flow=False, indentless=False):
        return super().increase_indent(flow, False)

    def ignore_aliases(self, data):
        return True


def literal_presenter(dumper, data):
    style = "|" if "\n" in data else None
    return dumper.represent_scalar("tag:yaml.org,2002:str", data, style=style)


Dumper.add_representer(Literal, literal_presenter)

HEADER = """\
# СГЕНЕРИРОВАНО scripts/gen-slo-rules.py из deploy/monitoring/slo/catalog.yaml
# — не править вручную: make gen-monitoring (входит в make gen; make
# gen-check сверяет файл с каталогом).
#
# Скорость расходования бюджета ошибок по Каталогу SLO (R2.6.2, US-802;
# 07-slo-catalog.md, разделы 2.1 и 2.4): доля нарушений и скорость за окна
# 5m, 30m, 1h, 2h, 6h, 1d, 3d с меткой slo; оповещения критического уровня
# — пары 1 ч / 5 мин (14,4) и 6 ч / 30 мин (6), предупреждение
# AL-SLO-BUDGET — пары 1 сут / 2 ч (3) и 3 сут / 6 ч (1). Маршруты —
# deploy/monitoring/alertmanager/alveola.yaml.
"""


def fail(msg: str):
    raise SystemExit(f"{CATALOG.relative_to(ROOT)}: {msg}")


def load() -> dict:
    doc = yaml.safe_load(CATALOG.read_text(encoding="utf-8"))
    seen = set()
    for s in doc["slos"]:
        name = s.get("slo", "")
        if not SLO_RE.match(name) or name in seen:
            fail(f"имя показателя {name!r} пустое, не в нижнем регистре через дефис либо повторяется")
        seen.add(name)
        if not 0 < float(s["objective"]) < 1:
            fail(f"{name}: цель вне (0, 1)")
        if s["sli"] == "events":
            for k in ("errors", "total"):
                if "{window}" not in s.get(k, ""):
                    fail(f"{name}: шаблон {k} без {{window}}")
        elif s["sli"] == "time":
            if not s.get("bad") or "{window}" in s["bad"]:
                fail(f"{name}: sli time — выражение bad без окна")
            if "by_revision" in s:
                fail(f"{name}: by_revision — только для sli events")
        else:
            fail(f"{name}: sli — events либо time, а не {s['sli']!r}")
        page = s.get("page")
        if page and page not in doc.get("pages", {}):
            fail(f"{name}: оповещения {page} нет в pages")
    used = {s.get("page") for s in doc["slos"]}
    for page in doc.get("pages", {}):
        if page not in used:
            fail(f"оповещение {page} из pages не назначено ни одному показателю")
    return doc


def group(expr: str) -> str:
    """Скобки вокруг составного выражения."""
    expr = expr.strip()
    if re.fullmatch(r"[A-Za-z_:][A-Za-z0-9_:]*(\{[^}]*\})?", expr):
        return expr
    if "\n" in expr:
        return "(\n  " + expr.replace("\n", "\n  ") + "\n)"
    return f"({expr})"


def pct(objective: float) -> str:
    return f"{objective * 100:.2f}".rstrip("0").rstrip(".").replace(".", ",") + " %"


def slo_matcher(names: list[str]) -> str:
    return f'slo="{names[0]}"' if len(names) == 1 else f'slo=~"{"|".join(names)}"'


def pairs_expr(pairs, matcher: str) -> str:
    sel = f"{{{matcher}}}" if matcher else ""
    parts = []
    for factor, long_w, short_w in pairs:
        parts.append(f"(alveola:slo_burn_rate:{short_w}{sel} > {factor} and alveola:slo_burn_rate:{long_w}{sel} > {factor})")
    return "\nor\n".join(parts)


def render() -> str:
    doc = load()
    slos = doc["slos"]
    rules: list[dict] = []
    for s in slos:
        rules.append({"record": "alveola:slo_objective:ratio", "expr": f"vector({s['objective']})",
                      "labels": {"slo": s["slo"]}})
    for s in slos:
        if s["sli"] == "time":
            rules.append({"record": "alveola:slo_bad:indicator",
                          "expr": f"{group(s['bad'])}\nand on ()\n({WARMUP})", "labels": {"slo": s["slo"]}})
    for w in WINDOWS:
        for s in slos:
            if s["sli"] == "events":
                expr = (group(s["errors"].replace("{window}", w)) + "\n/\n" +
                        group(s["total"].replace("{window}", w)))
            else:
                expr = f'avg_over_time(alveola:slo_bad:indicator{{slo="{s["slo"]}"}}[{w}])'
            rules.append({"record": f"alveola:slo_errors:ratio_rate{w}", "expr": expr, "labels": {"slo": s["slo"]}})
    for w in WINDOWS:
        rules.append({"record": f"alveola:slo_burn_rate:{w}",
                      "expr": f"alveola:slo_errors:ratio_rate{w} / on (slo) (1 - alveola:slo_objective:ratio)"})
    for s in slos:
        rev = s.get("by_revision")
        if rev:
            rules.append({"record": "alveola:slo_errors_by_revision:ratio_rate15m",
                          "expr": f"{group(rev['errors'])}\n/\n{group(rev['total'])}", "labels": {"slo": s["slo"]}})
    if any(s.get("by_revision") for s in slos):
        rules.append({"record": "alveola:slo_burn_rate_by_revision:15m",
                      "expr": ("alveola:slo_errors_by_revision:ratio_rate15m\n"
                               "  / on (slo) group_left () (1 - alveola:slo_objective:ratio)")})

    for page, meta in doc["pages"].items():
        members = [s for s in slos if s.get("page") == page]
        names = [s["slo"] for s in members]
        goals = "; ".join(f"{s['slo']} — {pct(s['objective'])} (07-slo-catalog.md, раздел {s['section']})"
                          for s in members)
        rules.append({
            "alert": page,
            "expr": pairs_expr(PAGE_PAIRS, slo_matcher(names)),
            "for": PAGE_FOR,
            "labels": {"severity": "critical", **meta.get("labels", {})},
            "annotations": {
                "summary": meta["summary"],
                "description": (
                    "Показатель {{ $labels.slo }} расходует бюджет ошибок в {{ printf \"%.1f\" $value }} раза быстрее "
                    "нормы (1 — бюджет 30 суток кончается ровно за 30 суток, 14,4 — за двое, 6 — за пять). "
                    f"Цели: {goals}."),
                "runbook": meta["runbook"],
                **({"public_summary": meta["public_summary"]} if "public_summary" in meta else {}),
            },
        })
    rules.append({
        "alert": "AL-SLO-BUDGET",
        "expr": pairs_expr(TICKET_PAIRS, ""),
        "for": TICKET_FOR,
        "labels": {"severity": "warning"},
        "annotations": {
            "summary": "Бюджет ошибок {{ $labels.slo }} расходуется быстрее нормы",
            "description": (
                "Показатель {{ $labels.slo }} расходует бюджет ошибок в {{ printf \"%.1f\" $value }} раза быстрее "
                "нормы за 2 ч (при 3 и выше сутки подряд — 10 % месячного бюджета за сутки) либо за 6 ч (при 1 и "
                "выше трое суток подряд — бюджет кончится к концу окна). Не вызов: задача на разбор в рабочее "
                "время. Цель и источник — 07-slo-catalog.md, раздел 2.4."),
            "runbook": "13-runbook.md, 4.50 «Расход бюджета ошибок»",
        },
    })

    for r in rules:
        r["expr"] = Literal(r["expr"])
    out = {"groups": [{"name": "alveola-slo", "interval": "1m", "rules": rules}]}
    return HEADER + yaml.dump(out, Dumper=Dumper, allow_unicode=True, sort_keys=False, width=10_000)


def main() -> int:
    text = render()
    if "--check" in sys.argv[1:]:
        current = OUT.read_text(encoding="utf-8") if OUT.exists() else ""
        if current != text:
            print(f"{OUT.relative_to(ROOT)} расходится с каталогом: выполните make gen-monitoring", file=sys.stderr)
            return 1
        print(f"{OUT.relative_to(ROOT)} соответствует каталогу")
        return 0
    OUT.write_text(text, encoding="utf-8")
    print(f"записан {OUT.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
