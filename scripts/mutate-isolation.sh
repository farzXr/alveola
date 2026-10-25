#!/usr/bin/env bash
#
# Мутационная проверка набора изоляции (tenant-isolation.md, раздел 6;
# 10-test-strategy.md, раздел 5, шаги 7–8). Набор, который не падает при
# снятой защите, создаёт ложную уверенность, — поэтому в CI проверяется не
# только то, что набор зелёный, но и то, что он краснеет на дефекте.
#
# Каждая мутация применяется к временной копии репозитория — к файлам,
# перечисленным в её строке (миграции migrations/postgres/*.sql и
# таблица-образец internal/platform/testkit/sql/*.sql либо исходный код
# Go), — после чего в копии запускаются тесты набора, которые обязаны её
# поймать. Мутация «убита», если тесты упали И в их выводе есть ожидаемый
# признак причины: падение по другой причине (ошибка компиляции,
# недоступный Docker) мутацию не убивает.
#
# Мутации охватывают все четыре точки шага 7 10-test-strategy.md
# (R0.10.1): политика RLS, SQL-предикат, проверка Gateway и запрос к
# движку авторизации — каждая точка роняет набор по отдельности.
#
# Политика RLS:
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
#   activity-cleaner-predicate — та же мутация для строки И-15 (R2.7.1):
#             предикат политик роли alveola_activity_cleaner расширен до
#             USING (true) → шаг 9 (TC-FR35a-03) видит и удаляет
#             действующую запись журнала действий организации.
#
# SQL-предикат (ClickHouse защиты на уровне строк не имеет):
#   ch-latest-predicate  — из запроса текущих показаний снят предикат
#             tenant_id → шаг 7 видит показание прежнего владельца
#             перепривязанного устройства;
#   ch-history-predicate — то же для всех трёх запросов истории.
#
# Проверка Gateway:
#   gateway-orgid — tenantctx не сверяет {orgId} маршрута с организацией
#             субъекта → шаг 7 (слой Gateway) получает данные tenant-B.
#
# Запрос к движку авторизации:
#   authz-org — движок не сравнивает организацию ресурса с организацией
#             субъекта → право на чужую организацию по своей роли;
#   authz-device — движок не учитывает, что устройство вне организации
#             субъекта (found) → право на чужое устройство;
#   authz-grant — право организации выдаётся любой роли → наблюдатель
#             отвязывает устройство (TC-FR51-01: 403 держит только движок).
#
# Слой площадок внутри организации (R1.3.10; шаги 10–11):
#   authz-site — право площадки выдаётся по любой роли на любой площадке
#             (не по площадке ресурса) → шаг 10: пользователь site-A1
#             читает устройство site-A2;
#   gateway-site-filter — перечни Gateway не сужают отбор областью
#             действия роли площадки → шаг 10: в перечне устройств
#             пользователя site-A1 — устройства site-A2 и нераспределённые;
#   recipients-scope — отбор получателей оповещения не учитывает
#             область действия → шаг 11: пользователь site-A1 получает
#             оповещение о тревоге site-A2.
#
# Использование: scripts/mutate-isolation.sh [имя мутации...]
# (make mutate-isolation — все мутации; с именами — только названные).
# Нужен Docker.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
GO="${GO:-go}"
# Файлы мутаций политик RLS и предикатов служебных ролей.
SQL_FILES="migrations/postgres/*.sql internal/platform/testkit/sql/*.sql"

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

