#!/usr/bin/env bash
#
# Хранилища, брокер, SMTP-заглушка и Keycloak staging (R0.3.9, R0.4.1):
# операторы CloudNativePG и Altinity, секреты, ConfigMap брокера и
# областей Keycloak, манифесты deploy/staging; резервное копирование
# (R0.10.4): cert-manager и Barman Cloud Plugin, ключи и параметры бакета
# копий, ObjectStore; вход (R0.10.5): Ingress-контроллер Traefik и
# ClusterIssuer letsencrypt — как в prod; удостоверяющий центр устройств
# step-ca (R1.1.1): материал PKI из каталога офлайн-процедуры; движок
# авторизации Permify (R1.3.1): база и ключи; политика допуска (R1.8.1):
# Kyverno и политики deploy/policy; пространства имён по
# 12-deployment-plan.md, раздел 1.1, и ArgoCD (R2.1.1). Выполняет администратор
# кластера с административным kubeconfig (R0.0.4, шаг 4) — у конвейера
# нет прав на CRD и кластерные ресурсы. Повторный запуск безопасен: существующие секреты
# не перезаписываются, манифесты применяются заново.
#
# Использование:
#   KUBECONFIG=~/.kube/alveola-staging.yaml \
#   STAGING_DEVICE_CIDRS=203.0.113.0/24 \
#   BACKUP_S3_BUCKET=alveola-<суффикс>-backups-staging \
#   BACKUP_S3_ACCESS_KEY=<access key alveola-backup> BACKUP_S3_SECRET_KEY=<secret key> \
#   FIRMWARE_S3_ACCESS_KEY=<…> FIRMWARE_S3_SECRET_KEY=<…> FIRMWARE_SIGNING_KEYS=<файл ключей> \
#   REGISTRY_URL=cr.selcloud.ru GITHUB_REPOSITORY=<владелец>/<репозиторий> \
#     deploy/staging/install.sh
#
# Переменные:
#   Пространства имён (R2.1.1; 12-deployment-plan.md, раздел 1.1) —
#   deploy/staging/namespaces.yaml, имена постоянны: gateway —
#   приложение, identity — Keycloak и Permify, devices — EMQX,
#   platform-services — step-ca, data — хранилища и копии,
#   notifications — SMTP-заглушка staging. Каждый Secret и ConfigMap
#   создаётся в пространстве имён того, кто его читает (ns_of ниже).
#   До запуска в gateway должен быть секрет забора образов registry-pull
#   (R0.0.4, шаг 6; namespaces.yaml применяется командой из
#   R2.1.1, раздел 3), а права конвейера — deploy/ci/ci-deployer.sh.
#
#   ARGOCD_REPO_URL       репозиторий манифестов ArgoCD (R2.1.1; по
#                         умолчанию https://github.com/<GITHUB_REPOSITORY>.git)
#   ARGOCD_REVISION       ветка, которую синхронизирует приложение staging
#                         (main)
#   ARGOCD_REPO_USERNAME, ARGOCD_REPO_PASSWORD
#                         вход в закрытый репозиторий (токен только
#                         чтения); для открытого — не задаются. Только при
#                         первом запуске: существующий секрет не меняется
#   ARGOCD_IMAGE_TAG      тег образа для первой синхронизации приложения
#                         staging (дальше тег задаёт задание deploy-staging
#                         конвейера, make deploy-staging)
#   STAGING_DEVICE_CIDRS  сети тестовых устройств через запятую: только
#                         им открыт слушатель устройств 8883 (mTLS, R1.1.4);
#                         пусто — балансировщик без ограничения
#                         источников, с предупреждением
#   SKIP_OPERATORS=1      не ставить операторы и Traefik (уже стоят)
#   MANIFESTS             каталог kustomize хранилищ окружения
#                         (deploy/staging; prod — deploy/prod, его
#                         install.sh задаёт сам, R0.10.5)
#   SMTP_USERNAME, SMTP_PASSWORD
#                         вход почтового релея (prod): секрет smtp для
#                         Keycloak и ALVEOLA_SMTP__* приложения; только при
#                         первом запуске, существующие значения не меняются
#   BACKUP_ENV            окружение копий: staging (по умолчанию) или prod;
#                         учебное уничтожение (restore.sh destroy) в prod
#                         отказывает
#   BACKUP_S3_BUCKET      бакет копий окружения (R0.0.4, шаг 8), обязателен
#   BACKUP_S3_ACCESS_KEY, BACKUP_S3_SECRET_KEY
#                         ключи сервисного пользователя alveola-backup:
#                         нужны только при первом запуске (секрет
#                         backup-s3 не перезаписывается); в репозиторий и в
#                         секреты GitHub не попадают (NFR-SEC-3)
#   BACKUP_S3_ENDPOINT    адрес S3 API (https://s3.ru-3.storage.selcloud.ru)
#   BACKUP_S3_REGION      регион подписи запросов (ru-3)
#   BACKUP_S3_FORCE_PATH_STYLE
#                         true — адрес бакета в пути, а не в имени хоста
#                         (false; true — для локального S3 без DNS бакетов)
#   BACKUP_S3_SSE         шифрование на стороне хранилища: AES256 (по
#                         умолчанию) или пусто, если хранилище не
#                         поддерживает SSE-S3 (R0.10.4, раздел 8)
#   PKI_DIR               каталог процедуры PKI устройств (deploy/pki/pki.sh,
#                         R1.1.1) с материалом для кластера: device-root.crt,
#                         device-issuing.crt, device-issuing.key (зашифрован),
#                         device-issuing.password (пароль ключа),
#                         device-ca.pem, factory-ca.pem, provisioner.pub.json,
#                         server-ca.crt и server-ca.key (центр серверов,
#                         R1.1.2), provisioner.key.json (ключ провизионера,
#                         R1.1.3);
#                         обязателен при первом запуске, затем — только для
#                         смены материала (сертификаты обновляются, секрет
#                         ключа step-ca не перезаписывается — 13-runbook.md,
#                         плейбук 4.43). Ключи корней в каталоге быть не
#                         должно: они хранятся только офлайн
#   FIRMWARE_S3_ACCESS_KEY, FIRMWARE_S3_SECRET_KEY
#                         ключ сервисного пользователя хранилища с доступом
#                         к бакету образов прошивки окружения (R1.2.1;
#                         values-<env>.yaml, firmware.bucket; бакет с
#                         версионированием создаётся в панели Selectel);
#                         обязательны при первом запуске после R1.2.1. С
#                         R1.5.2 тем же ключом приложение пишет архивы
#                         выгрузки данных организации в бакет
#                         dataLifecycle.bucket (alveola-exports[-staging],
#                         без версионирования и блокировки объектов,
#                         создаётся в панели Selectel) — пользователю нужен
#                         доступ к обоим бакетам
#   FIRMWARE_SIGNING_KEYS файл с открытыми ключами подписи выпусков
#                         (sb-pub-0.pem и sb-pub-1.pem подряд; R1.0.3,
#                         раздел 4.5.1) — ConfigMap firmware-signing-keys;
#                         обязателен при первом запуске после R1.2.1
#   REGISTRY_URL          реестр образов (cr.selcloud.ru; секрет REGISTRY_URL
#                         репозитория GitHub, R0.0.3): образы платформы —
#                         REGISTRY_URL/alveola/*, их подпись проверяет
#                         политика допуска (R1.8.1); обязателен
#   GITHUB_REPOSITORY     <владелец>/<репозиторий> на GitHub: подпись образа —
#                         от рабочего процесса ci.yml его ветки main (R1.8.1);
#                         обязателен
#   FLAGD_FLAGS_FILE      файл признаков функциональности flagd (R1.8.3) —
#                         ConfigMap flagd-flags, если его ещё нет (по
#                         умолчанию deploy/flagd/flags.json: corporate-sso
#                         выключен всем); существующий не перезаписывается —
#                         перечень организаций меняет администратор
#                         (deploy/flagd/README.md)

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# Пространства имён компонентов (deploy/staging/namespaces.yaml). Имена не
# настраиваются: на них ссылаются сетевые политики, адреса сервисов в
# значениях чарта и проект ArgoCD.
NS_GATEWAY=gateway
NS_IDENTITY=identity
NS_DEVICES=devices
NS_PLATFORM=platform-services
NS_DATA=data
NS_NOTIFICATIONS=notifications
MANIFESTS="${MANIFESTS:-$ROOT/deploy/staging}"
CNPG_VERSION="1.30.1"
ALTINITY_VERSION="0.27.4"
# Barman Cloud Plugin — резервное копирование CloudNativePG (R0.10.4); ему
# нужен cert-manager (TLS между оператором и плагином).
CERT_MANAGER_VERSION="1.21.2"
BARMAN_PLUGIN_VERSION="0.15.1"
# Ingress-контроллер staging и prod (R0.10.5): ingress-nginx без поддержки
# с марта 2026 года; значения — deploy/staging/traefik-values.yaml.
TRAEFIK_CHART_VERSION="41.6.1"
# Kyverno — политика допуска (R1.8.1): подпись образов платформы и права
# конвейера; версия чарта — та же, что KYVERNO_CHART_VERSION в Makefile.
KYVERNO_CHART_VERSION="3.9.1"
# ArgoCD (R2.1.1; 12-deployment-plan.md, раздел 2): чарт argo-cd 10.10.2 —
# Argo CD v3.5.4; значения — deploy/argocd/values.yaml.
ARGOCD_CHART_VERSION="10.10.2"

