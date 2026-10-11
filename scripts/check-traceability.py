#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Проверка трассируемости требований в 03-srs.md.

Что проверяется:

1.  Уникальность идентификаторов BR, FR, NFR, UC.
2.  Согласованность матрицы прямой трассировки (раздел 5.1) со ссылками
    внутри строк самих требований: требование, ссылающееся на BR-N,
    обязано присутствовать в строке BR-N матрицы, и наоборот.
3.  Отсутствие ссылок на несуществующие идентификаторы.
4.  Наличие у каждого FR приоритета MoSCoW и согласованность приоритета
    требования с приоритетом его бизнес-требования: требование уровня
    Must не может выводиться только из бизнес-требований уровня Should
    без явной оговорки в разделе 5.3.
5.  Покрытие вариантов использования: UC, упомянутый в требованиях,
    обязан существовать на диаграмме 03-use-cases.puml, и наоборот.
6.  Наличие хотя бы одной пользовательской истории на каждое
    функциональное требование уровня Must (по 16-roadmap-backlog.md).
7.  Полнота и непротиворечивость раздела 2.2 roadmap («Соответствие
    обязательных требований релизам»): каждое обязательное требование
    отнесено ровно к одному релизу, ничего необязательного там нет, и
    требование не объявлено обязательным на релизе раньше того, в
    котором появляется покрывающая его история.
8.  Наследование приоритета историями: приоритет истории не ниже
    наивысшего приоритета покрываемых ею требований. Требования из
    таблицы «зависящих от необязательной возможности» (раздел 2.2) из
    этой проверки исключены — вместе с возможностью отпадает и их
    предмет.

Нефункциональные требования истории иметь не обязаны (проверка 6
применяется только к FR): свойство системы проверяется тест-кейсом, а не
ценностью для роли. Но если история на такое требование есть, проверки 7
и 8 к ней применяются наравне с остальными.

Скрипт не изменяет документы: он печатает замечания и возвращает
ненулевой код возврата, если они есть. Предназначен для запуска в CI
наравне с check-openapi.py и check-proto.py.

Использование:
    python3 scripts/check-traceability.py
