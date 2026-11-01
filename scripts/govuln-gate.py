#!/usr/bin/env python3
"""govulncheck с принятыми рисками (шаг 7 конвейера).

Голый govulncheck падает на любой достижимой уязвимости, и исключить
находку нельзя: у него нет списка принятых рисков. Скрипт запускает
``govulncheck -format json`` и блокирует всё достижимое, кроме записей
[[IgnoredVulns]] из osv-scanner.toml с причиной и неистёкшим сроком: тот же
список и те же сроки, что у osv-scanner. Просроченная запись снова блокирует.

Красным заканчивается и всё, что не даёт ответа: ошибка govulncheck, пустой
или оборванный вывод, разбор конфигурации. Зелёный — только полный отчёт.

Формат JSON в режиме -format json: поток объектов; govulncheck завершается
с кодом 0 и при находках, поэтому решает разбор. Находка достижима, если
первый кадр её следа назван функцией (без функции — уязвимость только в
пакете или модуле, вызова нет).

Код возврата: 0 — чисто, 1 — достижимые находки, 2 — проверка не состоялась.

Использование:
    python3 scripts/govuln-gate.py [--config osv-scanner.toml] [--govulncheck PATH] [пакеты]
"""

import argparse
import datetime
import json
import os
import re
import subprocess
import sys


class GateError(Exception):
    """Проверка не состоялась: зелёного ответа быть не может."""


def load_ignored(path):
    """Записи [[IgnoredVulns]]: {id: {"until": date, "reason": str}}.

    На хосте Python 3.9 без tomllib. Разбирается только то, что есть в
    файле; незнакомая строка — ошибка, а не молчаливый пропуск записи.
    """
    try:
        with open(path, encoding="utf-8") as f:
            lines = f.read().splitlines()
    except OSError as exc:
        raise GateError(f"не удалось прочитать {path}: {exc}") from exc

    entries, current = [], None
    for number, raw in enumerate(lines, 1):
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        if line == "[[IgnoredVulns]]":
            current = {}
            entries.append(current)
            continue
        match = re.fullmatch(r'(id|reason)\s*=\s*"((?:[^"\\]|\\.)*)"', line)
        if match and current is not None:
            current[match[1]] = match[2]
            continue
        match = re.fullmatch(r"ignoreUntil\s*=\s*(\d{4}-\d{2}-\d{2})", line)
        if match and current is not None:
            try:
                current["until"] = datetime.date.fromisoformat(match[1])
            except ValueError as exc:
                raise GateError(f"{path}:{number}: {exc}") from exc
            continue
        raise GateError(f"{path}:{number}: строка не разобрана: {raw}")

    ignored = {}
    for entry in entries:
        if "id" not in entry:
            raise GateError(f"{path}: запись без id")
        ignored[entry["id"]] = entry
    return ignored


def run_govulncheck(binary, packages):
    """Вывод govulncheck; ненулевой код и пустой вывод — GateError."""
    command = [binary, "-format", "json", *packages]
    try:
        done = subprocess.run(command, capture_output=True, text=True, check=False)
    except OSError as exc:
        raise GateError(f"не удалось запустить {binary}: {exc}") from exc
    if done.returncode != 0:
        raise GateError(f"govulncheck завершился с кодом {done.returncode}:\n{done.stderr.strip()}")
    return done.stdout


def parse_stream(text):
    """Объекты потока; поток без начала и конца отчёта — GateError."""
    decoder = json.JSONDecoder()
    items, position = [], 0
    while True:
        while position < len(text) and text[position].isspace():
            position += 1
        if position >= len(text):
            break
        try:
            item, position = decoder.raw_decode(text, position)
        except ValueError as exc:
            raise GateError(f"вывод govulncheck не разобран: {exc}") from exc
        items.append(item)
    if not any(isinstance(i, dict) and "config" in i for i in items):
        raise GateError("в выводе govulncheck нет отчёта: нет сообщения config")
    if not any(isinstance(i, dict) and "SBOM" in i for i in items):
        raise GateError("в выводе govulncheck нет отчёта: нет сообщения SBOM")
    return items


def reachable(items):
    """Идентификаторы достижимых находок и их псевдонимы."""
    aliases, found = {}, {}
    for item in items:
        if "osv" in item:
            osv = item["osv"]
            aliases[osv["id"]] = osv.get("aliases") or []
        if "finding" in item:
            finding = item["finding"]
            trace = finding.get("trace") or []
            if trace and trace[0].get("function"):
                found.setdefault(finding["osv"], trace[0])
    return {key: (aliases.get(key, []), frame) for key, (frame) in found.items()}


def accepted(key, names, ignored, today):
    """Запись риска по идентификатору или псевдониму; срок — как у osv-scanner."""
    for name in [key, *names]:
        entry = ignored.get(name)
        if entry is None:
            continue
        until, reason = entry.get("until"), entry.get("reason")
        if until is None or not reason:
            return None, f"запись {name} без срока или причины"
        if today >= until:
            return None, f"срок записи {name} истёк {until}"
        return entry, None
    return None, None


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--config", default="osv-scanner.toml")
    parser.add_argument("--govulncheck", default=os.environ.get("GOVULNCHECK", "govulncheck"))
    parser.add_argument("--today", type=datetime.date.fromisoformat, default=datetime.date.today())
    parser.add_argument("packages", nargs="*", default=["./..."])
    args = parser.parse_args()

    try:
        ignored = load_ignored(args.config)
        items = parse_stream(run_govulncheck(args.govulncheck, args.packages))
    except GateError as exc:
        print(f"govulncheck: проверка не состоялась: {exc}", file=sys.stderr)
        return 2

    blocking = []
    for key, (names, frame) in sorted(reachable(items).items()):
        entry, problem = accepted(key, names, ignored, args.today)
        where = f"{frame.get('module')}@{frame.get('version')}"
        if entry:
            print(f"принятый риск до {entry['until']}: {key} ({where}): {entry['reason']}")
        else:
            blocking.append(f"{key} ({where})" + (f": {problem}" if problem else ""))
    if blocking:
        print("govulncheck: достижимые уязвимости:", file=sys.stderr)
        for line in blocking:
            print(f"  {line}", file=sys.stderr)
        return 1
    print("govulncheck: достижимых уязвимостей вне принятых рисков нет")
    return 0


if __name__ == "__main__":
    sys.exit(main())
