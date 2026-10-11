# -*- coding: utf-8 -*-
"""Проверка контрактов gRPC без protoc: баланс скобок, разрешимость
ссылок на типы, наличие импортов, уникальность номеров полей и
непересечение их с reserved, префиксы значений перечислений и нулевое
первое значение, уникальность пар Request/Response у каждого метода.

Запускается в CI до buf: buf проверяет стиль и совместимость, а этот
скрипт даёт быструю проверку без установки buf и покрывает правила,
существенные для этого проекта (reserved у удалённых номеров, единый
общий пакет перечислений).
"""
import re, pathlib, collections, sys

ROOT = pathlib.Path(__file__).resolve().parents[1] / (
    "docs/phases/phase-b-requirements-and-contracts/proto")
files = sorted(ROOT.rglob("*.proto"))
declared = {}   # fqn -> file
pkgs = {}
errors = []

for f in files:
    t = f.read_text(encoding="utf-8")
    if t.count("{") != t.count("}"):
        errors.append(f"{f.relative_to(ROOT)}: несбалансированные скобки {t.count('{')} / {t.count('}')}")
    pkg = re.search(r"^package ([\w.]+);", t, re.M).group(1)
    pkgs[f] = pkg
    for m in re.finditer(r"^(message|enum) (\w+)", t, re.M):
        declared[f"{pkg}.{m.group(2)}"] = f
    # вложенные — не используются в этих файлах

for f in files:
    t = f.read_text(encoding="utf-8")
    pkg = pkgs[f]
    body = re.sub(r"//[^\n]*", "", t)
    # номера полей внутри каждого message
    for m in re.finditer(r"^message (\w+) \{(.*?)^\}", body, re.S | re.M):
        name, inner = m.group(1), m.group(2)
        nums = [int(x) for x in re.findall(r"=\s*(\d+)\s*;", inner)]
        res = set()
        for r in re.findall(r"reserved ([0-9,\s]+|\d+ to \d+);", inner):
            for part in r.split(","):
                part = part.strip()
                if " to " in part:
                    a, b = part.split(" to ")
                    res.update(range(int(a), int(b) + 1))
                elif part.isdigit():
                    res.add(int(part))
        dup = [n for n, c in collections.Counter(nums).items() if c > 1]
        if dup:
            errors.append(f"{f.relative_to(ROOT)}: {name}: повтор номеров полей {sorted(dup)}")
        clash = sorted(set(nums) & res)
        if clash:
            errors.append(f"{f.relative_to(ROOT)}: {name}: номер в reserved и в поле одновременно {clash}")
    # значения перечислений: префикс
    for m in re.finditer(r"^enum (\w+) \{(.*?)^\}", body, re.S | re.M):
        name, inner = m.group(1), m.group(2)
        prefix = re.sub(r"(?<!^)(?=[A-Z])", "_", name).upper() + "_"
        for v in re.findall(r"^\s*([A-Z][A-Z0-9_]*)\s*=", inner, re.M):
            if not v.startswith(prefix):
                errors.append(f"{f.relative_to(ROOT)}: enum {name}: значение {v} без префикса {prefix}")
        nums = [int(x) for x in re.findall(r"=\s*(\d+)\s*;", inner)]
        if nums and nums[0] != 0:
            errors.append(f"{f.relative_to(ROOT)}: enum {name}: первое значение не 0")
    # ссылки на типы
    for ref in set(re.findall(r"\balveola\.(\w+)\.v1\.(\w+)\b", body)):
        fqn = f"alveola.{ref[0]}.v1.{ref[1]}"
        if fqn not in declared:
            errors.append(f"{f.relative_to(ROOT)}: ссылка на необъявленный тип {fqn}")
    # rpc: уникальность типов
    seen = {}
    for m in re.finditer(r"rpc (\w+)\((?:stream )?(\w+)\) returns \((?:stream )?(\w+)\)", body):
        rpc, req, resp = m.groups()
        if req != rpc + "Request":
            errors.append(f"{f.relative_to(ROOT)}: rpc {rpc}: запрос называется {req}, ожидается {rpc}Request")
        if resp != rpc + "Response":
            errors.append(f"{f.relative_to(ROOT)}: rpc {rpc}: ответ называется {resp}, ожидается {rpc}Response")
        for x in (req, resp):
            if x in seen and seen[x] != rpc:
                errors.append(f"{f.relative_to(ROOT)}: тип {x} используется методами {seen[x]} и {rpc}")
            seen[x] = rpc
        for x in (req, resp):
            if f"{pkg}.{x}" not in declared:
                errors.append(f"{f.relative_to(ROOT)}: rpc {rpc}: тип {x} не объявлен")
    # импорты для используемых пакетов
    used_pkgs = {r for r in re.findall(r"\balveola\.(\w+)\.v1\.\w+\b", body)}
    for up in used_pkgs:
        if f"alveola.{up}.v1" == pkg:
            continue
        if f'import "alveola/{up}/v1/' not in t:
            errors.append(f"{f.relative_to(ROOT)}: используется пакет alveola.{up}.v1 без import")
    if "google.protobuf.Timestamp" in body and 'import "google/protobuf/timestamp.proto"' not in t:
        errors.append(f"{f.relative_to(ROOT)}: Timestamp без import")
    if "google.protobuf.FieldMask" in body and 'import "google/protobuf/field_mask.proto"' not in t:
        errors.append(f"{f.relative_to(ROOT)}: FieldMask без import")

print(f"файлов: {len(files)}, объявлено типов: {len(declared)}")
if errors:
    print("\nЗАМЕЧАНИЯ:")
    for e in errors: print(" -", e)
    sys.exit(1)
print("замечаний нет")
