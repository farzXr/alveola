#!/usr/bin/env bash
#
# PKI устройств (R1.1.1; 13a-technology-stack.md, раздел 11.1;
# 08-threat-model…, T-56, M-55; риск R-15): процедура выпуска корней,
# промежуточных центров, ключа провизионера step-ca и заводских
# сертификатов. Работает step CLI: установленным (step) либо в контейнере
# smallstep/step-cli (Docker), образ можно заранее загрузить на офлайн-машину
# (docker save / docker load).
#
#   Корень устройств (офлайн, 10 лет)
#   └── промежуточный центр устройств (step-ca, 1 год): операционные сертификаты
#   Корень серверов (офлайн, 20 лет) — якорь доверия прошивки
#   └── центр серверов (cert-manager, 1 год): device.<домен>, mqtt.<домен>
#   Заводской корень (офлайн, 20 лет)
#   └── заводской промежуточный центр (станция производства, 11 лет): заводские сертификаты
#
# Три корня, потому что брокер принимает ЛЮБОЙ сертификат с цепочкой до
# корня в своём наборе: EMQX 5.8 (OTP ssl) не проверяет ни частичную
# цепочку, ни назначение ключа клиента — проверено (R1.1.4): и заводской, и
# серверный сертификат под корнем устройств он принял бы как операционный.
# Корень устройств поэтому подписывает только центр, которым выпускает
# step-ca. Прошивке корень устройств не нужен вовсе: она проверяет только
# серверы — корнем серверов.
#
# Корни выпускаются и хранятся ТОЛЬКО на офлайн-машине (13-runbook.md,
# плейбук 4.43): в кластер попадают сертификаты корней, ключ промежуточного
# центра устройств (step-ca) и ключ центра серверов (cert-manager).
#
# Использование (каталог DIR — рабочий каталог процедуры на офлайн-машине):
#   pki.sh device-root DIR              корень устройств
#   pki.sh device-issuing DIR           промежуточный центр устройств (ключ корня — в DIR)
#   pki.sh server-root DIR              корень серверов
#   pki.sh server-ca DIR                центр серверов (ключ корня серверов — в DIR; его ключ —
#                                       без пароля: его читает cert-manager)
#   pki.sh factory-root DIR             заводской корень
#   pki.sh factory-issuing DIR          заводской промежуточный центр (ключ заводского корня — в DIR)
#   pki.sh provisioner DIR              ключ JWK провизионера step-ca
#   pki.sh bundle DIR                   device-ca.pem и factory-ca.pem — наборы доверия
#   pki.sh check DIR                    цепочки и сроки
#   pki.sh factory-cert DIR CSR DEVICE_ID SERIAL OUT
#                                       заводской сертификат устройства (станция производства)
#   pki.sh dev DIR                      всё сразу без паролей + сертификат сервера localhost (dev, make dev-pki)
#
# Переменные:
#   PKI_PASSWORD_FILE   файл пароля выпускаемого ключа (у каждого центра —
#                       свой пароль); без него step спрашивает интерактивно.
#                       Пароль ключа промежуточного центра устройств кладётся
#                       в DIR/device-issuing.password: его получает step-ca
#                       (Secret step-ca, deploy/staging/install.sh)
#   PKI_CA_PASSWORD_FILE файл пароля ключа издателя (корня — при выпуске
#                       промежуточного центра, заводского промежуточного —
#                       при factory-cert); без него step спрашивает
#   PKI_KMS             адрес ключа издателя в аппаратном модуле
#                       (step-kms-plugin, например pkcs11:…) для factory-cert
#                       вместо файла factory-issuing.key
#   FACTORY_CERT_HOURS  срок заводского сертификата, ч (87600 — 10 лет)
#   STEP_CLI_IMAGE      образ step CLI (smallstep/step-cli:0.31.0)

set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
STEP_CLI_IMAGE="${STEP_CLI_IMAGE:-smallstep/step-cli:0.31.0}"

