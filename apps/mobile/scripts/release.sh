#!/usr/bin/env bash
# Подписанная сборка приложения для магазинов (R2.7.4): make mobile-release.
#
#   APK — ключом подписи приложения: RuStore (основная площадка) и прямая
#         установка/MDM (13a, раздел 9.4);
#   AAB — ключом загрузки: Google Play (новые приложения — только AAB);
#         устройства получают APK, подписанные Google тем же ключом
#         подписи приложения, копию которого владелец передал Google один
#         раз при создании приложения (Play App Signing, «свой ключ»).
#
# Ключи не хранятся в репозитории: задание mobile-release конвейера
# раскладывает их из секретов окружения GitHub во временный каталог и
# передаёт пути переменными (локально — временные ключи проверки, раздел 3
# документа R2.7.4):
#
#   ALVEOLA_APP_KEYSTORE, ALVEOLA_APP_KEYSTORE_PASSWORD,
#   ALVEOLA_APP_KEY_ALIAS, ALVEOLA_APP_KEY_PASSWORD        — ключ подписи приложения;
#   ALVEOLA_UPLOAD_KEYSTORE, ALVEOLA_UPLOAD_KEYSTORE_PASSWORD,
#   ALVEOLA_UPLOAD_KEY_ALIAS, ALVEOLA_UPLOAD_KEY_PASSWORD  — ключ загрузки;
#   ALVEOLA_APP_CERT_SHA256, ALVEOLA_UPLOAD_CERT_SHA256    — ожидаемые отпечатки
#       SHA-256 сертификатов (не секрет: их показывают консоли магазинов);
#       хранилище с другим ключом — отказ до сборки;
#   ALVEOLA_VERSION_NAME, ALVEOLA_VERSION_CODE             — версия (app.config.ts).
#
# Нужны JAVA_HOME (JDK 17) и ANDROID_HOME с build-tools (apksigner, aapt2).
# Команды: check — только проверка ключей и переменных; build — проверка,
# сборка и проверка результата. Результат — apps/mobile/release/.
set -euo pipefail

