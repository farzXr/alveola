#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Сверка оповещений Prometheus с реестром оповещений и плейбуками.

07-slo-catalog.md, раздел 2.3: «Каждому оповещению присвоен
идентификатор; в 13-runbook.md каждому идентификатору соответствует
плейбук. Соответствие проверяется скриптом в CI: оповещение без плейбука и
плейбук без оповещения — дефект». Определение готовности задачи
(roadmap, раздел 4.1): оповещение по метрике — запись в реестре и плейбук.

Что проверяется для каждого правила alert в deploy/monitoring/prometheus/
*.rules.yaml:

1.  Имя оповещения — идентификатор реестра (07-slo-catalog.md, раздел 2.3).
2.  Идентификатору сопоставлен плейбук в таблице 13-runbook.md, раздел 3.1,
    и плейбук с этим номером существует (заголовок «### 4.N …»).
3.  Аннотация runbook правила называет тот же номер плейбука.
4.  Имена оповещений в файлах правил не повторяются.
5.  Оповещение для страницы состояния платформы (R1.7.2): метка
    status_page — outage или degraded, метка incident_severity (если есть)
    — sev1…sev3, и есть аннотация public_summary — текст для клиентов
    (без неё страница показала бы общий текст, а не суть инцидента).

Обратная полнота (каждому идентификатору реестра — правило) не
проверяется: реестр описывает целевую систему (Kafka, RabbitMQ, OpenBao),
а правила появляются вместе с компонентами по релизам (R1.7.3 — все
оповещения R0–R1).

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


def main():
    problems = []
    slo = open(SLO, encoding="utf-8").read()
    registry = set(re.findall(r"^\| `(AL-[A-Z0-9-]+)` \|", section(slo, "2.3 Реестр оповещений"), re.M))
    if not registry:
        problems.append("07-slo-catalog.md: реестр оповещений (раздел 2.3) не найден")

    runbook = open(RUNBOOK, encoding="utf-8").read()
    playbook_of = {}
    for alert, number in re.findall(r"^\| `(AL-[A-Z0-9-]+)` \| (\d+\.\d+) ", section(runbook, "3.1 Соответствие оповещений плейбукам"), re.M):
        playbook_of[alert] = number
    playbooks = set(re.findall(r"^### (\d+\.\d+) ", runbook, re.M))

    seen = {}
    files = sorted(glob.glob(RULES))
    if not files:
        problems.append("нет файлов правил deploy/monitoring/prometheus/*.rules.yaml")
    for path in files:
        rel = os.path.relpath(path, ROOT)
        text = open(path, encoding="utf-8").read()
        # Правило alert — строка «- alert: ИМЯ»; аннотация runbook — первая
        # строка «runbook:» после неё и до следующего правила.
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
            number = playbook_of.get(name)
            if number is None:
                problems.append(f"{rel}: {name} не сопоставлен плейбук в 13-runbook.md, раздел 3.1")
                continue
            if number not in playbooks:
                problems.append(f"13-runbook.md: плейбука {number} для {name} нет")
            sp = re.search(r"^\s*status_page:\s*(\S+)\s*$", body, re.M)
            if sp:
                if sp.group(1) not in ("outage", "degraded"):
                    problems.append(f"{rel}: у {name} метка status_page не outage и не degraded: {sp.group(1)}")
                sev = re.search(r"^\s*incident_severity:\s*(\S+)\s*$", body, re.M)
                if sev and sev.group(1) not in ("sev1", "sev2", "sev3"):
                    problems.append(f"{rel}: у {name} метка incident_severity не sev1…sev3: {sev.group(1)}")
                if not re.search(r"^\s*public_summary:\s*\S", body, re.M):
                    problems.append(f"{rel}: у {name} со status_page нет аннотации public_summary")
            rb = re.search(r"^\s*runbook:\s*(.+)$", body, re.M)
            if not rb or not re.search(r"(?<![\d.])" + re.escape(number) + r"(?![\d])", rb.group(1)):
                problems.append(f"{rel}: у {name} аннотация runbook не называет плейбук {number}")

    for p in problems:
        print("ОШИБКА:", p)
    print(f"оповещений в правилах: {len(seen)}, в реестре: {len(registry)}, замечаний: {len(problems)}")
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
