#!/usr/bin/env bash
#
# Мутационная проверка набора изоляции (tenant-isolation.md, раздел 6;
# 10-test-strategy.md, раздел 5, шаги 7–8). Набор, который не падает при
# снятой защите, создаёт ложную уверенность, — поэтому в CI проверяется не
# только то, что набор зелёный, но и то, что он краснеет на дефекте.
#
# Каждая мутация применяется к временной копии репозитория — к миграциям
# migrations/postgres/*.sql и к таблице-образцу
# internal/platform/testkit/sql/*.sql, — после чего в копии запускаются
# тесты набора, которые обязаны её поймать. Мутация «убита», если тесты
# упали И в их выводе есть ожидаемый признак причины: падение по другой
# причине (ошибка компиляции, недоступный Docker) мутацию не убивает.
#
# Мутации:
#   enable  — снято ENABLE ROW LEVEL SECURITY → шаг 5 видит чужие строки;
#   force   — снято FORCE ROW LEVEL SECURITY  → шаг 5 по каталогу;
#   nullif  — NULLIF(current_setting(...), '') заменён на current_setting(...)
#             → шаг 8 падает с ошибкой разбора uuid (SQLSTATE 22P02);
#   validator-columns — колоночный GRANT роли alveola_validator (И-4)
#             расширен до всей таблицы devices.devices → шаг 9 видит
#             доступную роли колонку room (R0.3.2). Это аналог четвёртой
#             мутации для строки, ограниченной не предикатом, а перечнем
#             колонок: политика И-4 по замыслу USING (true);
#   invitation-reader-predicate — четвёртая мутация tenant-isolation.md
#             для строки И-5 (R0.4.7): предикат политики роли
#             alveola_invitation_reader расширен до USING (true) → шаг 9
#             (TC-FR7-02) находит просроченное приглашение по токену;
#   binder-predicate — та же мутация для строки И-1 (R0.5.2): предикат
#             политики чтения роли alveola_binder расширен до USING (true)
#             → шаг 9 (TC-FR14-03) видит устройство чужой организации.
#   liveness-seeder-predicate — та же мутация для строки И-8 (R0.5.5):
#             предикат политики роли alveola_liveness_seeder расширен до
#             USING (true) → шаг 9 (TC-NFR-PERF3-02) видит непривязанное
#             устройство.
#
# Использование: scripts/mutate-isolation.sh (make mutate-isolation).
# Нужен Docker.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
GO="${GO:-go}"
FILES_GLOB=(migrations/postgres/*.sql internal/platform/testkit/sql/*.sql)

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# copy создаёт свежую копию рабочего дерева (с незакоммиченными
# изменениями: проверяется то, что лежит на диске).
copy() {
    local dst="$1"
    mkdir -p "$dst"
    rsync -a --exclude .git --exclude bin --exclude dist --exclude node_modules "$ROOT/" "$dst/"
}

# run_suite <каталог> <регулярное выражение тестов> <файл вывода>
run_suite() {
    (cd "$1" && "$GO" test -count=1 -tags=isolation -run "$2" ./test/isolation/... >"$3" 2>&1)
}

echo "== исходный набор (без мутаций) обязан проходить"
copy "$WORK/baseline"
if ! run_suite "$WORK/baseline" '.' "$WORK/baseline.log"; then
    cat "$WORK/baseline.log"
    echo "набор изоляции падает без мутаций: мутационная проверка бессмысленна" >&2
    exit 1
fi
echo "   ok"

# Таблица мутаций: имя | программа perl | тесты | признак в выводе.
MUTATIONS=(
    "enable|print unless /ENABLE ROW LEVEL SECURITY/|TestStep5|ИЗОЛЯЦИЯ НАРУШЕНА"
    "force|print unless /FORCE ROW LEVEL SECURITY/|TestStep5_EveryTenantTableIsProtected|без FORCE ROW LEVEL SECURITY"
    "nullif|s/NULLIF\(current_setting\('app\.tenant_id', true\), ''\)/current_setting('app.tenant_id', true)/g; print|TestStep8_PoolDoesNotLeakTenantContext|SQLSTATE 22P02"
    "validator-columns|s/GRANT SELECT \(device_id, tenant_id, site_id, status, binding_generation, tenant_status, retention_days\)/GRANT SELECT/; print|TestStep9_ServiceAccessRegistry|И-4: роли разрешения доступно"
    "invitation-reader-predicate|s/USING \(expires_at > now\(\) AND status = 'PENDING'\)/USING (true)/; print|TestStep9_ServiceAccessRegistry|TC-FR7-02"
    "liveness-seeder-predicate|s/USING \(tenant_id IS NOT NULL\);/USING (true);/; print|TestStep9_ServiceAccessRegistry|TC-NFR-PERF3-02"
    "binder-predicate|s/USING \(tenant_id IS NULL OR tenant_id = NULLIF\(current_setting\('app\.tenant_id', true\), ''\)::uuid\)/USING (true)/; print|TestStep9_ServiceAccessRegistry|TC-FR14-03"
)

survived=0
for m in "${MUTATIONS[@]}"; do
    IFS='|' read -r name program tests marker <<<"$m"
    dir="$WORK/$name"
    log="$WORK/$name.log"
    echo "== мутация $name"
    copy "$dir"

    changed=0
    for f in "${FILES_GLOB[@]}"; do
        perl -ni -e "$program" "$dir/$f"
        if ! cmp -s "$ROOT/$f" "$dir/$f"; then
            changed=$((changed + 1))
            echo "   изменён $f"
        fi
    done
    if [[ $changed -eq 0 ]]; then
        echo "   мутация не изменила ни одного файла: шаблон защиты не распознан" >&2
        survived=1
        continue
    fi

    if run_suite "$dir" "$tests" "$log"; then
        echo "   ВЫЖИЛА: тесты $tests прошли с мутацией ${name}" >&2
        survived=1
    elif grep -q -- "$marker" "$log"; then
        echo "   убита (${tests}: «${marker}»)"
    else
        tail -n 40 "$log"
        echo "   тесты упали, но без признака «${marker}»: причина падения иная" >&2
        survived=1
    fi
done

if [[ $survived -ne 0 ]]; then
    echo "мутационная проверка не пройдена" >&2
    exit 1
fi
echo "все мутации убиты"