# Пути к хранилищам — от каталога вызова (make — корень репозитория).
for v in ALVEOLA_APP_KEYSTORE ALVEOLA_UPLOAD_KEYSTORE; do
  if [[ -n "${!v:-}" && "${!v}" != /* ]]; then
    printf -v "$v" '%s' "$PWD/${!v}"
  fi
done
cd "$(dirname "$0")/.."
OUT=release
PNPM=${PNPM:-pnpm}
BUILD_TOOLS_VERSION=${ALVEOLA_BUILD_TOOLS_VERSION:-37.0.0}
APPLICATION_ID=ru.alveola.mobile
# Google Play: новые приложения и обновления — target API 36 с 31.08.2026
# (https://developer.android.com/google/play/requirements/target-sdk).
MIN_TARGET_SDK=36

fail() {
  echo "mobile-release: $*" >&2
  exit 1
}

require_vars() {
  local missing=()
  for v in "$@"; do
    [[ -n "${!v:-}" ]] || missing+=("$v")
  done
  ((${#missing[@]} == 0)) || fail "не заданы: ${missing[*]}"
}

# Отпечаток SHA-256 сертификата ключа: AA:BB:… → aabb…
normalize() { tr -d ':[:space:]' | tr '[:upper:]' '[:lower:]'; }

cert_sha256() { # хранилище пароль псевдоним; пусто — не открылось
  local pem
  pem=$("$JAVA_HOME/bin/keytool" -exportcert -rfc -keystore "$1" -storepass "$2" -alias "$3" 2>/dev/null) || return 0
  openssl x509 -outform DER <<<"$pem" | openssl dgst -sha256 -r | cut -d' ' -f1
}

check_key() { # имя префикс_переменных
  local name=$1 p=$2
  local store="${p}_KEYSTORE" spass="${p}_KEYSTORE_PASSWORD" alias="${p}_KEY_ALIAS" kpass="${p}_KEY_PASSWORD" want="${3}"
  [[ -f "${!store}" ]] || fail "$name: нет файла хранилища ${!store}"
  local got
  got=$(cert_sha256 "${!store}" "${!spass}" "${!alias}")
  [[ -n "$got" ]] || fail "$name: хранилище не открывается паролем или в нём нет ключа «${!alias}»"
  # Пароль ключа проверяется подписью пробного файла: keytool -exportcert
  # читает только сертификат.
  local probe
  probe=$(mktemp -d)
  echo probe >"$probe/p.txt"
  (cd "$probe" && "$JAVA_HOME/bin/jar" cf p.jar p.txt)
  "$JAVA_HOME/bin/jarsigner" -keystore "${!store}" -storepass "${!spass}" -keypass "${!kpass}" \
    "$probe/p.jar" "${!alias}" >/dev/null 2>&1 || {
    rm -rf "$probe"
    fail "$name: пароль ключа «${!alias}» не подходит"
  }
  rm -rf "$probe"
  local expected
  expected=$(normalize <<<"${!want}")
  [[ "$got" == "$expected" ]] || fail "$name: отпечаток сертификата $got, ожидается $expected (${want}) — не тот ключ"
  echo "ok   $name: сертификат SHA-256 $got"
}

check() {
  require_vars JAVA_HOME ALVEOLA_VERSION_NAME ALVEOLA_VERSION_CODE \
    ALVEOLA_APP_KEYSTORE ALVEOLA_APP_KEYSTORE_PASSWORD ALVEOLA_APP_KEY_ALIAS ALVEOLA_APP_KEY_PASSWORD ALVEOLA_APP_CERT_SHA256 \
    ALVEOLA_UPLOAD_KEYSTORE ALVEOLA_UPLOAD_KEYSTORE_PASSWORD ALVEOLA_UPLOAD_KEY_ALIAS ALVEOLA_UPLOAD_KEY_PASSWORD ALVEOLA_UPLOAD_CERT_SHA256
  check_key "ключ подписи приложения" ALVEOLA_APP ALVEOLA_APP_CERT_SHA256
  check_key "ключ загрузки" ALVEOLA_UPLOAD ALVEOLA_UPLOAD_CERT_SHA256
  [[ "$(normalize <<<"$ALVEOLA_APP_CERT_SHA256")" != "$(normalize <<<"$ALVEOLA_UPLOAD_CERT_SHA256")" ]] ||
    fail "ключ загрузки совпадает с ключом подписи приложения: утечка ключа загрузки не должна раскрывать ключ подписи"
}

gradle() { # префикс_ключа задача
  local p=$1 task=$2
  local store="${p}_KEYSTORE" spass="${p}_KEYSTORE_PASSWORD" alias="${p}_KEY_ALIAS" kpass="${p}_KEY_PASSWORD"
  (cd android && ALVEOLA_SIGNING_STORE_FILE="${!store}" \
    ALVEOLA_SIGNING_STORE_PASSWORD="${!spass}" ALVEOLA_SIGNING_KEY_ALIAS="${!alias}" \
    ALVEOLA_SIGNING_KEY_PASSWORD="${!kpass}" ./gradlew --no-daemon "$task")
}

verify_apk() { # apk
  require_vars ANDROID_HOME
  local tools="$ANDROID_HOME/build-tools/$BUILD_TOOLS_VERSION"
  local certs got
  certs=$("$tools/apksigner" verify --print-certs "$1") || fail "apksigner: подпись APK не проверяется"
  # «Signer #1 certificate …» или «V2 Signer: certificate …» — по версии
  # apksigner; подписант один.
  got=$(grep -E 'certificate SHA-256 digest: ' <<<"$certs" | sed 's/.*digest: //' | sort -u)
  [[ "$got" == "$(normalize <<<"$ALVEOLA_APP_CERT_SHA256")" ]] || fail "APK подписан не ключом подписи приложения: $got"
  local badging
  badging=$("$tools/aapt2" dump badging "$1")
  grep -q "^package: name='$APPLICATION_ID' versionCode='$ALVEOLA_VERSION_CODE' versionName='$ALVEOLA_VERSION_NAME'" <<<"$badging" ||
    fail "APK: ожидался $APPLICATION_ID $ALVEOLA_VERSION_NAME ($ALVEOLA_VERSION_CODE): $(head -1 <<<"$badging")"
  local target
  target=$(sed -n "s/^targetSdkVersion:'\([0-9]*\)'/\1/p" <<<"$badging")
  ((target >= MIN_TARGET_SDK)) || fail "APK: targetSdkVersion $target < $MIN_TARGET_SDK (требование Google Play)"
  grep -q "application-debuggable" <<<"$badging" && fail "APK собран отладочным"
  echo "ok   APK: $APPLICATION_ID $ALVEOLA_VERSION_NAME ($ALVEOLA_VERSION_CODE), targetSdk $target, подпись $got"
}

verify_aab() { # aab
  local got
  # AAB подписан схемой JAR (v1): сертификат — keytool -printcert -jarfile.
  # Первый сертификат; awk дочитывает вывод (head оборвал бы конвейер — pipefail).
  got=$("$JAVA_HOME/bin/keytool" -printcert -jarfile "$1" | awk '/^[[:space:]]*SHA256: / && !n { sub(/.*SHA256: /, ""); print; n = 1 }' | normalize)
  [[ "$got" == "$(normalize <<<"$ALVEOLA_UPLOAD_CERT_SHA256")" ]] || fail "AAB подписан не ключом загрузки: $got"
  # Без -strict: сертификат ключа Android самоподписанный, и -strict
  # считал бы это ошибкой; целостность подписи проверяется и так.
  "$JAVA_HOME/bin/jarsigner" -verify "$1" | grep '^jar verified' >/dev/null || fail "jarsigner: подпись AAB не проверяется"
  echo "ok   AAB: подпись ключом загрузки $got"
}

build() {
  check
  EXPO_NO_TELEMETRY=1 $PNPM run prebuild
  gradle ALVEOLA_APP assembleRelease
  gradle ALVEOLA_UPLOAD bundleRelease
  rm -rf "$OUT"
  mkdir -p "$OUT"
  local base="alveola-$ALVEOLA_VERSION_NAME-$ALVEOLA_VERSION_CODE"
  cp android/app/build/outputs/apk/release/app-release.apk "$OUT/$base.apk"
  cp android/app/build/outputs/bundle/release/app-release.aab "$OUT/$base.aab"
  verify_apk "$OUT/$base.apk"
  verify_aab "$OUT/$base.aab"
  (cd "$OUT" && shasum -a 256 "$base.apk" "$base.aab" >SHA256SUMS)
  cat "$OUT/SHA256SUMS"
}

case "${1:-}" in
  check) check ;;
  build) build ;;
  *) fail "использование: release.sh check|build" ;;
esac