# Таблица мутаций: имя | файлы (шаблоны через пробел) | режим perl |
# программа perl | тесты | признак в выводе. Символ «|» — разделитель
# полей, в программе вместо него \x7c. Режим line — построчно
# (perl -n, программа печатает строку сама), slurp — файл целиком (perl
# -0777 -p), для замен через несколько строк кода Go.
MUTATIONS=(
    "enable|$SQL_FILES|line|print unless /ENABLE ROW LEVEL SECURITY/|TestStep5|ИЗОЛЯЦИЯ НАРУШЕНА"
    "force|$SQL_FILES|line|print unless /FORCE ROW LEVEL SECURITY/|TestStep5_EveryTenantTableIsProtected|без FORCE ROW LEVEL SECURITY"
    "nullif|$SQL_FILES|line|s/NULLIF\(current_setting\('app\.tenant_id', true\), ''\)/current_setting('app.tenant_id', true)/g; print|TestStep8_PoolDoesNotLeakTenantContext|SQLSTATE 22P02"
    "validator-columns|$SQL_FILES|line|s/GRANT SELECT \(device_id, tenant_id, site_id, status, binding_generation, tenant_status, retention_days\)/GRANT SELECT/; print|TestStep9_ServiceAccessRegistry|И-4: роли разрешения доступно"
    "invitation-reader-predicate|$SQL_FILES|line|s/USING \(expires_at > now\(\) AND status = 'PENDING'\)/USING (true)/; print|TestStep9_ServiceAccessRegistry|TC-FR7-02"
    "liveness-seeder-predicate|$SQL_FILES|line|s/USING \(tenant_id IS NOT NULL\);/USING (true);/; print|TestStep9_ServiceAccessRegistry|TC-NFR-PERF3-02"
    "binder-predicate|$SQL_FILES|line|s/USING \(tenant_id IS NULL OR tenant_id = NULLIF\(current_setting\('app\.tenant_id', true\), ''\)::uuid\)/USING (true)/; print|TestStep9_ServiceAccessRegistry|TC-FR14-03"
    "activity-cleaner-predicate|$SQL_FILES|line|s/USING \(expires_at <= now\(\)\);/USING (true);/; print|TestStep9_ServiceAccessRegistry|И-15: роли очистки"
    "ch-latest-predicate|internal/telemetry/aggregation/adapter/chquery/latest.go|slurp|s/WHERE tenant_id = \@tenant_id AND buffered = 0/WHERE buffered = 0/g|TestStep7_SQLPredicateLayer|СЛОЙ SQL-ПРЕДИКАТ"
    "ch-history-predicate|internal/telemetry/aggregation/adapter/chquery/history.go|slurp|s/WHERE tenant_id = \@tenant_id AND device_id/WHERE device_id/g|TestStep7_SQLPredicateLayer|СЛОЙ SQL-ПРЕДИКАТ"
    "gateway-orgid|internal/gateway/app/tenantctx/tenantctx.go|slurp|s/ \x7c\x7c id != p\.TenantID \{/ {/|TestStep7_GatewayLayer|СЛОЙ GATEWAY"
    "authz-org|internal/platform/authz/embedded.go|slurp|s/\n\t\tif r\.ID != s\.TenantID\.String\(\) \{\n\t\t\treturn false, nil\n\t\t\}//|TestStep7_AuthzLayer|СЛОЙ AUTHZ"
    "authz-device|internal/platform/authz/embedded.go|slurp|s/(e\.locators\.Device, s, r\)\n\t\tif) err != nil \x7c\x7c !found \{/\$1 _ = found; err != nil {/|TestStep7_AuthzLayer|СЛОЙ AUTHZ"
    "authz-grant|internal/platform/authz/embedded.go|slurp|s/return role != \"\" && slices\.Contains\(orgPermissions\[p\], role\)/return role != \"\"/|TestStep7_TC_FR51_01|TC-FR51-01"
    "authz-site|internal/platform/authz/embedded.go|slurp|s/siteGrants\(roles\.Sites\[place\.SiteID\], base\)/len(roles.Sites) > 0/g|TestStep10|ИЗОЛЯЦИЯ ПЛОЩАДОК НАРУШЕНА"
    "gateway-site-filter|internal/gateway/adapter/httpin/access.go|slurp|s/\tif sc\.OrgWide \{\n\t\treturn requested, unassigned, true/\tif true {\n\t\treturn requested, unassigned, true/|TestStep10|ИЗОЛЯЦИЯ ПЛОЩАДОК НАРУШЕНА"
    "recipients-scope|internal/notification/app/recipients/recipients.go|slurp|s/if !allowed\[m\.UserID\] \{/if false \&\& !allowed[m.UserID] {/|TestStep11|ОПОВЕЩЕНИЕ ВНЕ ОБЛАСТИ ДЕЙСТВИЯ"
)

survived=0
for m in "${MUTATIONS[@]}"; do
    IFS='|' read -r name files mode program tests marker <<<"$m"
    if [[ $# -gt 0 && " $* " != *" $name "* ]]; then
        continue
    fi
    dir="$WORK/$name"
    log="$WORK/$name.log"
    echo "== мутация $name"
    copy "$dir"

    changed=0
    for f in $(cd "$ROOT" && eval "ls $files"); do
        if [[ $mode == slurp ]]; then
            perl -0777 -pi -e "$program" "$dir/$f"
        else
            perl -ni -e "$program" "$dir/$f"
        fi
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