# Сроки (R-15: промежуточный центр — 1 год; заводской промежуточный —
# дольше срока жизни выпущенных им заводских сертификатов, иначе устройство
# со склада не пройдёт bootstrap).
DEVICE_ROOT_HOURS=87600     # 10 лет
# Корень серверов зашит в прошивку и меняется только обновлением прошивки:
# срок — дольше жизни устройства.
SERVER_ROOT_HOURS=175200    # 20 лет
ISSUING_HOURS=8760          # 1 год
FACTORY_ROOT_HOURS=175200   # 20 лет
FACTORY_ISSUING_HOURS=96360 # 11 лет
FACTORY_CERT_HOURS="${FACTORY_CERT_HOURS:-87600}"

die() { echo "pki.sh: $*" >&2; exit 2; }
log() { printf '==> %s\n' "$*" >&2; }

# step — установленный step CLI либо контейнер. Каталог процедуры и каталог
# скрипта монтируются по тем же абсолютным путям, поэтому пути в аргументах
# одинаковы в обоих случаях.
step() {
    if type -P step >/dev/null 2>&1; then
        command step "$@"
        return
    fi
    local tty=""
    [[ -t 0 ]] && tty="-it"
    # shellcheck disable=SC2086
    docker run --rm $tty -u "$(id -u):$(id -g)" \
        -v "$WORK:$WORK" -v "$HERE:$HERE:ro" -w "$WORK" \
        ${PKI_PASSWORD_FILE:+-v "$PKI_PASSWORD_FILE:$PKI_PASSWORD_FILE:ro"} \
        ${PKI_CA_PASSWORD_FILE:+-v "$PKI_CA_PASSWORD_FILE:$PKI_CA_PASSWORD_FILE:ro"} \
        "$STEP_CLI_IMAGE" step "$@"
}

# Пароль выпускаемого ключа и ключа издателя. dev — без пароля.
key_args() {
    if [[ "${INSECURE:-}" == 1 ]]; then
        echo "--no-password --insecure"
    elif [[ -n "${PKI_PASSWORD_FILE:-}" ]]; then
        echo "--password-file $PKI_PASSWORD_FILE"
    fi
}
ca_args() {
    if [[ -n "${PKI_CA_PASSWORD_FILE:-}" && "${INSECURE:-}" != 1 ]]; then
        echo "--ca-password-file $PKI_CA_PASSWORD_FILE"
    fi
}

need() { [[ -f "$WORK/$1" ]] || die "нет $WORK/$1 (выполните предыдущий шаг процедуры)"; }
fresh() { [[ ! -e "$WORK/$1" ]] || die "$WORK/$1 уже есть: материал не перезаписывается"; }

root_ca() { # имя файла, CN, кривая, срок
    fresh "$1.crt"
    log "корень $2 (${4} ч)"
    # shellcheck disable=SC2046
    step certificate create "$2" "$WORK/$1.crt" "$WORK/$1.key" --profile root-ca \
        --kty EC --curve "$3" --not-after "${4}h" $(key_args)
    chmod 0600 "$WORK/$1.key"
}

intermediate_ca() { # имя файла, CN, издатель, срок[, plain — ключ без пароля]
    need "$3.crt"
    need "$3.key"
    fresh "$1.crt"
    log "промежуточный центр $2 (${4} ч)"
    local keyargs
    keyargs="$(key_args)"
    # Ключ центра серверов — без пароля: Issuer cert-manager читает его из
    # Secret открытым (R1.1.2). Защита копии — шифрованный носитель.
    [[ "${5:-}" == plain ]] && keyargs="--no-password --insecure"
    # shellcheck disable=SC2046,SC2086
    step certificate create "$2" "$WORK/$1.crt" "$WORK/$1.key" --profile intermediate-ca \
        --kty EC --curve P-256 --not-after "${4}h" \
        --ca "$WORK/$3.crt" --ca-key "$WORK/$3.key" $keyargs $(ca_args)
    chmod 0600 "$WORK/$1.key"
}