BACKUP_ENV="${BACKUP_ENV:-staging}"
BACKUP_S3_ENDPOINT="${BACKUP_S3_ENDPOINT:-https://s3.ru-3.storage.selcloud.ru}"
BACKUP_S3_REGION="${BACKUP_S3_REGION:-ru-3}"
BACKUP_S3_FORCE_PATH_STYLE="${BACKUP_S3_FORCE_PATH_STYLE:-false}"
BACKUP_S3_SSE="${BACKUP_S3_SSE-AES256}"
: "${BACKUP_S3_BUCKET:?BACKUP_S3_BUCKET обязателен: бакет копий окружения (R0.0.4, шаг 8)}"
case "$BACKUP_ENV" in staging|prod) ;; *) echo "BACKUP_ENV: staging или prod, а не $BACKUP_ENV" >&2; exit 2 ;; esac
: "${REGISTRY_URL:?REGISTRY_URL обязателен: реестр образов платформы (политика допуска, R1.8.1)}"
: "${GITHUB_REPOSITORY:?GITHUB_REPOSITORY обязателен: <владелец>/<репозиторий>, чей ci.yml подписывает образы (R1.8.1)}"

log() { printf '==> %s\n' "$*" >&2; }

# operator_ha <deployment> <метка=значение> <готовых> — две реплики
# развёртывания в cnpg-system на разных узлах, вытеснение с неготового узла
# через 30 с; ожидание — пока готовых реплик не станет <готовых>.
operator_ha() {
    local k="${2%%=*}" v="${2#*=}"
    kubectl -n cnpg-system patch deployment "$1" --type strategic -p "$(cat <<EOF
{"spec": {"replicas": 2, "template": {"spec": {
  "affinity": {"podAntiAffinity": {"requiredDuringSchedulingIgnoredDuringExecution": [
    {"labelSelector": {"matchLabels": {"$k": "$v"}}, "topologyKey": "kubernetes.io/hostname"}]}},
  "tolerations": [
    {"key": "node.kubernetes.io/not-ready", "operator": "Exists", "effect": "NoExecute", "tolerationSeconds": 30},
    {"key": "node.kubernetes.io/unreachable", "operator": "Exists", "effect": "NoExecute", "tolerationSeconds": 30}]}}}}
EOF
)"
    kubectl -n cnpg-system wait deployment/"$1" --for=jsonpath='{.status.updatedReplicas}'=2 --timeout=300s
    kubectl -n cnpg-system wait deployment/"$1" --for=jsonpath='{.status.readyReplicas}'="$3" --timeout=300s
}

# ns_of — пространство имён Secret и ConfigMap по имени: объект лежит там,
# где его читают (под ссылается только на Secret своего пространства имён).
# Пароли владельцев баз — в data: их читает оператор CloudNativePG
# (managed.roles); Keycloak получает копию своего (keycloak-db) в identity.
ns_of() {
    case "$1" in
        alveola-pg-owner|alveola-pg-app|alveola-ch|redis|keycloak-db|step-ca-db|permify-db|backup-s3|backup-config)
            echo "$NS_DATA" ;;
        emqx|emqx-config)
            echo "$NS_DEVICES" ;;
        keycloak-admin|keycloak-clients|permify|smtp|keycloak-realms|keycloak-theme)
            echo "$NS_IDENTITY" ;;
        step-ca|step-ca-config|step-ca-templates)
            echo "$NS_PLATFORM" ;;
        # Центр серверов — Secret ClusterIssuer server-ca: cert-manager
        # читает его из своего пространства имён (device-endpoint.yaml).
        server-ca)
            echo cert-manager ;;
        alveola-app|alveola-migrate|alveola-publisher|step-ca-provisioner|load-staging|registry-pull|firmware-signing-keys|flagd-flags|device-pki)
            echo "$NS_GATEWAY" ;;
        *) echo "ns_of: пространство имён объекта $1 не задано" >&2; return 1 ;;
    esac
}

# --- 0. Пространства имён (R2.1.1) ------------------------------------------
log "пространства имён (deploy/staging/namespaces.yaml)"
kubectl apply -f "$ROOT/deploy/staging/namespaces.yaml"
kubectl -n "$NS_GATEWAY" get secret registry-pull >/dev/null 2>&1 || {
    echo "нет секрета registry-pull в $NS_GATEWAY: секрет забора образов (R0.0.4, шаг 6) — до install.sh" >&2
    exit 2
}

