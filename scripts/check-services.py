#!/usr/bin/env python3
"""Сверка шаблона выделенных сервисов (R2.5.1): make lint-services.

Сервис состоит из нескольких файлов, и забытый файл проявляется только при
выкате. Для каждого сервиса из аргументов: команда cmd/<сервис> с Wire,
чарт на библиотеке той же версии, значения окружений, приложение ArgoCD,
строка в матрице конвейера; версия чарта — семантическая. Каталог
deploy/helm/<x>, зависящий от библиотеки, но не перечисленный в SERVICES, —
тоже ошибка.
"""
import pathlib
import re
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
SEMVER = re.compile(r"^\d+\.\d+\.\d+$")


def field(text: str, key: str) -> str:
    m = re.search(rf"^{key}:\s*\"?([^\"\n]+)\"?\s*$", text, re.M)
    return m.group(1).strip() if m else ""


def check(service: str, library_version: str, workflow: str) -> list[str]:
    errors = []
    for rel in (f"cmd/{service}/main.go", f"cmd/{service}/wire.go", f"cmd/{service}/wire_gen.go",
                f"deploy/helm/{service}/values.yaml", f"deploy/helm/{service}/values-staging.yaml",
                f"deploy/helm/{service}/values-prod.yaml", f"deploy/helm/{service}/Chart.lock",
                f"deploy/argocd/staging/{service}.yaml"):
        if not (ROOT / rel).is_file():
            errors.append(f"{service}: нет файла {rel}")
    chart_path = ROOT / f"deploy/helm/{service}/Chart.yaml"
    if not chart_path.is_file():
        return errors + [f"{service}: нет чарта"]
    chart = chart_path.read_text(encoding="utf-8")
    if field(chart, "name") != service:
        errors.append(f"{service}: имя чарта {field(chart, 'name')}")
    for key in ("version", "appVersion"):
        if not SEMVER.match(field(chart, key)):
            errors.append(f"{service}: {key} не X.Y.Z: {field(chart, key)!r}")
    dep = re.search(r"- name: alveola-service\s+version: (\S+)\s+repository: file://\.\./alveola-service", chart)
    if not dep:
        errors.append(f"{service}: чарт не зависит от alveola-service")
    elif dep.group(1) != library_version:
        errors.append(f"{service}: версия библиотеки {dep.group(1)}, в каталоге {library_version}")
    app_path = ROOT / f"deploy/argocd/staging/{service}.yaml"
    if app_path.is_file():
        app = app_path.read_text(encoding="utf-8")
        if f"path: deploy/helm/{service}\n" not in app:
            errors.append(f"{service}: приложение ArgoCD указывает не на свой чарт")
    templates = ROOT / f"deploy/helm/{service}/templates/service.yaml"
    if not templates.is_file() or "alveola-service.all" not in templates.read_text(encoding="utf-8"):
        errors.append(f"{service}: чарт не включает шаблон alveola-service.all")
    if not re.search(rf"service:\s*\[[^\]]*\b{service}\b", workflow):
        errors.append(f"{service}: нет в матрице .github/workflows/ci.yml")
    return errors


def main() -> int:
    services = sys.argv[1:]
    library = (ROOT / "deploy/helm/alveola-service/Chart.yaml").read_text(encoding="utf-8")
    library_version = field(library, "version")
    workflow = (ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8")
    errors = []
    for service in services:
        errors += check(service, library_version, workflow)
    for chart in sorted((ROOT / "deploy/helm").glob("*/Chart.yaml")):
        name = chart.parent.name
        if "alveola-service" in chart.read_text(encoding="utf-8") and name not in services and name != "alveola-service":
            errors.append(f"{name}: чарт на шаблоне сервиса не перечислен в SERVICES (Makefile)")
    # Метки шлюза Istio переносит на поды waypoint: метки селектора добавили
    # бы их в endpoints Service сервиса и в его PDB.
    template = (ROOT / "deploy/helm/alveola-service/templates/_service.tpl").read_text(encoding="utf-8")
    gateway = template[template.index("kind: Gateway"):]
    if "alveola-service.labels" in gateway[:gateway.index("spec:")]:
        errors.append("alveola-service: метки селектора на Gateway попадут на поды waypoint")
    for error in errors:
        print(error, file=sys.stderr)
    if not errors:
        print(f"сервисы: {', '.join(services)}: шаблон соблюдён")
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