provisioner() {
    fresh provisioner.pub.json
    log "ключ JWK провизионера step-ca"
    # Закрытая часть — в Secret приложения (ALVEOLA_PROVISIONING__CA_PROVISIONER_KEY)
    # открытой: приложению нечем расшифровать её при запуске без второго
    # секрета, а сам Secret и есть защита.
    step crypto jwk create "$WORK/provisioner.pub.json" "$WORK/provisioner.key.json" \
        --kty EC --curve P-256 --use sig --no-password --insecure
    chmod 0600 "$WORK/provisioner.key.json"
}

bundle() {
    need device-root.crt
    need device-issuing.crt
    # Действующий промежуточный центр устройств и прежние (device-issuing-<год>.crt
    # после смены центра, 13-runbook.md, 4.29): брокер принимает сертификаты
    # устройств, выпущенные любым из них, до их ротации.
    cat "$WORK"/device-issuing*.crt "$WORK/device-root.crt" > "$WORK/device-ca.pem"
    if [[ -f "$WORK/factory-root.crt" ]]; then
        # Все действующие заводские промежуточные центры и заводской корень:
        # точка входа устройств доверяет любому из них.
        cat "$WORK"/factory-issuing*.crt "$WORK/factory-root.crt" > "$WORK/factory-ca.pem"
    fi
    log "наборы доверия: $WORK/device-ca.pem, $WORK/factory-ca.pem"
}

