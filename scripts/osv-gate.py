#!/usr/bin/env python3
"""Порог блокировки для отчёта osv-scanner (шаг 7 конвейера).

osv-scanner завершается ошибкой при любой найденной уязвимости, тогда
как 10-test-strategy.md, раздел 8, требует блокировать слияние при
уровне «высокий» и выше. Скрипт читает JSON-отчёт и возвращает 1, если
есть уязвимость с оценкой CVSS не ниже порога (по умолчанию 7.0 — нижняя
граница уровня High в CVSS v3/v4).

Уязвимости без оценки (поле max_severity пустое — так бывает у части
записей базы Go) выводятся предупреждением и слияние не блокируют:
утверждать, что они высокого уровня, нет оснований. Достижимые из кода
уязвимости любого уровня, в том числе без оценки, блокирует govulncheck
в том же шаге — он смотрит на граф вызовов, а не на go.mod.

Использование:
    osv-scanner scan source --format json -r . > osv.json
    python3 scripts/osv-gate.py osv.json [--threshold 7.0]
"""

import argparse
import json
import sys


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("report", help="JSON-отчёт osv-scanner (--format json)")
    parser.add_argument("--threshold", type=float, default=7.0,
                        help="минимальная блокирующая оценка CVSS")
    args = parser.parse_args()

    try:
        with open(args.report, encoding="utf-8") as f:
            report = json.load(f)
    except (OSError, ValueError) as exc:
        print(f"не удалось прочитать отчёт {args.report}: {exc}", file=sys.stderr)
        return 2

    blocking, unscored, other = [], [], []
    for result in report.get("results") or []:
        for pkg in result.get("packages") or []:
            name = pkg["package"]["name"]
            version = pkg["package"].get("version", "")
            for group in pkg.get("groups") or []:
                ids = ", ".join(group.get("ids") or [])
                raw = (group.get("max_severity") or "").strip()
                line = f"{name}@{version}: {ids}"
                if not raw:
                    unscored.append(line + " (оценки нет)")
                    continue
                try:
                    score = float(raw)
                except ValueError:
                    unscored.append(f"{line} (оценка {raw!r} не разобрана)")
                    continue
                if score >= args.threshold:
                    blocking.append(f"{line} (CVSS {score})")
                else:
                    other.append(f"{line} (CVSS {score})")

    for line in other:
        print(f"ниже порога: {line}")
    for line in unscored:
        print(f"предупреждение: {line}")
    if blocking:
        print(f"уязвимости с оценкой CVSS >= {args.threshold}:", file=sys.stderr)
        for line in blocking:
            print(f"  {line}", file=sys.stderr)
        return 1
    print(f"osv-scanner: уязвимостей с оценкой CVSS >= {args.threshold} нет")
    return 0


if __name__ == "__main__":
    sys.exit(main())
