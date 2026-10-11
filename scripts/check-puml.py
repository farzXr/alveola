#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Структурная проверка диаграмм PlantUML без самого PlantUML.

Зачем. Полная проверка синтаксиса выполняется `plantuml -checkonly`
(scripts/render-diagrams.sh --check), но она требует Java и самого
PlantUML. Этот скрипт проверяет то, что не требует ни того, ни другого, и
ловит основную массу ошибок, возникающих при правке диаграмм вручную:

1.  парность `@startuml` / `@enduml`;
2.  баланс фигурных скобок (пропущенная скоба — самая частая ошибка при
    правке тела класса);
3.  парность `note` / `end note` и `package`/`}`;
4.  НЕПАРНАЯ скобка внутри тела класса: парные скобки в тексте
    описания безвредны, а непарная открывает вложенный блок и ломает
    всё до конца файла (именно так была сломана 10f/01);
5.  ссылки на неопределённые элементы в строках связей — по именам,
    объявленным через `as` либо как `class X`/`interface X`/`enum X`.
    Такие ссылки не ломают отрисовку (PlantUML создаёт пустой блок), но
    почти всегда означают переименование, не доведённое до строк связей;
6.  подключение C4-макросов в файлах, где они используются.

Замечания делятся на ошибки (ломают отрисовку) и предупреждения
(отрисовка проходит, но результат не тот, что задуман). Код возврата
ненулевой только при ошибках: предупреждения печатаются и не блокируют
сборку, иначе законные ссылки на элементы соседних файлов пришлось бы
объявлять исключениями.

Проверка заведомо неполная: она не заменяет `plantuml -checkonly`, а
даёт быструю обратную связь там, где PlantUML не установлен.

Использование:
    python3 scripts/check-puml.py [путь ...]