check() {
    need device-root.crt
    local c
    [[ -f "$WORK/device-issuing.crt" ]] && step certificate verify "$WORK/device-issuing.crt" --roots "$WORK/device-root.crt"
    [[ -f "$WORK/server-ca.crt" ]] && step certificate verify "$WORK/server-ca.crt" --roots "$WORK/server-root.crt"
    for c in "$WORK"/factory-issuing*.crt; do
        [[ -f "$c" && -f "$WORK/factory-root.crt" ]] && step certificate verify "$c" --roots "$WORK/factory-root.crt"
    done
    for c in "$WORK"/*.crt; do
        echo "--- $(basename "$c")"
        step certificate inspect "$c" --short
    done
}

factory_cert() { # CSR DEVICE_ID SERIAL OUT
    local csr="$1" device="$2" serial="$3" out="$4"
    need factory-issuing.crt
    [[ -f "$csr" ]] || die "нет запроса на сертификат $csr"
    # Ключ издателя — файл либо ключ в аппаратном модуле (PKI_KMS).
    local kms=""
    if [[ -n "${PKI_KMS:-}" ]]; then
        kms="--kms $PKI_KMS"
    else
        need factory-issuing.key
    fi
    # Запрос — внутри каталога процедуры (он смонтирован в контейнер step
    # CLI) под именем, уникальным для запуска: Docker Desktop кэширует
    # отсутствие удалённого файла, и то же имя при следующем запуске
    # контейнер может не увидеть.
    local req="$WORK/.req-$$.csr"
    # shellcheck disable=SC2064 # имена подставляются сейчас: при выходе локальной req уже нет
    trap "rm -f '$req' '$WORK/.factory-$$.crt'" EXIT
    cp "$csr" "$req"
    csr="$req"
    # shellcheck disable=SC2086
    step certificate sign "$csr" "$WORK/factory-issuing.crt" \
        "${PKI_KMS:-$WORK/factory-issuing.key}" $kms \
        --template "$HERE/factory.tpl" --set "deviceID=$device" --set "serialNumber=$serial" \
        --not-after "${FACTORY_CERT_HOURS}h" --bundle \
        ${PKI_CA_PASSWORD_FILE:+--password-file "$PKI_CA_PASSWORD_FILE"} > "$WORK/.factory-$$.crt"
    mv "$WORK/.factory-$$.crt" "$out"
    log "заводской сертификат $device ($serial): $out"
}

# dev — полный набор без паролей для deploy/compose (make dev-pki) и
# ручной проверки: сертификат сервера localhost (точка входа устройств и
# брокер на машине разработчика) и заводской центр для симулятора.
dev() {
    INSECURE=1
    root_ca device-root "Alveola Dev Device Root CA" P-384 "$DEVICE_ROOT_HOURS"
    intermediate_ca device-issuing "Alveola Dev Device Issuing CA" device-root "$ISSUING_HOURS"
    root_ca server-root "Alveola Dev Server Root CA" P-384 "$SERVER_ROOT_HOURS"
    intermediate_ca server-ca "Alveola Dev Server CA" server-root "$ISSUING_HOURS"
    root_ca factory-root "Alveola Dev Factory Root CA" P-384 "$FACTORY_ROOT_HOURS"
    intermediate_ca factory-issuing "Alveola Dev Factory Issuing CA" factory-root "$FACTORY_ISSUING_HOURS"
    provisioner
    log "сертификат сервера localhost"
    step certificate create localhost "$WORK/server.crt" "$WORK/server.key" --profile leaf \
        --kty EC --curve P-256 --san localhost --san host.docker.internal --san 127.0.0.1 \
        --not-after "${ISSUING_HOURS}h" --ca "$WORK/server-ca.crt" --ca-key "$WORK/server-ca.key" \
        --bundle --no-password --insecure
    bundle
    # ca.json центра dev (deploy/compose, сервис step-ca): шаблон
    # deploy/step-ca/ca.json с именами localhost и step-ca, встроенной базой
    # и адресом списка отзыва.
    shopt -u patsub_replacement 2>/dev/null || true
    local cfg names db key
    names='["localhost", "127.0.0.1", "step-ca"]'
    db='{"type": "badgerv2", "dataSource": "/home/step/db"}'
    key="$(cat "$WORK/provisioner.pub.json")"
    cfg="$(cat "$HERE/../step-ca/ca.json")"
    cfg="${cfg//\"@DNS_NAMES@\"/$names}"
    cfg="${cfg//\"@DB@\"/$db}"
    cfg="${cfg//\"@PROVISIONER_KEY@\"/$key}"
    # Список отзыва (R1.1.5): брокер в контейнере забирает его у приложения
    # на машине разработчика (make run, служебный слушатель :9090).
    cfg="${cfg//@CRL_URL@/http://host.docker.internal:9090/pki/device.crl}"
    printf '%s\n' "$cfg" > "$WORK/step-ca.json"
    # Контейнеры step-ca и EMQX работают от uid 1000, а не от пользователя
    # машины разработчика: материал dev читается всеми (он учебный).
    chmod 0644 "$WORK"/*
}

[[ $# -ge 2 ]] || { sed -n '2,/^set -euo/p' "$0" | sed 's/^# \{0,1\}//;/^set -euo/d' >&2; exit 2; }
cmd="$1"
mkdir -p "$2"
WORK="$(cd "$2" && pwd)"
case "$cmd" in
    device-root)     root_ca device-root "Alveola Device Root CA" P-384 "$DEVICE_ROOT_HOURS" ;;
    device-issuing)  intermediate_ca device-issuing "Alveola Device Issuing CA $(date -u +%Y)" device-root "$ISSUING_HOURS" ;;
    server-root)     root_ca server-root "Alveola Server Root CA" P-384 "$SERVER_ROOT_HOURS" ;;
    server-ca)       intermediate_ca server-ca "Alveola Server CA $(date -u +%Y)" server-root "$ISSUING_HOURS" plain ;;
    factory-root)    root_ca factory-root "Alveola Factory Root CA" P-384 "$FACTORY_ROOT_HOURS" ;;
    factory-issuing) intermediate_ca factory-issuing "Alveola Factory Issuing CA $(date -u +%Y)" factory-root "$FACTORY_ISSUING_HOURS" ;;
    provisioner)     provisioner ;;
    bundle)          bundle ;;
    check)           check ;;
    factory-cert)    [[ $# -eq 6 ]] || die "factory-cert DIR CSR DEVICE_ID SERIAL OUT"; factory_cert "$3" "$4" "$5" "$6" ;;
    dev)             dev ;;
    *)               die "неизвестная команда $cmd" ;;
esac