"""

import pathlib
import re
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
SRS = ROOT / "docs/phases/phase-b-requirements-and-contracts/03-srs.md"
BRD = ROOT / "docs/phases/phase-a-business-foundation/02-brd.md"
BACKLOG = ROOT / "docs/phases/phase-f-project-management/16-roadmap-backlog.md"
USECASES = ROOT / "docs/diagrams/03-use-cases.puml"

MOSCOW = {"Must", "Should", "Could", "Won't", "—"}

problems: list[str] = []


def note(msg: str) -> None:
    problems.append(msg)


def read(path: pathlib.Path) -> str:
    if not path.exists():
        note(f"файл не найден: {path.relative_to(ROOT)}")
        return ""
    return path.read_text(encoding="utf-8")


# ---------------------------------------------------------------- разбор

ROW = re.compile(r"^\|\s*(BR-[0-9a-z]+|FR-[0-9a-z]+|NFR-[A-Z]+-[0-9a-z]+)\s*\|(.*)$")


def parse_rows(text: str) -> dict[str, list[str]]:
    """Возвращает {идентификатор: [ячейки строки]} для строк-требований."""
    out: dict[str, list[str]] = {}
    for line in text.split("\n"):
        m = ROW.match(line.strip())
        if not m:
            continue
        ident = m.group(1)
        cells = [c.strip() for c in m.group(2).split("|")]
        if ident in out:
            note(f"повторный идентификатор {ident}")
        out[ident] = cells
    return out


def ids_in(s: str, prefix: str) -> set[str]:
    if prefix == "UC":
        return set(re.findall(r"\bUC_[A-Z0-9_]+", s))
    if prefix == "NFR":
        return set(re.findall(r"\bNFR-[A-Z]+-[0-9a-z]+", s))
    return set(re.findall(rf"\b{prefix}-[0-9]+[a-z]?", s))


srs = read(SRS)
brd = read(BRD)
backlog = read(BACKLOG)
ucs_text = read(USECASES)

# Строки требований берутся только из разделов до матрицы трассируемости:
# в разделах 5.2 и 5.3 те же идентификаторы упоминаются повторно, и без
# отсечения они выглядели бы как дубликаты.
srs_head = srs.split("## 5. Матрица трассируемости")[0]
srs_rows = parse_rows(srs_head)
brd_rows = parse_rows(brd)

frs = {k: v for k, v in srs_rows.items() if k.startswith("FR-")}
nfrs = {k: v for k, v in srs_rows.items() if k.startswith("NFR-")}
brs = {k: v for k, v in brd_rows.items() if k.startswith("BR-")}

# Отменённые требования: в первой ячейке стоит пометка об удалении.
retired = {k for k, v in frs.items() if v and v[0].startswith("*Удалено.")}

print(f"BR: {len(brs)}, FR: {len(frs)} (отменено {len(retired)}), NFR: {len(nfrs)}")

# ------------------------------------------------ 1. матрица раздела 5.1

matrix_block = ""
m = re.search(r"### 5\.1 .*?\n(.*?)\n### 5\.2", srs, re.S)
if m:
    matrix_block = m.group(1)
else:
    note("раздел 5.1 (прямая трассировка) не найден")

matrix: dict[str, tuple[set[str], set[str]]] = {}
for line in matrix_block.split("\n"):
    line = line.strip()
    if not line.startswith("| BR-"):
        continue
    cells = [c.strip() for c in line.strip("|").split("|")]
    if len(cells) < 3:
        note(f"строка матрицы 5.1 короче трёх колонок: {line[:60]}")
        continue
    br = re.match(r"(BR-[0-9]+[a-z]?)", cells[0])
    if not br:
        continue
    matrix[br.group(1)] = (
        ids_in(cells[1], "FR") | ids_in(cells[1], "NFR"),
        ids_in(cells[2], "UC"),
    )

# Ссылки «снизу вверх»: какие BR упоминает каждое требование.
declared: dict[str, set[str]] = {}
for ident, cells in list(frs.items()) + list(nfrs.items()):
    if ident in retired:
        continue
    joined = " | ".join(cells)
    declared[ident] = ids_in(joined, "BR")

# Сверка в обе стороны.
for ident, brs_of in declared.items():
    for br in brs_of:
        if br not in brs:
            note(f"{ident} ссылается на несуществующее {br}")
            continue
        if br not in matrix:
            note(f"{br} упомянут в {ident}, но строки {br} нет в матрице 5.1")
        elif ident not in matrix[br][0]:
            note(f"{ident} ссылается на {br}, но в строке {br} матрицы 5.1 его нет")

for br, (reqs, _) in matrix.items():
    if br not in brs:
        note(f"матрица 5.1 содержит {br}, которого нет в 02-brd.md")
    for req in reqs:
        if req in retired:
            note(f"матрица 5.1: {br} ссылается на отменённое {req}")
            continue
        if req not in frs and req not in nfrs:
            note(f"матрица 5.1: {br} ссылается на несуществующее {req}")
        elif br not in declared.get(req, set()):
            note(f"матрица 5.1: {br} → {req}, но {req} на {br} не ссылается")

# ----------------------------------------------------- 2. приоритеты

def priority_of(cells: list[str]) -> str:
    """Приоритет MoSCoW из последней подходящей ячейки строки.

    Допускается уточнение в скобках: «Must (с R2)» — то же Must с
    указанием релиза, с которого требование вступает в силу.
    """
    for c in reversed(cells):
        c = re.sub(r"\s*\(.*?\)\s*$", "", c.strip().strip("*")).strip()
        if c in MOSCOW:
            return c
    return ""


br_prio = {k: priority_of(v) for k, v in brs.items()}
for ident, cells in frs.items():
    if ident in retired:
        continue
    p = priority_of(cells)
    if not p:
        note(f"{ident}: приоритет MoSCoW не указан либо не распознан")
        continue
    if p != "Must":
        continue
    parents = declared.get(ident, set())
    if parents and all(br_prio.get(b, "") not in ("Must", "") for b in parents):
        note(
            f"{ident} — Must, но все его бизнес-требования "
            f"({', '.join(sorted(parents))}) ниже Must: нужна оговорка в 5.3"
        )

missing_nfr_prio = [k for k, v in nfrs.items() if not priority_of(v)]
if missing_nfr_prio:
    note(
        "у нефункциональных требований не указан приоритет: "
        + ", ".join(sorted(missing_nfr_prio)[:8])
        + (" …" if len(missing_nfr_prio) > 8 else "")
    )

# ------------------------------------------- 3. варианты использования

uc_declared = set(re.findall(r"as\s+(UC_[A-Z0-9_]+)", ucs_text))
uc_referenced: set[str] = set()
for cells in list(frs.values()) + list(nfrs.values()):
    uc_referenced |= ids_in(" | ".join(cells), "UC")
# Матрица 5.1 сопоставляет варианты использования бизнес-требованиям —
# это такая же трассировка, как ссылка из строки требования.
for _, ucs in matrix.values():
    uc_referenced |= ucs

for uc in sorted(uc_referenced - uc_declared):
    note(f"{uc} упомянут в требованиях, но отсутствует на 03-use-cases.puml")
for uc in sorted(uc_declared - uc_referenced):
    note(f"{uc} есть на диаграмме, но ни одно требование на него не ссылается")

# ---------------------------------------------- 4. покрытие историями

# Истории разбираются по колонкам: трассировка берётся из колонки
# «Трассировка», а не из всей строки. Иначе идентификатор, упомянутый в
# тексте критерия приёмки («предел площадок проверяется с R1, FR-53»),
# считался бы покрытием, которым он не является.
story_lines = [l for l in backlog.split("\n") if l.strip().startswith("| US-")]

stories: dict[str, tuple[set[str], str, str]] = {}
for line in story_lines:
    cells = [c.strip() for c in line.strip().strip("|").split("|")]
    if len(cells) < 6:
        note(f"история без колонок приоритета и релиза: {cells[0] if cells else line[:40]}")
        continue
    sid = cells[0]
    if sid in stories:
        note(f"повторный идентификатор истории {sid}")
    trace = ids_in(cells[3], "FR") | ids_in(cells[3], "NFR")
    if not trace:
        note(f"{sid}: нет трассировки к требованию")
    stories[sid] = (trace, cells[4], cells[5])

story_reqs: set[str] = set()
for trace, _, _ in stories.values():
    story_reqs |= trace

must_frs = {k for k, v in frs.items() if k not in retired and priority_of(v) == "Must"}
uncovered = sorted(must_frs - story_reqs)
if uncovered:
    note(
        f"функциональные требования уровня Must без пользовательской истории "
        f"({len(uncovered)}): " + ", ".join(uncovered)
    )

# ------------------------------- 5. раздел 2.2 roadmap: релиз мандата

RELEASES = ["R0", "R1", "R2", "R3"]
all_reqs = {**frs, **nfrs}
must_all = {k for k, v in all_reqs.items() if k not in retired and priority_of(v) == "Must"}

m = re.search(r"## 2\.2 (.*?)\n## 2\.3", backlog, re.S)
sec22 = m.group(1) if m else ""
if not sec22:
    note("раздел 2.2 roadmap (соответствие требований релизам) не найден")

mandate: dict[str, str] = {}        # требование → релиз, в котором оно обязательно
conditional: dict[str, str] = {}    # требование → релиз применимости
for line in sec22.split("\n"):
    line = line.strip()
    if not line.startswith("|"):
        continue
    cells = [c.strip() for c in line.strip("|").split("|")]
    head = cells[0]
    rel = re.match(r"\*\*(R[0-3])\*\*$", head)
    if rel and len(cells) > 1:
        for req in ids_in(cells[1], "FR") | ids_in(cells[1], "NFR"):
            if req in mandate or req in conditional:
                note(f"раздел 2.2: {req} указан более одного раза")
            mandate[req] = rel.group(1)
        continue
    # Таблица требований, зависящих от необязательной возможности:
    # «| FR-30a (…) | условие | R1 (US-604) |».
    if len(cells) >= 3 and re.match(r"(FR|NFR)-", head):
        req = sorted(ids_in(head, "FR") | ids_in(head, "NFR"))
        rel_m = re.search(r"\bR([0-3])\b", cells[2])
        if not req or not rel_m:
            continue
        if req[0] in mandate or req[0] in conditional:
            note(f"раздел 2.2: {req[0]} указан более одного раза")
        conditional[req[0]] = f"R{rel_m.group(1)}"
        for dep in ids_in(cells[1], "FR") | ids_in(cells[1], "NFR"):
            if dep not in all_reqs:
                note(f"раздел 2.2: условие для {req[0]} ссылается на несуществующее {dep}")

listed = set(mandate) | set(conditional)
for req in sorted(must_all - listed, key=lambda s: (s[:3], s)):
    note(f"{req} — Must, но не отнесён ни к одному релизу в разделе 2.2 roadmap")
for req in sorted(listed):
    if req in retired:
        note(f"раздел 2.2: {req} отменён в SRS")
    elif req not in all_reqs:
        note(f"раздел 2.2: {req} отсутствует в 03-srs.md")
    elif req not in must_all:
        note(
            f"раздел 2.2: {req} объявлен обязательным, но в SRS его приоритет — "
            f"{priority_of(all_reqs[req]) or 'не указан'}"
        )

# Релиз мандата не может быть раньше релиза покрывающей истории:
# иначе требование обязательно там, где его нечем выполнить.
earliest: dict[str, tuple[str, str]] = {}
for sid, (trace, _, rel) in stories.items():
    if rel not in RELEASES:
        note(f"{sid}: нераспознанный релиз «{rel}»")
        continue
    for req in trace:
        if req not in earliest or RELEASES.index(rel) < RELEASES.index(earliest[req][0]):
            earliest[req] = (rel, sid)

for req, rel in sorted(mandate.items()):
    got = earliest.get(req)
    if got and RELEASES.index(got[0]) > RELEASES.index(rel):
        note(
            f"{req} обязателен на {rel} (раздел 2.2), но первая покрывающая "
            f"история {got[1]} отнесена к {got[0]}"
        )
for req, rel in sorted(conditional.items()):
    got = earliest.get(req)
    if not got:
        note(f"{req} указан как зависящий от возможности, но истории на него нет")
    elif RELEASES.index(got[0]) > RELEASES.index(rel):
        note(
            f"{req} применим с {rel} (раздел 2.2), но первая покрывающая "
            f"история {got[1]} отнесена к {got[0]}"
        )

# ------------------------------- 6. наследование приоритета историями

RANK = {"Won't": 0, "—": 0, "Could": 1, "Should": 2, "Must": 3}
for sid, (trace, prio, rel) in sorted(stories.items()):
    if prio not in RANK:
        note(f"{sid}: нераспознанный приоритет «{prio}»")
        continue
    for req in sorted(trace):
        if req in conditional:
            continue
        if req not in all_reqs:
            note(f"{sid}: ссылка на несуществующее требование {req}")
            continue
        if req in retired:
            note(f"{sid}: ссылка на отменённое требование {req}")
            continue
        rp = priority_of(all_reqs[req])
        if RANK.get(rp, 0) > RANK[prio]:
            note(
                f"{sid} имеет приоритет {prio}, но покрывает {req} с приоритетом "
                f"{rp}: обязательное требование не может зависеть от истории, "
                f"которую допустимо не делать"
            )

# --------------------------------------------------------------- вывод

print(f"вариантов использования: {len(uc_declared)}, историй: {len(story_lines)}")
print(f"обязательных требований в разделе 2.2 roadmap: {len(mandate)} "
      f"+ {len(conditional)} зависящих от необязательной возможности")
if problems:
    print(f"\nзамечаний: {len(problems)}")
    for p in problems:
        print(f"  - {p}")
    sys.exit(1)
print("замечаний нет")