# --- 1. Операторы (кластерные ресурсы) ---------------------------------
if [[ "${SKIP_OPERATORS:-}" != "1" ]]; then
    log "CloudNativePG $CNPG_VERSION"
    # server-side: объём CRD превышает предел аннотации client-side apply.
    kubectl apply --server-side --force-conflicts -f \
        "https://github.com/cloudnative-pg/cloudnative-pg/releases/download/v${CNPG_VERSION}/cnpg-${CNPG_VERSION}.yaml"
    kubectl -n cnpg-system rollout status deployment/cnpg-controller-manager --timeout=300s

    log "cert-manager $CERT_MANAGER_VERSION"
    kubectl apply -f \
        "https://github.com/cert-manager/cert-manager/releases/download/v${CERT_MANAGER_VERSION}/cert-manager.yaml"
    kubectl -n cert-manager rollout status deployment/cert-manager-webhook --timeout=300s

    log "Barman Cloud Plugin $BARMAN_PLUGIN_VERSION"
    # В пространстве имён оператора (требование плагина); сертификаты ему
    # выпускает cert-manager.
    kubectl apply -f \
        "https://github.com/cloudnative-pg/plugin-barman-cloud/releases/download/v${BARMAN_PLUGIN_VERSION}/manifest.yaml"
    kubectl -n cnpg-system rollout status deployment/barman-cloud --timeout=300s

    # Оператор и плагин — по две реплики на разных узлах (R2.1.2): переключение
    # на реплику PostgreSQL выполняет оператор, а сверку кластера с плагином
    # он не продолжает без ответа плагина («error while interacting with
    # plugins»). Одна реплика на отказавшем узле откладывала переключение на
    # вытеснение пода — 5 минут по умолчанию (учение отказа узла, R2.1.2,
    # раздел 6). Ведущего выбирают оба (--leader-elect в манифестах);
    # допуск на неготовый узел — 30 секунд вместо 300. Оператор отвечает
    # на вебхуки обеими репликами — готовы обе; плагин открывает порт gRPC
    # только ведущей репликой, вторая — горячий резерв, неготовый до
    # перехода аренды (проба готовности — TCP-порт 9090).
    operator_ha cnpg-controller-manager app.kubernetes.io/name=cloudnative-pg 2
    operator_ha barman-cloud app=barman-cloud 1
    # Имя плагина оператор разрешает через CoreDNS кластера: одна реплика
    # CoreDNS на отказавшем узле так же останавливает переключение. CoreDNS
    # — дополнение управляемого Kubernetes, процедура его не меняет, а
    # предупреждает.
    dns_ready="$(kubectl -n kube-system get deployment coredns -o jsonpath='{.status.readyReplicas}' 2>/dev/null || true)"
    if (( ${dns_ready:-0} < 2 )); then
        log "ВНИМАНИЕ: CoreDNS — меньше двух готовых реплик; отказ его узла задержит переключение PostgreSQL (13-runbook.md, 4.24)"
    fi

    log "Altinity ClickHouse Operator $ALTINITY_VERSION"
    kubectl apply -f \
        "https://raw.githubusercontent.com/Altinity/clickhouse-operator/release-${ALTINITY_VERSION}/deploy/operator/clickhouse-operator-install-bundle.yaml"
    kubectl -n kube-system rollout status deployment/clickhouse-operator --timeout=300s

    log "Traefik (чарт ${TRAEFIK_CHART_VERSION})"
    helm upgrade --install traefik traefik --repo https://traefik.github.io/charts \
        --version "$TRAEFIK_CHART_VERSION" -n traefik --create-namespace \
        -f "$ROOT/deploy/staging/traefik-values.yaml" --wait --timeout 5m

    log "Kyverno (чарт ${KYVERNO_CHART_VERSION})"
    helm upgrade --install kyverno kyverno --repo https://kyverno.github.io/kyverno/ \
        --version "$KYVERNO_CHART_VERSION" -n kyverno --create-namespace \
        -f "$ROOT/deploy/policy/kyverno-values.yaml" --wait --timeout 10m

    log "ArgoCD (чарт ${ARGOCD_CHART_VERSION})"
    helm upgrade --install argocd argo-cd --repo https://argoproj.github.io/argo-helm \
        --version "$ARGOCD_CHART_VERSION" -n argocd --create-namespace \
        -f "$ROOT/deploy/argocd/values.yaml" --wait --timeout 10m
fi

# ClusterIssuer — после cert-manager (его CRD); кластерный ресурс, поэтому
# не в kustomize (deploy/staging/cluster-issuer.yaml). Сертификаты api и
# auth окружения выпускает и продлевает cert-manager по аннотациям Ingress.
log "ClusterIssuer letsencrypt"
kubectl apply -f "$ROOT/deploy/staging/cluster-issuer.yaml"

# --- 1а. Политика допуска (R1.8.1) -----------------------------------------
# Под с образом REGISTRY_URL/alveola/* запускается только с подписью и
# подписанным перечнем состава от ci.yml ветки main; Deployment и Job
# конвейера — только с образами реестра и Secret чарта (deploy/policy).
# Сторонние образы хранилищ, брокера и Keycloak политика не затрагивает.
# Первый раз — после того как в окружении работает образ, подписанный
# конвейером (R1.8.1, раздел 3): иначе перезапуск пода прежнего,
# неподписанного образа будет отвергнут. Подписи в закрытом реестре
# Kyverno читает ключом забора образов — копия registry-pull в kyverno.
log "политика допуска: образы ${REGISTRY_URL}/alveola/*, подпись — ${GITHUB_REPOSITORY}"
pull_config="$(kubectl -n "$(ns_of registry-pull)" get secret registry-pull -o 'jsonpath={.data.\.dockerconfigjson}' | base64 -d)"
kubectl -n kyverno create secret generic registry-pull --type=kubernetes.io/dockerconfigjson \
    --from-literal=.dockerconfigjson="$pull_config" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
POLICY_IMAGE_PREFIX="${REGISTRY_URL}/alveola" POLICY_NAMESPACE="$NS_GATEWAY" GITHUB_REPOSITORY="$GITHUB_REPOSITORY" \
    python3 "$ROOT/deploy/policy/render.py" | kubectl apply -f -
for p in imagevalidatingpolicy/alveola-verify-images validatingpolicy/alveola-ci-deployer; do
    kubectl wait --for=jsonpath='{.status.conditionStatus.ready}'=true "$p" --timeout=120s
done

