#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Сверка оповещений Prometheus с реестром оповещений и плейбуками.

07-slo-catalog.md, раздел 2.3: «Каждому оповещению присвоен
идентификатор; в 13-runbook.md каждому идентификатору соответствует
плейбук. Соответствие проверяется скриптом в CI: оповещение без плейбука и
плейбук без оповещения — дефект». Определение готовности задачи
(roadmap, раздел 4.1): оповещение по метрике — запись в реестре и плейбук.

Прямое направление — для каждого правила alert в
deploy/monitoring/prometheus/*.rules.yaml:

1.  Имя оповещения — идентификатор реестра (07-slo-catalog.md, раздел 2.3).
2.  Метка severity соответствует уровню реестра: «Критический» — critical,
    «Предупреждение» — warning.
3.  Идентификатору сопоставлен плейбук в таблице 13-runbook.md, раздел 3.1,
    и плейбук с этим номером существует (заголовок «### 4.N …»).
4.  Аннотация runbook правила называет тот же номер плейбука.
5.  Имена оповещений в файлах правил не повторяются.
6.  Оповещение для страницы состояния платформы (R1.7.2): метка
    status_page — outage или degraded, метка incident_severity (если есть)
    — sev1…sev3, и есть аннотация public_summary — текст для клиентов
    (без неё страница показала бы общий текст, а не суть инцидента).

Обратная полнота (R1.7.3; сверка R0.10.6, G4-32):

7.  Каждый идентификатор реестра — правило, кроме оповещений компонентов,
    которых на R0–R1 нет (TARGET_ONLY: реестр описывает целевую систему —
    Kafka, RabbitMQ, OpenBao), и отложенных с указанной
    причиной (DEFERRED). Перечни закрыты: появилось правило — идентификатор
    из перечня убирается, иначе ошибка.
8.  Таблица 13-runbook.md, раздел 3.1, и реестр совпадают: строка на
    каждый идентификатор, лишних нет.
9.  Каждый плейбук раздела 4 — в таблице 3.1: его вызывает оповещение
    либо строка «— (по решению человека)».

Каталог SLO в правилах (R2.6.2):

10. Перечень deploy/monitoring/slo/catalog.yaml (источник slo.rules.yaml)
    и таблица 07-slo-catalog.md, раздел 2.4, совпадают: тот же набор
    показателей slo, у каждого — тот же раздел, вид (события/время), цель и
    оповещение критического уровня.

Использование: python3 scripts/check-alerts.py  (из корня репозитория)
"""
import glob
import os
import re
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SLO = os.path.join(ROOT, "docs/phases/phase-c-reliability-and-security/07-slo-catalog.md")
RUNBOOK = os.path.join(ROOT, "docs/phases/phase-d-development-and-ops/13-runbook.md")
RULES = os.path.join(ROOT, "deploy/monitoring/prometheus/*.rules.yaml")
CATALOG = os.path.join(ROOT, "deploy/monitoring/slo/catalog.yaml")
SLI_KIND = {"события": "events", "время": "time"}

LEVELS = {"Критический": "critical", "Предупреждение": "warning"}

# Оповещения компонентов целевой системы, которых на R0–R1 нет: правило
# появляется вместе с компонентом.
TARGET_ONLY = {
    "AL-CH-SINK-LAG": "отдельный потребитель записи в ClickHouse на Kafka — R2.2 (на R0–R1 запись — подписчик шины, AL-CH-FRESH и AL-DLQ-RATE)",
    "AL-BAO-SEALED": "OpenBao — R2.1.4",
    "AL-KAFKA-DISK": "Kafka — R2.2.1",
    "AL-KAFKA-ISR": "Kafka — R2.2.1",
    "AL-RMQ-QUORUM": "RabbitMQ — R2.4.1",
}

# Оповещения развёрнутых компонентов, источника которых ещё нет, — с
# причиной и тем, кто его добавит: {"AL-…": "причина — задача"}. Сейчас
# таких нет (AL-NOTIF-CHANNEL получил источник в R1.7.3).
DEFERRED: dict[str, str] = {}

HUMAN = "— (по решению человека)"


def section(text, heading):
    """Текст раздела от заголовка heading до следующего заголовка того же или
    более высокого уровня."""
    m = re.search(r"^(#+) " + re.escape(heading) + r".*$", text, re.M)
    if not m:
        return ""
    level = len(m.group(1))
    rest = text[m.end():]
    end = re.search(r"^#{1,%d} " % level, rest, re.M)
    return rest[: end.start()] if end else rest


def check_catalog(slo_text):
    """Пункт 10: перечень показателей в правилах и таблица 07, раздел 2.4."""
    try:
        import yaml
    except ImportError:  # pragma: no cover
        return ["требуется PyYAML: pip install pyyaml"]
    problems = []
    doc = yaml.safe_load(open(CATALOG, encoding="utf-8"))
    catalog = {s["slo"]: s for s in doc.get("slos", [])}
    table = {}
    for m in re.finditer(r"^\| `([a-z0-9-]+)` \| [^|]+ \| (\d+) \| ([^|]+?) \| ([\d,]+) % \| (`AL-[A-Z0-9-]+`|—) \|$",
                         section(slo_text, "2.4 Показатели в правилах скорости расходования"), re.M):
        name, sec, kind, goal, page = m.groups()
        table[name] = (sec, SLI_KIND.get(kind.strip(), kind.strip()), round(float(goal.replace(",", ".")) / 100, 6),
                       page.strip("`") if page != "—" else None)
    if not table:
        problems.append("07-slo-catalog.md: таблица раздела 2.4 не найдена")
    rel = os.path.relpath(CATALOG, ROOT)
    for name in sorted(set(catalog) - set(table)):
        problems.append(f"{rel}: показателя {name} нет в таблице 07-slo-catalog.md, раздел 2.4")
    for name in sorted(set(table) - set(catalog)):
        problems.append(f"07-slo-catalog.md, раздел 2.4: показателя {name} нет в {rel}")
    for name in sorted(set(table) & set(catalog)):
        s = catalog[name]
        want = (str(s["section"]), s["sli"], round(float(s["objective"]), 6), s.get("page"))
        if table[name] != want:
            problems.append(f"{rel}: {name} — раздел, вид, цель или оповещение {want} расходятся с таблицей 07, "
                            f"раздел 2.4: {table[name]}")
    return problems


def main():
    problems = []
    slo = open(SLO, encoding="utf-8").read()
    registry = {name: level.strip() for name, level in re.findall(
        r"^\| `(AL-[A-Z0-9-]+)` \| [^|]+ \| ([^|]+) \|", section(slo, "2.3 Реестр оповещений"), re.M)}
    if not registry:
        problems.append("07-slo-catalog.md: реестр оповещений (раздел 2.3) не найден")

    runbook = open(RUNBOOK, encoding="utf-8").read()
    table = section(runbook, "3.1 Соответствие оповещений плейбукам")
    playbook_of = dict(re.findall(r"^\| `(AL-[A-Z0-9-]+)` \| (\d+\.\d+) ", table, re.M))
    in_table = set(re.findall(r"^\| (?:`AL-[A-Z0-9-]+`|" + re.escape(HUMAN) + r") \| (\d+\.\d+) ", table, re.M))
    playbooks = set(re.findall(r"^### (\d+\.\d+) ", runbook, re.M))

    seen = {}
    files = sorted(glob.glob(RULES))
    if not files:
        problems.append("нет файлов правил deploy/monitoring/prometheus/*.rules.yaml")
    for path in files:
        rel = os.path.relpath(path, ROOT)
        text = open(path, encoding="utf-8").read()
        # Правило alert — строка «- alert: ИМЯ»; метки и аннотации — до
        # следующего правила.
        for m in re.finditer(r"^\s*- alert:\s*(\S+)\s*$", text, re.M):
            name = m.group(1)
            nxt = re.search(r"^\s*- (alert|record):", text[m.end():], re.M)
            body = text[m.end(): m.end() + nxt.start()] if nxt else text[m.end():]
            if name in seen:
                problems.append(f"{rel}: оповещение {name} уже объявлено в {seen[name]}")
            seen[name] = rel
            if name not in registry:
                problems.append(f"{rel}: {name} нет в реестре оповещений 07-slo-catalog.md, раздел 2.3")
                continue
            sev = re.search(r"^\s*severity:\s*(\S+)\s*$", body, re.M)
            want = LEVELS.get(registry[name])
            if not sev or sev.group(1) != want:
                problems.append(f"{rel}: у {name} метка severity не {want} (уровень реестра — {registry[name]})")
            sp = re.search(r"^\s*status_page:\s*(\S+)\s*$", body, re.M)
            if sp:
                if sp.group(1) not in ("outage", "degraded"):
                    problems.append(f"{rel}: у {name} метка status_page не outage и не degraded: {sp.group(1)}")
                isev = re.search(r"^\s*incident_severity:\s*(\S+)\s*$", body, re.M)
                if isev and isev.group(1) not in ("sev1", "sev2", "sev3"):
                    problems.append(f"{rel}: у {name} метка incident_severity не sev1…sev3: {isev.group(1)}")
                if not re.search(r"^\s*public_summary:\s*\S", body, re.M):
                    problems.append(f"{rel}: у {name} со status_page нет аннотации public_summary")
            number = playbook_of.get(name)
            if number is None:
                problems.append(f"{rel}: {name} не сопоставлен плейбук в 13-runbook.md, раздел 3.1")
                continue
            if number not in playbooks:
                problems.append(f"13-runbook.md: плейбука {number} для {name} нет")
            rb = re.search(r"^\s*runbook:\s*(.+)$", body, re.M)
            if not rb or not re.search(r"(?<![\d.])" + re.escape(number) + r"(?![\d])", rb.group(1)):
                problems.append(f"{rel}: у {name} аннотация runbook не называет плейбук {number}")

    # Обратная полнота.
    for name in list(TARGET_ONLY) + list(DEFERRED):
        if name not in registry:
            problems.append(f"check-alerts.py: {name} из перечня исключений нет в реестре")
        if name in seen:
            problems.append(f"{seen[name]}: у {name} появилось правило — уберите его из перечня исключений check-alerts.py")
    for name in sorted(registry):
        if name not in seen and name not in TARGET_ONLY and name not in DEFERRED:
            problems.append(f"{name}: нет правила в deploy/monitoring/prometheus (компонент развёрнут на R0–R1)")
    for name in sorted(set(registry) - set(playbook_of)):
        problems.append(f"13-runbook.md, раздел 3.1: нет строки для {name}")
    for name in sorted(set(playbook_of) - set(registry)):
        problems.append(f"13-runbook.md, раздел 3.1: {name} нет в реестре 07-slo-catalog.md")
    for number in sorted(playbooks - in_table, key=lambda n: [int(x) for x in n.split(".")]):
        problems.append(f"13-runbook.md: плейбука {number} нет в таблице раздела 3.1 (ни оповещения, ни «{HUMAN}»)")

    problems += check_catalog(slo)

    for p in problems:
        print("ОШИБКА:", p)
    print(f"оповещений в правилах: {len(seen)}, в реестре: {len(registry)}, компонентов вне R0–R1: {len(TARGET_ONLY)}, "
          f"отложено: {len(DEFERRED)}, замечаний: {len(problems)}")
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