"""

import pathlib
import re
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent

DECL = re.compile(
    r"^\s*(?:abstract\s+)?(?:class|interface|enum|entity|component|package|usecase|actor|state|participant|database|queue|rectangle|node)\b[^\n]*?"
    r'(?:\bas\s+([A-Za-z_][\w]*)|"(?:[^"]*)"\s*$|\s([A-Za-z_][\w]*)\s*(?:<<[^>]*>>)?\s*\{?\s*$)'
)
DECL_AS = re.compile(r"\bas\s+([A-Za-z_][\w]*)")
C4_ELEM = re.compile(
    r"^\s*(?:Container|Component|System|Person|ContainerDb|ComponentDb|SystemDb|Container_Ext|Component_Ext|System_Ext|Person_Ext|ContainerDb_Ext|ContainerQueue|ContainerQueue_Ext|Boundary|Container_Boundary|System_Boundary|Enterprise_Boundary)\w*\(\s*([A-Za-z_][\w]*)"
)
REL = re.compile(r"^\s*([A-Za-z_][\w]*)\s*(?:<\|--|\*--|o--|\.\.\|>|\.\.>|-->|--|\.\.|<--)\s*(?:\"[^\"]*\"\s*)?([A-Za-z_][\w]*)")
C4_REL = re.compile(r"^\s*(?:Rel|BiRel|Rel_[A-Za-z]+|UpdateRelStyle|UpdateElementStyle)\w*\(\s*([A-Za-z_][\w]*)\s*,\s*([A-Za-z_][\w]*)")

STRING = re.compile(r'"[^"]*"')

errors: list[str] = []
warnings: list[str] = []


def note(path: pathlib.Path, line_no: int, msg: str) -> None:
    errors.append(f"{path.relative_to(ROOT)}:{line_no}: {msg}")


def warn(path: pathlib.Path, line_no: int, msg: str) -> None:
    warnings.append(f"{path.relative_to(ROOT)}:{line_no}: {msg}")


def check(path: pathlib.Path) -> None:
    lines = path.read_text(encoding="utf-8").split("\n")

    starts = sum(1 for l in lines if l.strip().startswith("@startuml"))
    ends = sum(1 for l in lines if l.strip().startswith("@enduml"))
    if starts != 1 or ends != 1:
        note(path, 1, f"@startuml/@enduml: {starts}/{ends}, ожидается 1/1")

    depth = 0
    in_note = False
    note_start = 0
    declared: set[str] = set()
    used: list[tuple[int, str]] = []
    uses_c4 = False
    includes_c4 = False

    for i, raw in enumerate(lines, start=1):
        line = raw.rstrip()
        s = line.strip()

        if s.startswith("'") or not s:
            continue
        if s.startswith("!include") and "C4" in s:
            includes_c4 = True
        if C4_ELEM.match(line) or C4_REL.match(line) or s.startswith("LAYOUT_"):
            uses_c4 = True

        # Многострочные примечания: внутри них синтаксис произвольный.
        if re.match(r"^(note|legend)\b", s) and not re.search(r"\bend\s*(note|legend)\b", s):
            if ":" not in s.split("\n")[0][:40] or s.endswith(("left", "right", "top", "bottom")) or re.match(r"^note\s+as\b", s):
                in_note = True
                note_start = i
                continue
        if in_note:
            if re.match(r"^end\s*(note|legend)\b", s):
                in_note = False
            continue

        # Скобки внутри строковых литералов к структуре диаграммы не
        # относятся: там они часть текста («/organizations/{orgId}/…»),
        # и именно так они встречаются в описаниях компонентов C4.
        effective = STRING.sub('""', s)
        opens = effective.count("{")
        closes = effective.count("}")

        # Блок открывает только скобка В КОНЦЕ строки. Скобка в середине
        # строки внутри тела элемента — часть текста атрибута
        # («device:{id} → {status, last_seen}»), и PlantUML её так и
        # трактует. Флажок ставится лишь на непарную скобку в конце
        # строки, которая не является объявлением: именно она открывает
        # блок молча и ломает всё до конца файла.
        opens_block = effective.rstrip().endswith("{") and opens > closes
        if (
            depth > 0
            and opens_block
            and not re.match(
                r"^(package|class|interface|enum|state|rectangle|node|together)\b", s
            )
        ):
            note(
                path,
                i,
                "непарная фигурная скобка в конце строки внутри тела "
                "элемента: PlantUML откроет вложенный блок",
            )

        # Для подсчёта глубины учитываются только скобки, открывающие и
        # закрывающие блок: скобки в тексте атрибута парны внутри
        # описания, но могут быть разнесены по строкам.
        if opens_block:
            depth += 1
        if closes > opens and effective.lstrip().startswith("}"):
            depth -= closes - opens
        if depth < 0:
            note(path, i, "лишняя закрывающая скобка")
            depth = 0

        m = DECL_AS.search(line)
        if m and not s.startswith("!"):
            declared.add(m.group(1))
        m2 = re.match(
            r"^\s*(?:abstract\s+)?(class|interface|enum|entity|state|usecase|actor|participant|database|queue)\s+([A-Za-z_][\w]*)",
            line,
        )
        if m2:
            declared.add(m2.group(2))
        m3 = C4_ELEM.match(line)
        if m3:
            declared.add(m3.group(1))

        for rx in (REL, C4_REL):
            mr = rx.match(line)
            if mr:
                used.append((i, mr.group(1)))
                used.append((i, mr.group(2)))
                break

    if in_note:
        note(path, note_start, "примечание не закрыто (end note)")
    if depth != 0:
        note(path, len(lines), f"баланс фигурных скобок нарушен: {depth:+d}")
    if uses_c4 and not includes_c4:
        note(path, 1, "используются C4-макросы, но нет !include <C4/…>")

    # Ссылки на необъявленные элементы проверяются только там, где
    # объявления вообще распознаны: иначе шум на нестандартных
    # диаграммах перекрыл бы полезные замечания.
    if declared:
        known = declared | {"H", "SM", "HS", "OT", "KGO", "PROP", "CH", "RIVER", "TBL"}
        for line_no, name in used:
            if name not in known and not name.startswith(("skin", "hide", "show")):
                warn(
                    path,
                    line_no,
                    f"связь ссылается на элемент {name}, не объявленный в этом файле",
                )


def main() -> int:
    if len(sys.argv) > 1:
        targets = [pathlib.Path(a).resolve() for a in sys.argv[1:]]
    else:
        targets = sorted((ROOT / "docs/diagrams").rglob("*.puml"))

    files = [t for t in targets if t.is_file()]
    for f in files:
        check(f)

    print(f"диаграмм проверено: {len(files)}")
    if warnings:
        print(f"предупреждений: {len(warnings)}")
        for w in warnings:
            print(f"  ? {w}")
    if errors:
        print(f"ошибок: {len(errors)}")
        for e in errors:
            print(f"  - {e}")
        return 1
    if not warnings:
        print("замечаний нет")
    return 0


if __name__ == "__main__":
    sys.exit(main())
