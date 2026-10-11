#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Проверка внутренней связности спецификации OpenAPI без внешних
инструментов: разрешимость ссылок, наличие и уникальность operationId,
соответствие required перечню свойств, наличие обязательных ответов,
объявленность тегов, наличие ключа идемпотентности у изменяющих операций
и ответа 409 у каждой операции с этим ключом.

Запускается в CI до spectral: spectral проверяет стиль, а этот скрипт —
свойства, от которых зависит генерация кода и совпадение имён с
диаграммами уровня 4.
"""
import re
import sys
import pathlib

try:
    import yaml
except ImportError:  # pragma: no cover
    print("требуется PyYAML: pip install pyyaml", file=sys.stderr)
    sys.exit(2)

SPEC = pathlib.Path(__file__).resolve().parents[1] / (
    "docs/phases/phase-b-requirements-and-contracts/api/alveola-api.yaml"
)
METHODS = ("get", "post", "put", "patch", "delete")

# Пути, не требующие аутентифицированного вызова: выпуск сертификата
# устройства, уведомление платёжного провайдера, сводка состояния
# платформы, служебные пути входа и восстановление доступа. Регистрацию
# организации и приём приглашения выполняет аутентифицированный
# пользователь без организации (createOrganization, acceptInvitation),
# поэтому ответ 401 у них обязателен (OpenAPI v1.3.17, R0.10.6).
ANONYMOUS = {
    "/devices/bootstrap",
    "/devices/certificate/rotate",
    "/billing/webhooks/{provider}",
    "/status",
    "/auth/login",
    "/auth/callback",
    "/auth/logout",
    "/auth/password-reset",
}

# Изменяющие операции, для которых ключ идемпотентности не требуется:
# повторный вызов безвреден по построению.
NO_IDEMPOTENCY = {
    "/auth/logout",
    # Отчёт устройства о результате обновления прошивки (R1.2.1): повтор
    # того же отчёта не меняет состояния обновления.
    "/devices/firmware/report",
    "/auth/password-reset",
    "/billing/webhooks/{provider}",
}


def main() -> int:
    raw = SPEC.read_text(encoding="utf-8")
    doc = yaml.safe_load(raw)
    errors: list[str] = []

    # 1. Разрешимость ссылок на компоненты.
    for kind, name in set(re.findall(r"#/components/(\w+)/([A-Za-z0-9_-]+)", raw)):
        if name not in (doc["components"].get(kind) or {}):
            errors.append(f"неразрешимая ссылка #/components/{kind}/{name}")

    # 2. operationId: наличие и уникальность. Из него генератор порождает
    #    имя метода интерфейса сервера, поэтому отсутствие ломает
    #    соответствие диаграммам уровня 4.
    seen_ids: dict[str, str] = {}
    for path, ops in doc["paths"].items():
        for method, op in ops.items():
            if method not in METHODS:
                continue
            where = f"{method.upper()} {path}"
            oid = op.get("operationId")
            if not oid:
                errors.append(f"нет operationId: {where}")
                continue
            if oid in seen_ids:
                errors.append(f"повтор operationId {oid}: {seen_ids[oid]} и {where}")
            seen_ids[oid] = where

    # 3. required ссылается только на существующие свойства.
    for name, schema in (doc["components"].get("schemas") or {}).items():
        if not isinstance(schema, dict) or "required" not in schema:
            continue
        props = set((schema.get("properties") or {}).keys())
        for field in schema["required"]:
            if field not in props:
                errors.append(
                    f"схема {name}: required содержит {field}, отсутствующее в properties"
                )

    # 4. Обязательные ответы и ключ идемпотентности.
    for path, ops in doc["paths"].items():
        for method, op in ops.items():
            if method not in METHODS:
                continue
            oid = op.get("operationId", f"{method.upper()} {path}")
            codes = set(op.get("responses", {}))
            need = {"429", "503"}
            if path not in ANONYMOUS:
                need.add("401")
            missing = need - codes
            if missing:
                errors.append(f"{oid}: нет ответов {sorted(missing)}")

            params = op.get("parameters") or []
            has_key = any(
                isinstance(p, dict)
                and p.get("$ref", "").endswith("/IdempotencyKey")
                for p in params
            )
            if method in ("post", "put", "patch", "delete") and path not in NO_IDEMPOTENCY:
                if not has_key:
                    errors.append(f"{oid}: изменяющая операция без Idempotency-Key")
            # Ключ идемпотентности делает ответ 409 возможным всегда: тот
            # же ключ с другим запросом либо повтор, пока первая попытка
            # выполняется (05-api-contracts-overview.md, раздел 2.9).
            # Необъявленный код ломает сгенерированных клиентов и
            # негативный проход Schemathesis (R1.0.5).
            if has_key and "409" not in codes:
                errors.append(f"{oid}: операция с Idempotency-Key без ответа 409")

    # 5. Теги объявлены в корневом списке.
    declared = {t["name"] for t in doc.get("tags", [])}
    for path, ops in doc["paths"].items():
        for method, op in ops.items():
            if method not in METHODS:
                continue
            for tag in op.get("tags", []):
                if tag not in declared:
                    errors.append(
                        f"{op.get('operationId')}: тег {tag} не объявлен в tags"
                    )

    schemas = doc["components"].get("schemas") or {}
    print(f"операций: {len(seen_ids)}, схем: {len(schemas)}")
    if errors:
        print("\nЗАМЕЧАНИЯ:")
        for e in sorted(set(errors)):
            print(" -", e)
        return 1
    print("замечаний нет")
    return 0


if __name__ == "__main__":
    sys.exit(main())
