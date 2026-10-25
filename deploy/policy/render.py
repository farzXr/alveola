#!/usr/bin/env python3
"""Политики допуска Kyverno (R1.8.1) из шаблонов deploy/policy/*.yaml.

Подставляет значения ${…} из переменных окружения и оставляет нужные
блоки «# <имя>:begin … # <имя>:end»: keyless или key (способ проверки
подписи), tlog или notlog (журнал прозрачности Rekor), sbom (перечень
состава — только с журналом).
Результат — несколько документов YAML в stdout (kubectl apply -f -).

Переменные:
  POLICY_IMAGE_PREFIX     реестр и проект образов платформы без «/» в конце
                          (cr.selcloud.ru/alveola); обязательна
  GITHUB_REPOSITORY       <владелец>/<репозиторий> на GitHub: из него —
                          личность подписи по умолчанию
  POLICY_SIGNER_IDENTITY  личность сертификата подписи (keyless); по
                          умолчанию рабочий процесс ci.yml на ветке main:
                          https://github.com/<GITHUB_REPOSITORY>/.github/workflows/ci.yml@refs/heads/main
  POLICY_SIGNER_ISSUER    издатель OIDC-токена подписи
                          (https://token.actions.githubusercontent.com)
  POLICY_SIGNER_KEY       файл открытого ключа cosign: режим key вместо
                          keyless (учебный кластер, запасной режим)
  POLICY_NAMESPACE        пространство имён приложения (gateway, R2.1.1)
  POLICY_PULL_SECRET      Secret забора образов в пространстве имён kyverno
                          (registry-pull)
  POLICY_INSECURE_REGISTRY  true — реестр без TLS (только учебный кластер)
  POLICY_TLOG             false — без журнала прозрачности (только режим
                          key, запасной режим без Sigstore): перечень
                          состава при допуске не проверяется

Использование: deploy/policy/render.py [шаблон …] (по умолчанию — все
политики *.yaml каталога).
"""

import os
import pathlib
import re
import sys

HERE = pathlib.Path(__file__).resolve().parent
PLACEHOLDER = re.compile(r"\$\{([A-Z_]+)\}")


def fail(msg: str) -> None:
    print(f"render.py: {msg}", file=sys.stderr)
    sys.exit(2)


def values() -> dict:
    env = os.environ
    prefix = env.get("POLICY_IMAGE_PREFIX", "").rstrip("/")
    if not prefix:
        fail("POLICY_IMAGE_PREFIX обязателен: реестр и проект образов (cr.selcloud.ru/alveola)")
    key_file = env.get("POLICY_SIGNER_KEY", "")
    identity = env.get("POLICY_SIGNER_IDENTITY", "")
    if not key_file and not identity:
        repo = env.get("GITHUB_REPOSITORY", "")
        if not re.fullmatch(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", repo):
            fail("нужен GITHUB_REPOSITORY (<владелец>/<репозиторий>) либо POLICY_SIGNER_IDENTITY, "
                 "либо POLICY_SIGNER_KEY для режима key")
        identity = f"https://github.com/{repo}/.github/workflows/ci.yml@refs/heads/main"
    insecure = env.get("POLICY_INSECURE_REGISTRY", "false")
    if insecure not in ("true", "false"):
        fail(f"POLICY_INSECURE_REGISTRY: true или false, а не {insecure!r}")
    tlog = env.get("POLICY_TLOG", "true")
    if tlog not in ("true", "false"):
        fail(f"POLICY_TLOG: true или false, а не {tlog!r}")
    if tlog == "false" and not key_file:
        fail("POLICY_TLOG=false — только с POLICY_SIGNER_KEY: сертификат keyless без журнала не проверить")
    if tlog == "false":
        print("render.py: без журнала прозрачности перечень состава при допуске не проверяется "
              "(Kyverno 1.19); проверка — make verify-image", file=sys.stderr)
    key = ""
    if key_file:
        key = pathlib.Path(key_file).read_text(encoding="utf-8").strip()
        if "BEGIN PUBLIC KEY" not in key:
            fail(f"{key_file}: ожидается открытый ключ PEM (cosign.pub)")
    blocks = {"key" if key_file else "keyless"}
    blocks |= {"tlog", "sbom"} if tlog == "true" else {"notlog"}
    return {
        "blocks": blocks,
        "POLICY_IMAGE_PREFIX": prefix,
        "POLICY_SIGNER_IDENTITY": identity,
        "POLICY_SIGNER_ISSUER": env.get("POLICY_SIGNER_ISSUER", "https://token.actions.githubusercontent.com"),
        "POLICY_SIGNER_KEY": key,
        "POLICY_NAMESPACE": env.get("POLICY_NAMESPACE", "gateway"),
        "POLICY_PULL_SECRET": env.get("POLICY_PULL_SECRET", "registry-pull"),
        "POLICY_INSECURE_REGISTRY": insecure,
    }


BLOCKS = ("keyless", "key", "tlog", "notlog", "sbom")
MARKER = re.compile(r"^\s*# (" + "|".join(BLOCKS) + r"):(begin|end)\s*$")


def render(text: str, v: dict) -> str:
    out, dropping = [], None
    for line in text.splitlines(keepends=True):
        m = MARKER.match(line)
        if m:
            name, edge = m.groups()
            if edge == "begin" and dropping is None and name not in v["blocks"]:
                dropping = name
            elif edge == "end" and dropping == name:
                dropping = None
            continue
        if dropping is None:
            out.append(line)

    def sub(m: re.Match) -> str:
        name = m.group(1)
        if name not in v:
            fail(f"неизвестная переменная шаблона ${{{name}}}")
        value = v[name]
        if "\n" in value:
            # Многострочное значение (ключ PEM) — с отступом строки шаблона.
            line_start = m.string.rfind("\n", 0, m.start()) + 1
            indent = m.string[line_start:m.start()]
            value = value.replace("\n", "\n" + indent)
        return value

    return PLACEHOLDER.sub(sub, "".join(out))


def main() -> None:
    v = values()
    # Шаблоны — файлы с политиками policies.kyverno.io (значения чарта
    # kyverno-values.yaml лежат рядом, но политикой не являются).
    files = [pathlib.Path(p) for p in sys.argv[1:]] or sorted(
        f for f in HERE.glob("*.yaml") if "apiVersion: policies.kyverno.io/" in f.read_text(encoding="utf-8"))
    docs = []
    for f in files:
        docs.append(render(f.read_text(encoding="utf-8"), v).rstrip("\n") + "\n")
    sys.stdout.write("---\n".join(docs))


if __name__ == "__main__":
    main()
