#!/usr/bin/env bash
#
# Проверка формата сообщений коммитов (00-conventions.md, раздел 16):
#
#   <тип>(<область>): <суть> [<ID задачи>]
#   feat(tenant): invitations with role [R0.4.7]
#
# Из этих сообщений порождается CHANGELOG.md (cliff.toml): коммит в
# другом формате молча выпадает из журнала изменений, а коммит без
# идентификатора задачи не прослеживается до требования. Поэтому формат
# проверяется до слияния, а не при выпуске.
#
# Использование:
#   scripts/check-commits.sh <база>    проверить коммиты <база>..HEAD
# Переменная PR_TITLE, если задана, проверяется тем же правилом:
# при слиянии с объединением коммитов (squash) заголовок запроса
# становится сообщением коммита в main.

set -euo pipefail

BASE="${1:?использование: $0 <база>}"

# Несуществующая база (например, не скачанная ветка при неглубоком
# клоне) иначе дала бы пустой список и ложный успех.
if ! git rev-parse --verify --quiet "$BASE^{commit}" >/dev/null; then
    echo "ревизия $BASE не найдена: нужна полная история (fetch-depth: 0)" >&2
    exit 1
fi

# Типы — из конфигурации журнала (cliff.toml); breaking — несовместимое
# изменение (11-cicd-and-environments.md, раздел 1), как и «!» после
# области. Область — имя модуля или части репозитория.
PATTERN='^(feat|fix|perf|refactor|docs|test|build|ci|chore|style|revert|breaking)\([a-z0-9./-]+\)!?: [^ ].* \[R[0-9]+\.[0-9]+\.[0-9]+\]$'

fail=0
check() {
    local where="$1" subject="$2"
    if [[ "$subject" =~ $PATTERN ]]; then
        echo "ok      $where: $subject"
    else
        echo "ОШИБКА  $where: $subject" >&2
        fail=1
    fi
}

# Слияния не проверяются: их сообщение порождает git или CI, а не автор.
count=0
while IFS=$'\t' read -r sha subject; do
    [[ -z "$sha" ]] && continue
    check "${sha:0:7}" "$subject"
    count=$((count + 1))
done < <(git log --no-merges --format='%H%x09%s' "$BASE..HEAD")

if [[ -n "${PR_TITLE:-}" ]]; then
    check "заголовок запроса" "$PR_TITLE"
fi

if [[ "$fail" -ne 0 ]]; then
    echo >&2
    echo "ожидаемый формат: <тип>(<область>): <суть> [<ID задачи>]" >&2
    echo "например:         feat(tenant): invitations with role [R0.4.7]" >&2
    echo "исправление:      git rebase -i $BASE (reword) либо git commit --amend" >&2
    exit 1
fi
echo "сообщения коммитов в формате conventional commits: $count"