# --- 2. Секреты ----------------------------------------------------------
# Пароли создаются здесь и в репозиторий не попадают. Существующий секрет
# не перезаписывается: смена пароля — отдельная процедура (13-runbook.md).
secret_exists() { kubectl -n "$(ns_of "$1")" get secret "$1" >/dev/null 2>&1; }
secret_value() { kubectl -n "$(ns_of "$1")" get secret "$1" -o "jsonpath={.data.$2}" | base64 -d; }
# ensure_key дописывает ключ в существующий секрет, если его там нет:
# задачи, вводящие новый раздел конфигурации (R0.4.2+), добавляют его
# приложению без пересоздания секрета (существующие значения не меняются).
ensure_key() {
    local secret="$1" key="$2" value="$3"
    if [[ -z "$(kubectl -n "$(ns_of "$secret")" get secret "$secret" -o "jsonpath={.data.${key}}")" ]]; then
        log "секрет $secret: ключ $key"
        kubectl -n "$(ns_of "$secret")" patch secret "$secret" --type merge \
            -p "{\"stringData\":{\"${key}\":\"${value}\"}}"
    fi
}
rand() { openssl rand -hex 24; }
# drop_key удаляет ключ из существующего секрета, если он там есть.
drop_key() {
    local secret="$1" key="$2"
    if secret_exists "$secret" && [[ -n "$(kubectl -n "$(ns_of "$secret")" get secret "$secret" -o "jsonpath={.data.${key//./\\.}}")" ]]; then
        log "секрет $secret: удаление ключа $key"
        kubectl -n "$(ns_of "$secret")" patch secret "$secret" --type json -p "[{\"op\":\"remove\",\"path\":\"/data/${key}\"}]"
    fi
}

if ! secret_exists alveola-pg-owner; then
    log "секрет alveola-pg-owner"
    kubectl -n "$(ns_of alveola-pg-owner)" create secret generic alveola-pg-owner --type=kubernetes.io/basic-auth \
        --from-literal=username=alveola_owner --from-literal=password="$(rand)"
fi
if ! secret_exists alveola-pg-app; then
    log "секрет alveola-pg-app"
    kubectl -n "$(ns_of alveola-pg-app)" create secret generic alveola-pg-app --type=kubernetes.io/basic-auth \
        --from-literal=username=alveola --from-literal=password="$(rand)"
fi
if ! secret_exists alveola-ch; then
    log "секрет alveola-ch"
    kubectl -n "$(ns_of alveola-ch)" create secret generic alveola-ch --from-literal=password="$(rand)"
fi
if ! secret_exists redis; then
    log "секрет redis"
    kubectl -n "$(ns_of redis)" create secret generic redis --from-literal=password="$(rand)"
fi
if ! secret_exists emqx; then
    log "секрет emqx"
    tmp="$(mktemp)"
    trap 'rm -f "$tmp"' EXIT
    printf 'user_id,password,is_superuser\nalveola-ingestion,%s,false\n' "$(rand)" > "$tmp"
    kubectl -n "$(ns_of emqx)" create secret generic emqx \
        --from-literal=node-cookie="$(rand)" \
        --from-literal=dashboard-password="$(rand)" \
        --from-file=auth-bootstrap.csv="$tmp"
fi
# Ключ HTTP API брокера для приложения (R1.1.5): запрет идентификатора
# клиента и разрыв сессии при отзыве сертификата. Формат bootstrap-файла
# EMQX — «ключ:секрет:роль»; брокер читает его при запуске.
ensure_key emqx api-keys "alveola-revoker:$(rand):administrator"

# Keycloak (R0.4.1): владелец базы keycloak, администратор области master
# (только первый запуск) и секреты клиентов областей (подстановки
# KC_*_CLIENT_SECRET, deploy/keycloak/README.md).
if ! secret_exists keycloak-db; then
    log "секрет keycloak-db"
    kubectl -n "$(ns_of keycloak-db)" create secret generic keycloak-db --type=kubernetes.io/basic-auth \
        --from-literal=username=keycloak --from-literal=password="$(rand)"
fi
# Копия для Keycloak (identity): пароль задаётся в одном месте — в data.
kubectl -n "$NS_IDENTITY" create secret generic keycloak-db --type=kubernetes.io/basic-auth \
    --from-literal=username="$(secret_value keycloak-db username)" \
    --from-literal=password="$(secret_value keycloak-db password)" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
if ! secret_exists keycloak-admin; then
    log "секрет keycloak-admin"
    kubectl -n "$(ns_of keycloak-admin)" create secret generic keycloak-admin \
        --from-literal=username=admin --from-literal=password="$(rand)"
fi
if ! secret_exists keycloak-clients; then
    log "секрет keycloak-clients"
    kubectl -n "$(ns_of keycloak-clients)" create secret generic keycloak-clients \
        --from-literal=bff="$(rand)" --from-literal=support="$(rand)" --from-literal=admin="$(rand)"
fi

# Владелец базы stepca удостоверяющего центра устройств (R1.1.1).
if ! secret_exists step-ca-db; then
    log "секрет step-ca-db"
    kubectl -n "$(ns_of step-ca-db)" create secret generic step-ca-db --type=kubernetes.io/basic-auth \
        --from-literal=username=step_ca --from-literal=password="$(rand)"
fi

# Владелец базы permify движка авторизации (R1.3.1).
if ! secret_exists permify-db; then
    log "секрет permify-db"
    kubectl -n "$(ns_of permify-db)" create secret generic permify-db --type=kubernetes.io/basic-auth \
        --from-literal=username=permify --from-literal=password="$(rand)"
fi

# Секреты приложения собираются из секретов хранилищ: пароль задаётся в
# одном месте. TLS к PostgreSQL CloudNativePG включает сам (sslmode=require).
owner_pw="$(secret_value alveola-pg-owner password)"
app_pw="$(secret_value alveola-pg-app password)"
ch_pw="$(secret_value alveola-ch password)"
mqtt_pw="$(secret_value emqx auth-bootstrap\\.csv | awk -F, '$1 == "alveola-ingestion" {print $2}')"
pg_host="alveola-pg-rw.${NS_DATA}.svc"

# Permify (R1.3.1): адрес его базы и заранее выданные ключи — app (serve и
# задача миграций: проверки и схема) и publisher (публикаторы отношений,
# R1.3.2). Permify принимает любой ключ перечня preshared-keys.
if ! secret_exists permify; then
    log "секрет permify"
    permify_app="$(rand)"
    permify_publisher="$(rand)"
    kubectl -n "$(ns_of permify)" create secret generic permify \
        --from-literal=database-uri="postgres://permify:$(secret_value permify-db password)@${pg_host}:5432/permify?sslmode=require" \
        --from-literal=app-key="$permify_app" \
        --from-literal=publisher-key="$permify_publisher" \
        --from-literal=preshared-keys="${permify_app},${permify_publisher}"
fi

if ! secret_exists alveola-app; then
    log "секрет alveola-app"
    kubectl -n "$(ns_of alveola-app)" create secret generic alveola-app \
        --from-literal=ALVEOLA_PG__DSN="postgres://alveola:${app_pw}@${pg_host}:5432/alveola?sslmode=require" \
        --from-literal=ALVEOLA_CH__PASSWORD="$ch_pw" \
        --from-literal=ALVEOLA_MQTT__PASSWORD="$mqtt_pw" \
        --from-literal=ALVEOLA_CRYPTO__MASTER_KEY="$(openssl rand -base64 32)"
fi
# Секрет токенов устройств (R0.3.3) удалён задачей R1.1.4: устройства
# аутентифицируются только сертификатом. Ключ удаляется из секретов,
# созданных раньше: неизвестный ALVEOLA_MQTT__DEVICE_TOKEN_SECRET —
# отказ запуска приложения (00-conventions.md, раздел 5). Запускать до
# выката образа R1.1.4.
drop_key alveola-app ALVEOLA_MQTT__DEVICE_TOKEN_SECRET
drop_key emqx device-token-secret
# Вход через BFF (R0.4.2): секрет клиента alveola-bff и пароль Redis
# (хранилище сессий).
ensure_key alveola-app ALVEOLA_OIDC__CLIENT_SECRET "$(secret_value keycloak-clients bff)"
ensure_key alveola-app ALVEOLA_REDIS__PASSWORD "$(secret_value redis password)"
# Вход в консоль поддержки через BFF (R1.4.1): секрет клиента alveola-support.
ensure_key alveola-app ALVEOLA_OIDC__PLATFORM_CLIENT_SECRET "$(secret_value keycloak-clients support)"
# Административный API Keycloak (R0.4.3): секрет клиента alveola-admin.
ensure_key alveola-app ALVEOLA_KEYCLOAK_ADMIN__CLIENT_SECRET "$(secret_value keycloak-clients admin)"
# Ключ имитовставки кодов привязки устройств (R0.5.1). Создаётся один раз:
# смена ключа делает недействительными все выпущенные коды.
ensure_key alveola-app ALVEOLA_CRYPTO__HMAC_KEY "$(openssl rand -base64 32)"
# Отзыв сертификатов устройств (R1.1.5): ключ HTTP API брокера — тот же,
# что в bootstrap-файле emqx (секрет emqx, ключ api-keys).
api_key_line="$(secret_value emqx api-keys)"
ensure_key alveola-app ALVEOLA_PROVISIONING__BROKER_API_KEY "$(cut -d: -f1 <<<"$api_key_line")"
ensure_key alveola-app ALVEOLA_PROVISIONING__BROKER_API_SECRET "$(cut -d: -f2 <<<"$api_key_line")"
# Обновление прошивки по воздуху (R1.2.1): ключ доступа к бакету образов
# (Secret приложения) и открытые ключи подписи выпусков (ConfigMap). Без
# них под с firmware.enabled не стартует (конфигурация отвергается),
# поэтому install.sh запускается ДО выката образа R1.2.1.
if [[ -n "${FIRMWARE_S3_ACCESS_KEY:-}" ]]; then
    ensure_key alveola-app ALVEOLA_OBJECTSTORE__ACCESS_KEY "$FIRMWARE_S3_ACCESS_KEY"
    ensure_key alveola-app ALVEOLA_OBJECTSTORE__SECRET_KEY "${FIRMWARE_S3_SECRET_KEY:?FIRMWARE_S3_SECRET_KEY обязателен вместе с FIRMWARE_S3_ACCESS_KEY}"
fi
[[ -n "$(kubectl -n "$(ns_of alveola-app)" get secret alveola-app -o 'jsonpath={.data.ALVEOLA_OBJECTSTORE__ACCESS_KEY}')" ]] || \
    { echo "FIRMWARE_S3_ACCESS_KEY и FIRMWARE_S3_SECRET_KEY обязательны: ключ бакета образов прошивки (R1.2.1)" >&2; exit 2; }
if [[ -n "${FIRMWARE_SIGNING_KEYS:-}" ]]; then
    [[ "$(grep -c 'BEGIN PUBLIC KEY' "$FIRMWARE_SIGNING_KEYS")" -ge 1 ]] || \
        { echo "FIRMWARE_SIGNING_KEYS: ожидаются открытые ключи PEM (sb-pub-*.pem)" >&2; exit 2; }
    ! grep -q 'PRIVATE KEY' "$FIRMWARE_SIGNING_KEYS" || \
        { echo "FIRMWARE_SIGNING_KEYS: закрытый ключ подписи хранится только офлайн (R1.0.3, раздел 4.5.1)" >&2; exit 2; }
    log "ConfigMap firmware-signing-keys"
    kubectl -n "$(ns_of firmware-signing-keys)" create configmap firmware-signing-keys \
        --from-file=signing-keys.pem="$FIRMWARE_SIGNING_KEYS" \
        --dry-run=client -o yaml | kubectl apply -f -
fi
kubectl -n "$(ns_of firmware-signing-keys)" get configmap firmware-signing-keys >/dev/null 2>&1 || \
    { echo "FIRMWARE_SIGNING_KEYS обязателен при первом запуске: открытые ключи подписи выпусков (R1.2.1)" >&2; exit 2; }
# Признаки функциональности flagd (R1.8.3, templates/flagd.yaml чарта):
# файл признаков — ConfigMap flagd-flags. Создаётся один раз: дальше
# перечень организаций признака corporate-sso меняет администратор, и
# повторный запуск install.sh не должен возвращать его к файлу
# репозитория. Без ConfigMap под flagd не стартует, поэтому install.sh
# запускается ДО выката образа R1.8.3.
if ! kubectl -n "$(ns_of flagd-flags)" get configmap flagd-flags >/dev/null 2>&1; then
    log "ConfigMap flagd-flags"
    kubectl -n "$(ns_of flagd-flags)" create configmap flagd-flags \
        --from-file=flags.json="${FLAGD_FLAGS_FILE:-$ROOT/deploy/flagd/flags.json}"
fi
# Ключ app движка авторизации (R1.3.1): проверки прав процесса serve.
ensure_key alveola-app ALVEOLA_PERMIFY__TOKEN "$(secret_value permify app-key)"
# Ключ вебхука Alertmanager сводки состояния платформы (R1.7.2): его же
# Alertmanager кластерного стека передаёт в заголовке Authorization
# (deploy/monitoring/alertmanager/alveola.yaml); значение —
# kubectl -n gateway get secret alveola-app -o jsonpath='{.data.ALVEOLA_STATUS__WEBHOOK_TOKEN}' | base64 -d.
ensure_key alveola-app ALVEOLA_STATUS__WEBHOOK_TOKEN "$(openssl rand -hex 32)"
if ! secret_exists alveola-migrate; then
    log "секрет alveola-migrate"
    owner_dsn="postgres://alveola_owner:${owner_pw}@${pg_host}:5432/alveola?sslmode=require"
    kubectl -n "$(ns_of alveola-migrate)" create secret generic alveola-migrate \
        --from-literal=ALVEOLA_PG__MIGRATE_DSN="$owner_dsn" \
        --from-literal=ALVEOLA_PG__DSN="$owner_dsn" \
        --from-literal=ALVEOLA_CH__PASSWORD="$ch_pw"
fi
# Публикаторы отношений движка авторизации (R1.3.2): свой секрет с ключом
# publisher Permify — секрет приложения alveola-app им не выдаётся. Мастер-ключ
# — очередь неразобранных (дефектные записи отношений); секрет клиента BFF —
# только для проверки конфигурации (тот же config, что у serve).
if ! secret_exists alveola-publisher; then
    log "секрет alveola-publisher"
    kubectl -n "$(ns_of alveola-publisher)" create secret generic alveola-publisher \
        --from-literal=ALVEOLA_PG__DSN="postgres://alveola:${app_pw}@${pg_host}:5432/alveola?sslmode=require" \
        --from-literal=ALVEOLA_CRYPTO__MASTER_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__MASTER_KEY)" \
        --from-literal=ALVEOLA_PERMIFY__TOKEN="$(secret_value permify publisher-key)" \
        --from-literal=ALVEOLA_OIDC__CLIENT_SECRET="$(secret_value keycloak-clients bff)"
fi
# Задача миграций получает тот же config чарта, что и serve (R0.3.9), а с
# адресом возврата BFF (oidc.redirect_url) проверка конфигурации требует
# и секрет клиента: без него alveola migrate отказывает при загрузке
# конфигурации, и выкат не проходит хук миграций.
ensure_key alveola-migrate ALVEOLA_OIDC__CLIENT_SECRET "$(secret_value keycloak-clients bff)"
# Адрес возврата консоли (oidc.platform_redirect_url, R1.4.1) в том же
# config требует и секрета клиента alveola-support — у задачи миграций и у
# публикаторов отношений тоже. Запускать до выката образа R1.4.1.
ensure_key alveola-migrate ALVEOLA_OIDC__PLATFORM_CLIENT_SECRET "$(secret_value keycloak-clients support)"
ensure_key alveola-publisher ALVEOLA_OIDC__PLATFORM_CLIENT_SECRET "$(secret_value keycloak-clients support)"
# Ключи задачи миграций (R0.10.8): миграция 0100803 переносит адреса
# учётных записей в шифротекст ключом организации и имитовставку — теми же
# ключами, что у приложения (копии значений alveola-app).
ensure_key alveola-migrate ALVEOLA_CRYPTO__MASTER_KEY "$(secret_value alveola-app ALVEOLA_CRYPTO__MASTER_KEY)"
ensure_key alveola-migrate ALVEOLA_CRYPTO__HMAC_KEY "$(secret_value alveola-app ALVEOLA_CRYPTO__HMAC_KEY)"
# Схему отношений в Permify записывает задача миграций (alveola migrate
# permify, R1.3.1) ключом app.
ensure_key alveola-migrate ALVEOLA_PERMIFY__TOKEN "$(secret_value permify app-key)"

# С R1.1.4 подготовка выпускает операционные сертификаты устройств
# модулем выпуска (провизионер step-ca, port-forward к step-ca) вместо
# токенов. Секрет создаётся после step-ca-provisioner (раздел 3б).

# --- 2а. Резервное копирование (R0.10.4) ----------------------------------
# Ключи S3 — только здесь, в Secret кластера (R0.0.4, шаг 8): ни в
# репозитории, ни в секретах GitHub (раннеры вне РФ, NFR-SEC-3). Параметры
# бакета — ConfigMap backup-config: их читают clickhouse-backup и задания
# backup.yaml; тот же бакет — в ObjectStore для CloudNativePG.
if ! secret_exists backup-s3; then
    : "${BACKUP_S3_ACCESS_KEY:?BACKUP_S3_ACCESS_KEY обязателен при первом запуске (ключ alveola-backup)}"
    : "${BACKUP_S3_SECRET_KEY:?BACKUP_S3_SECRET_KEY обязателен при первом запуске}"
    log "секрет backup-s3"
    kubectl -n "$(ns_of backup-s3)" create secret generic backup-s3 \
        --from-literal=ACCESS_KEY_ID="$BACKUP_S3_ACCESS_KEY" \
        --from-literal=ACCESS_SECRET_KEY="$BACKUP_S3_SECRET_KEY" \
        --from-literal=REGION="$BACKUP_S3_REGION"
fi
log "ConfigMap backup-config"
kubectl -n "$(ns_of backup-config)" create configmap backup-config \
    --from-literal=BACKUP_ENV="$BACKUP_ENV" \
    --from-literal=BACKUP_S3_BUCKET="$BACKUP_S3_BUCKET" \
    --from-literal=BACKUP_S3_ENDPOINT="$BACKUP_S3_ENDPOINT" \
    --from-literal=BACKUP_S3_REGION="$BACKUP_S3_REGION" \
    --from-literal=BACKUP_S3_FORCE_PATH_STYLE="$BACKUP_S3_FORCE_PATH_STYLE" \
    --from-literal=BACKUP_S3_SSE="$BACKUP_S3_SSE" \
    --dry-run=client -o yaml | kubectl apply -f -

# ObjectStore — до манифестов: Cluster ссылается на него с первого запуска,
# и архиватор WAL без него не работает. Окно восстановления barman — 34
# дня: старейшая хранимая копия — последняя перед точкой окна, то есть
# моложе 35 дней (M-73) при суточном расписании; файлы старше окна barman
# удаляет сам, а неактуальные версии в бакете с версионированием —
# задание backup-prune (backup.yaml).
encryption=""
if [[ -n "$BACKUP_S3_SSE" ]]; then
    encryption="encryption: ${BACKUP_S3_SSE}"
fi
log "ObjectStore alveola-backups → s3://${BACKUP_S3_BUCKET}/postgres"
kubectl -n "$NS_DATA" apply -f - <<YAML
apiVersion: barmancloud.cnpg.io/v1
kind: ObjectStore
metadata:
  name: alveola-backups
spec:
  retentionPolicy: "34d"
  configuration:
    destinationPath: "s3://${BACKUP_S3_BUCKET}/postgres"
    endpointURL: "${BACKUP_S3_ENDPOINT}"
    s3Credentials:
      accessKeyId: {name: backup-s3, key: ACCESS_KEY_ID}
      secretAccessKey: {name: backup-s3, key: ACCESS_SECRET_KEY}
      region: {name: backup-s3, key: REGION}
    wal:
      compression: gzip
      maxParallel: 2
      ${encryption}
    data:
      compression: gzip
      jobs: 2
      ${encryption}
  instanceSidecarConfiguration:
    resources:
      requests: {cpu: 50m, memory: 128Mi}
      limits: {cpu: "1", memory: 512Mi}
YAML

# Почтовый релей с входом (prod, R0.10.5): Keycloak берёт вход из секрета
# smtp (deploy/prod), приложение — из своего секрета.
if [[ -n "${SMTP_PASSWORD:-}" ]]; then
    : "${SMTP_USERNAME:?SMTP_USERNAME обязателен вместе с SMTP_PASSWORD}"
    if ! secret_exists smtp; then
        log "секрет smtp"
        kubectl -n "$(ns_of smtp)" create secret generic smtp --type=kubernetes.io/basic-auth \
            --from-literal=username="$SMTP_USERNAME" --from-literal=password="$SMTP_PASSWORD"
    fi
    ensure_key alveola-app ALVEOLA_SMTP__USERNAME "$SMTP_USERNAME"
    ensure_key alveola-app ALVEOLA_SMTP__PASSWORD "$SMTP_PASSWORD"
fi

# --- 3. Конфигурация брокера — из deploy/emqx, как в dev и тестах --------
log "ConfigMap emqx-config"
kubectl -n "$(ns_of emqx-config)" create configmap emqx-config \
    --from-file=emqx.conf="$ROOT/deploy/emqx/emqx.conf" \
    --from-file=acl.conf="$ROOT/deploy/emqx/acl.conf" \
    --dry-run=client -o yaml | kubectl apply -f -

# --- 3а. Области Keycloak — из deploy/keycloak, как в dev и тестах --------
log "ConfigMap keycloak-realms, keycloak-theme"
kubectl -n "$(ns_of keycloak-realms)" create configmap keycloak-realms \
    --from-file=alveola-realm.json="$ROOT/deploy/keycloak/alveola-realm.json" \
    --from-file=alveola-platform-realm.json="$ROOT/deploy/keycloak/alveola-platform-realm.json" \
    --dry-run=client -o yaml | kubectl apply -f -
# Тема входа alveola (R1.8.6): ссылка на политику обработки ПДн. Ключи
# ConfigMap плоские, раскладка каталога темы — в items тома keycloak.yaml.
THEME="$ROOT/deploy/keycloak/themes/alveola/login"
kubectl -n "$(ns_of keycloak-theme)" create configmap keycloak-theme \
    --from-file=theme.properties="$THEME/theme.properties" \
    --from-file=footer.ftl="$THEME/footer.ftl" \
    --from-file=messages_ru.properties="$THEME/messages/messages_ru.properties" \
    --from-file=messages_en.properties="$THEME/messages/messages_en.properties" \
    --dry-run=client -o yaml | kubectl apply -f -

# --- 3б. PKI устройств и step-ca (R1.1.1) ---------------------------------
# Материал — из каталога офлайн-процедуры deploy/pki/pki.sh (PKI_DIR):
# сертификаты корня и промежуточного центра устройств, наборы доверия
# брокера (device-ca.pem) и точки входа устройств (factory-ca.pem), открытый
# ключ провизионера — ConfigMap device-pki; ключ промежуточного центра и его
# пароль — Secret step-ca (не перезаписывается). ca.json заполняется из
# шаблона deploy/step-ca/ca.json при каждом запуске (в нём пароль базы —
# поэтому Secret step-ca-config).
#
# device-pki читают три пространства имён (R2.1.1): gateway (точка входа
# устройств — factory-ca.pem, отзыв — device-root.crt), devices (брокер —
# device-ca.pem) и platform-services (step-ca — корень и промежуточный
# центр); ConfigMap — открытые данные, копия в каждом.
PKI_NAMESPACES=("$NS_GATEWAY" "$NS_DEVICES" "$NS_PLATFORM")
if [[ -n "${PKI_DIR:-}" ]]; then
    for f in device-root.crt device-issuing.crt device-ca.pem factory-ca.pem server-root.crt provisioner.pub.json; do
        [[ -f "$PKI_DIR/$f" ]] || { echo "PKI_DIR: нет $f (deploy/pki/pki.sh)" >&2; exit 2; }
    done
    for f in device-root.key server-root.key factory-root.key; do
        [[ ! -e "$PKI_DIR/$f" ]] || { echo "PKI_DIR: $f — ключ корня хранится только офлайн (13-runbook.md, плейбук 4.43)" >&2; exit 2; }
    done
    for ns in "${PKI_NAMESPACES[@]}"; do
        log "ConfigMap device-pki ($ns)"
        kubectl -n "$ns" create configmap device-pki \
            --from-file=device-root.crt="$PKI_DIR/device-root.crt" \
            --from-file=device-issuing.crt="$PKI_DIR/device-issuing.crt" \
            --from-file=device-ca.pem="$PKI_DIR/device-ca.pem" \
            --from-file=factory-ca.pem="$PKI_DIR/factory-ca.pem" \
            --from-file=server-root.crt="$PKI_DIR/server-root.crt" \
            --from-file=provisioner.pub.json="$PKI_DIR/provisioner.pub.json" \
            --dry-run=client -o yaml | kubectl apply -f -
    done
fi
for ns in "${PKI_NAMESPACES[@]}"; do
    kubectl -n "$ns" get configmap device-pki >/dev/null 2>&1 || \
        { echo "PKI_DIR обязателен при первом запуске: материал PKI устройств в $ns (deploy/pki/pki.sh)" >&2; exit 2; }
done
if ! secret_exists step-ca; then
    : "${PKI_DIR:?PKI_DIR обязателен при первом запуске: ключ промежуточного центра устройств}"
    for f in device-issuing.key device-issuing.password; do
        [[ -f "$PKI_DIR/$f" ]] || { echo "PKI_DIR: нет $f" >&2; exit 2; }
    done
    log "секрет step-ca"
    kubectl -n "$(ns_of step-ca)" create secret generic step-ca \
        --from-file=device-issuing.key="$PKI_DIR/device-issuing.key" \
        --from-file=password="$PKI_DIR/device-issuing.password"
fi
# Центр серверов (R1.1.2): ClusterIssuer cert-manager server-ca выпускает
# от него сертификаты точки входа устройств и брокера (device-endpoint.yaml);
# Secret — в пространстве имён cert-manager (R2.1.1). Ключ — без пароля
# (pki.sh server-ca): cert-manager читает его открытым.
if ! secret_exists server-ca; then
    : "${PKI_DIR:?PKI_DIR обязателен при первом запуске: центр серверов (server-ca.crt, server-ca.key)}"
    log "секрет server-ca"
    kubectl -n "$(ns_of server-ca)" create secret tls server-ca \
        --cert="$PKI_DIR/server-ca.crt" --key="$PKI_DIR/server-ca.key"
fi
# Ключ провизионера step-ca (R1.1.3): им приложение подписывает
# одноразовые токены выпуска и отзыва; открытая часть — в ca.json.
if ! secret_exists step-ca-provisioner; then
    : "${PKI_DIR:?PKI_DIR обязателен при первом запуске: ключ провизионера (provisioner.key.json)}"
    log "секрет step-ca-provisioner"
    kubectl -n "$(ns_of step-ca-provisioner)" create secret generic step-ca-provisioner \
        --from-file=provisioner.key.json="$PKI_DIR/provisioner.key.json"
fi
log "ConfigMap step-ca-templates"
kubectl -n "$(ns_of step-ca-templates)" create configmap step-ca-templates \
    --from-file=device.tpl="$ROOT/deploy/step-ca/device.tpl" \
    --dry-run=client -o yaml | kubectl apply -f -
# Имена центра: сервис внутри кластера и localhost — для kubectl
# port-forward (подготовка нагрузочного стенда, R0.10.3). По имени из
# адреса центра (provisioning.ca_url) центр проверяет аудиторию токена.
step_ca_names='["step-ca", "step-ca.'"$NS_PLATFORM"'.svc", "step-ca.'"$NS_PLATFORM"'.svc.cluster.local", "localhost", "127.0.0.1"]'
step_ca_db='{"type": "postgresql", "dataSource": "postgresql://step_ca:'"$(secret_value step-ca-db password)"'@'"$pg_host"':5432/?sslmode=require", "database": "stepca"}'
step_ca_key="$(kubectl -n "$NS_PLATFORM" get configmap device-pki -o 'jsonpath={.data.provisioner\.pub\.json}')"
# Подстановка без sed: значения содержат «/» и «&» (bash 5.2 трактует «&»
# в замене как найденный текст — patsub_replacement выключается).
shopt -u patsub_replacement 2>/dev/null || true
ca_json="$(cat "$ROOT/deploy/step-ca/ca.json")"
ca_json="${ca_json//\"@DNS_NAMES@\"/$step_ca_names}"
ca_json="${ca_json//\"@DB@\"/$step_ca_db}"
ca_json="${ca_json//\"@PROVISIONER_KEY@\"/$step_ca_key}"
# Адрес списка отзыва в сертификатах устройств (R1.1.5): служебный слушатель
# приложения (Service alveola, порт ops) — брокер забирает список у
# приложения, а не у центра (одна реплика). С R2.1.1 брокер — в devices, а
# приложение — в gateway; адрес не меняется (он зашит в выпущенные
# сертификаты и в IDP списка), имя alveola в devices — псевдоним сервиса
# приложения (ExternalName, deploy/staging/emqx.yaml).
ca_json="${ca_json//@CRL_URL@/http://alveola:9090/pki/device.crl}"
log "секрет step-ca-config"
kubectl -n "$(ns_of step-ca-config)" create secret generic step-ca-config --from-literal=ca.json="$ca_json" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null

# --- 4. Манифесты -------------------------------------------------------
log "манифесты ${MANIFESTS#"$ROOT"/}"
kubectl apply -k "$MANIFESTS"

# Перезапуск брокера при смене конфигурации: хеш файлов — в аннотации
# шаблона пода (смена ConfigMap сама под не перезапускает).
config_sha="$(cat "$ROOT/deploy/emqx/emqx.conf" "$ROOT/deploy/emqx/acl.conf" | openssl dgst -sha256 | awk '{print $NF}')"
kubectl -n "$NS_DEVICES" patch statefulset emqx --type merge \
    -p "{\"spec\":{\"template\":{\"metadata\":{\"annotations\":{\"alveola.ru/config-sha256\":\"${config_sha}\"}}}}}"

# Ключи подготовки нагрузочного стенда (R0.10.3) для задания load-staging
# конвейера (R0.10.5) — только в staging, где данные синтетические:
# учётная запись конвейера ci-deployer читает из Secret только этот
# (R0.0.4, шаг 7) — без мастер-ключа, ключей S3 копий и паролей
# хранилищ. В prod секрета нет, и конвейер Secret не читает вовсе. С
# R1.1.4 вместо секрета токенов — ключ провизионера step-ca (выпуск
# сертификатов устройств подготовки).
if [[ "$BACKUP_ENV" == "staging" ]]; then
    log "секрет load-staging"
    kubectl -n "$(ns_of load-staging)" create secret generic load-staging \
        --from-literal=ALVEOLA_PG__DSN="$(secret_value alveola-app ALVEOLA_PG__DSN)" \
        --from-literal=ALVEOLA_CRYPTO__HMAC_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__HMAC_KEY)" \
        --from-literal=provisioner.key.json="$(secret_value step-ca-provisioner 'provisioner\.key\.json')" \
        --dry-run=client -o yaml | kubectl apply -f - >/dev/null
fi

# Перезапуск step-ca при смене конфигурации, шаблона или материала.
step_ca_sha="$( (printf '%s' "$ca_json"; cat "$ROOT/deploy/step-ca/device.tpl"; \
    kubectl -n "$NS_PLATFORM" get configmap device-pki -o yaml) | openssl dgst -sha256 | awk '{print $NF}')"
kubectl -n "$NS_PLATFORM" patch deployment step-ca --type merge \
    -p "{\"spec\":{\"template\":{\"metadata\":{\"annotations\":{\"alveola.ru/config-sha256\":\"${step_ca_sha}\"}}}}}"

if [[ -n "${STAGING_DEVICE_CIDRS:-}" ]]; then
    ranges="$(printf '"%s",' ${STAGING_DEVICE_CIDRS//,/ })"
    kubectl -n "$NS_DEVICES" patch service emqx-devices --type merge \
        -p "{\"spec\":{\"loadBalancerSourceRanges\":[${ranges%,}]}}"
else
    log "ВНИМАНИЕ: STAGING_DEVICE_CIDRS не задан — слушатель устройств 8883 открыт любому адресу (защищён mTLS)"
fi

# --- 4а. ArgoCD: проект и приложение (R2.1.1) ------------------------------
# Репозиторий манифестов — этот репозиторий; приложение staging следит за
# веткой ARGOCD_REVISION. В prod приложения нет (до R2.5.7 — синее-зелёное
# развёртывание scripts/blue-green.sh), проект ставится в обоих
# окружениях: состав кластера одинаков.
ARGOCD_REPO_URL="${ARGOCD_REPO_URL:-https://github.com/${GITHUB_REPOSITORY}.git}"
ARGOCD_REVISION="${ARGOCD_REVISION:-main}"
if [[ -n "${ARGOCD_REPO_PASSWORD:-}" ]] && ! kubectl -n argocd get secret alveola-repo >/dev/null 2>&1; then
    : "${ARGOCD_REPO_USERNAME:?ARGOCD_REPO_USERNAME обязателен вместе с ARGOCD_REPO_PASSWORD}"
    log "секрет репозитория ArgoCD alveola-repo"
    kubectl -n argocd create secret generic alveola-repo \
        --from-literal=type=git --from-literal=url="$ARGOCD_REPO_URL" \
        --from-literal=username="$ARGOCD_REPO_USERNAME" --from-literal=password="$ARGOCD_REPO_PASSWORD"
    kubectl -n argocd label secret alveola-repo argocd.argoproj.io/secret-type=repository >/dev/null
fi
argocd_render() {
    local text
    text="$(cat "$1")"
    text="${text//@REPO_URL@/$ARGOCD_REPO_URL}"
    text="${text//@REVISION@/$ARGOCD_REVISION}"
    text="${text//@IMAGE_REPOSITORY@/${REGISTRY_URL}/alveola/alveola}"
    text="${text//@IMAGE_TAG@/${2:-}}"
    printf '%s\n' "$text"
}
log "ArgoCD: проект alveola ($ARGOCD_REPO_URL)"
argocd_render "$ROOT/deploy/argocd/project.yaml" | kubectl apply -f -
if [[ "$BACKUP_ENV" == "staging" ]]; then
    # Тег — тот, что уже выкачен (его задаёт конвейер), либо
    # ARGOCD_IMAGE_TAG; без тега чарт не отрисовывается, и приложение ждёт
    # первого выката конвейера.
    tag="$(kubectl -n argocd get application alveola \
        -o 'jsonpath={.spec.source.helm.parameters[?(@.name=="image.tag")].value}' 2>/dev/null || true)"
    tag="${ARGOCD_IMAGE_TAG:-$tag}"
    log "ArgoCD: приложение alveola (ветка ${ARGOCD_REVISION}, тег ${tag:-не задан})"
    argocd_render "$ROOT/deploy/argocd/staging/application.yaml" "$tag" | kubectl apply -f -
fi

# --- 5. Готовность -------------------------------------------------------
log "ожидание готовности"
kubectl -n "$NS_DATA" wait cluster.postgresql.cnpg.io/alveola-pg --for=condition=Ready --timeout=600s
kubectl -n "$NS_DEVICES" rollout status statefulset/emqx --timeout=300s
kubectl -n "$NS_DATA" rollout status statefulset/redis --timeout=300s
# SMTP-заглушка — только в staging (в prod её нет, deploy/prod).
if kubectl -n "$NS_NOTIFICATIONS" get deployment mailpit >/dev/null 2>&1; then
    kubectl -n "$NS_NOTIFICATIONS" rollout status deployment/mailpit --timeout=300s
fi
kubectl -n "$NS_IDENTITY" rollout status deployment/keycloak --timeout=600s
kubectl -n "$NS_PLATFORM" rollout status deployment/step-ca --timeout=300s
# ClickHouse (R2.1.3): Keeper из трёх узлов и кластер 2 шарда × 2 реплики;
# узлы кластера стартуют после кворума Keeper (реплицируемым таблицам
# миграций он нужен с первой минуты).
for kind in chk chi; do
    for _ in $(seq 1 120); do
        status="$(kubectl -n "$NS_DATA" get "$kind" alveola -o jsonpath='{.status.status}' 2>/dev/null || true)"
        [[ "$status" == "Completed" ]] && break
        sleep 5
    done
    [[ "$status" == "Completed" ]] || { echo "${kind} alveola не готов: ${status:-нет статуса}" >&2; exit 1; }
done
kubectl -n "$NS_DATA" wait pod -l clickhouse-keeper.altinity.com/chk=alveola --for=condition=Ready --timeout=300s
kubectl -n "$NS_DATA" wait pod -l clickhouse.altinity.com/chi=alveola --for=condition=Ready --timeout=600s
# Каждый узел видит в remote_servers все узлы кластера: оператор дописывает
# их по мере создания, сервер перечитывает конфигурацию через секунды, а
# миграции ON CLUSTER (задача выката) достаются только известным узлам.
ch_pods="$(kubectl -n "$NS_DATA" get pod -l clickhouse.altinity.com/chi=alveola -o name)"
ch_want="$(wc -l <<<"$ch_pods" | tr -d ' ')"
for _ in $(seq 1 120); do
    ch_ok=1
    for p in $ch_pods; do
        n="$(kubectl -n "$NS_DATA" exec "${p#pod/}" -c clickhouse -- clickhouse-client -q \
            "SELECT count() FROM system.clusters WHERE cluster = 'alveola'" 2>/dev/null || echo 0)"
        [[ "$n" == "$ch_want" ]] || { ch_ok=0; break; }
    done
    ((ch_ok)) && break
    sleep 5
done
((ch_ok)) || { echo "узлы ClickHouse не видят всех ${ch_want} узлов кластера" >&2; exit 1; }
if [[ "$BACKUP_ENV" == "staging" ]]; then
    log "готово: хранилища и Keycloak staging работают; приложение — ArgoCD alveola (make deploy-staging задаёт тег образа)"
else
    log "готово: хранилища и Keycloak prod работают; приложение — make deploy-prod (scripts/blue-green.sh)"
fi
