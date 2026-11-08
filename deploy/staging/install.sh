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
# 12-deployment-plan.md, раздел 1.1, и ArgoCD (R2.1.1); сервисная сетка
# Istio ambient, OpenBao и External Secrets Operator — секреты окружения
# хранит OpenBao (R2.1.4); шина событий (R2.2.1): оператор Strimzi и
# кластер Kafka. Выполняет администратор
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
#   notifications — SMTP-заглушка staging и RabbitMQ (R2.4.1), telemetry — Kafka (R2.2.1;
#   оператор Strimzi — в собственном пространстве имён strimzi). Каждый Secret и ConfigMap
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
#   ROLLOUTS_PLUGIN_BASE_URL
#                         каталог файлов плагина Gateway API Argo Rollouts
#                         вместо выпуска на GitHub (зеркало; sha256 сверяет
#                         контроллер, раздел 1в)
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
#   OPENBAO_INIT_FILE     файл вывода инициализации OpenBao (R2.1.4): ключи
#                         восстановления и корневой токен — только у
#                         администратора, в кластер не записываются (по
#                         умолчанию ~/alveola-ops/openbao-init-<BACKUP_ENV>.json).
#                         Первый запуск создаёт его (файла быть не должно),
#                         следующие читают из него токен
#   OPENBAO_UNSEAL_FILE   офлайн-копия ключа распечатывания OpenBao (по
#                         умолчанию <OPENBAO_INIT_FILE без .json>.unseal-key):
#                         создаётся вместе с Secret openbao-unseal; нет
#                         Secret, а файл есть — Secret создаётся из файла
#                         (новый кластер, восстановление снимка, 4.45)
#   SKIP_MESH=1           не ставить Gateway API, Istio и External Secrets
#                         Operator (уже стоят; повторная установка тех же
#                         версий ничего не меняет)
#   ISTIO_HUB             реестр образов Istio (docker.io/istio; в staging и
#                         prod — зеркало в cr.selcloud.ru, R2.0.2)
#   ISTIO_PLATFORM        профиль платформы чарта istio-cni (k3s — в том числе
#                         для k3d на k3s ≥ 1.31, где каталог плагинов CNI
#                         /var/lib/rancher/k3s/data/cni: профиль k3d кладёт
#                         плагин в /bin и узел его не находит; пусто —
#                         Selectel MKS)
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
# Сервисная сетка (R2.0.2, R2.1.4): Istio 1.31.3 в режиме ambient — чарты
# из архива выпуска (в репозитории чартов Istio на 2026-10-26 только
# 1.31.0-rc.0), сверка по sha256 архива linux-amd64 (чарты в архивах всех
# платформ одинаковы); Gateway API — версия, с которой собран Istio 1.31.3
# (go.mod: sigs.k8s.io/gateway-api v1.6.0). External Secrets Operator —
# секреты окружения из OpenBao (11-cicd-and-environments.md, раздел 5.2).
GATEWAY_API_VERSION="v1.6.0"
ISTIO_VERSION="1.31.3"
ISTIO_SHA256="b32bba09bc6138d738fd19a09ef6d0fcdd5c5c013efeb72969663c24a2bddd47"
ISTIO_HUB="${ISTIO_HUB:-docker.io/istio}"
ESO_CHART_VERSION="2.14.0"
# Выделенные сервисы (R2.5.1, R2.0.5): контроллер Argo Rollouts — объект
# Rollout шаблона deploy/helm/alveola-service; доля вызовов за waypoint —
# плагин Gateway API (R2.5.7, раздел 1в): sha256 файлов выпуска, посчитаны
# по скачанным файлам (контрольных сумм выпуск не публикует).
ARGO_ROLLOUTS_VERSION="v1.10.1"
ROLLOUTS_GATEWAYAPI_VERSION="v0.17.0"
ROLLOUTS_PLUGIN_SHA256_AMD64="1904ca787d33107c140521899d61fff030ee75d99908bd175fca5a4647759061"
ROLLOUTS_PLUGIN_SHA256_ARM64="5221279f7bf2c9b2c0ff6ed7ff12718ecce1d4892f1ff5e5224bb723cfd0fd92"
OPENBAO_INIT_FILE="${OPENBAO_INIT_FILE:-$HOME/alveola-ops/openbao-init-${BACKUP_ENV:-staging}.json}"
# Strimzi (R2.2.1): оператор Kafka 1.3.0 (Kafka 4.3.x, только API
# kafka.strimzi.io/v1); кластер, топики и принципалы — deploy/staging/kafka*.yaml.
STRIMZI_VERSION="1.3.0"
NS_TELEMETRY=telemetry
# Сервис Monitoring & Rules (R2.5.4) — своё пространство имён; Device Runtime
# — в devices рядом с брокером.
NS_MONITORING=monitoring-rules
# Сервисы R2.5.6: Tenant Management, Platform Admin и планировщик — свои
# пространства имён; Identity & Access — в identity рядом с Keycloak,
# Gateway — в gateway.
NS_TENANT=tenant
NS_ADMIN=platform-admin
NS_SCHEDULER=scheduler
# Очередь уведомлений (R2.4.1, решение Р-12): RabbitMQ Cluster Operator —
# кластер alveola-rabbitmq, Messaging Topology Operator — обменники,
# очереди, пользователь и права (deploy/staging/rabbitmq*.yaml); второму
# нужен cert-manager (сертификат его веб-хука).
RABBITMQ_OPERATOR_VERSION="2.23.1"
RABBITMQ_TOPOLOGY_OPERATOR_VERSION="1.20.4"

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
        alveola-pg-owner|alveola-pg-app|alveola-pg-notifications|alveola-pg-ingestion|alveola-pg-monitoring|alveola-pg-runtime|alveola-pg-devices|alveola-pg-tenant|alveola-pg-identity|alveola-pg-admin|alveola-pg-scheduler|alveola-pg-gateway|alveola-ch|redis|keycloak-db|step-ca-db|permify-db|backup-s3|backup-config)
            echo "$NS_DATA" ;;
        # Secret сервисов Device Runtime (R2.5.4) и devices (R2.5.5), его
        # публикатора отношений (R2.5.6).
        emqx|emqx-config|device-runtime-env|device-runtime-kafka|devices-env|devices-kafka|devices-provisioner|devices-publisher)
            echo "$NS_DEVICES" ;;
        # Secret сервисов R2.5.6: tenant (и его публикатора отношений), admin,
        # scheduler; identity и gateway — в списках своих пространств имён.
        tenant-env|tenant-publisher|tenant-kafka)
            echo "$NS_TENANT" ;;
        admin-env|admin-kafka)
            echo "$NS_ADMIN" ;;
        scheduler-env|scheduler-kafka)
            echo "$NS_SCHEDULER" ;;
        # Secret сервиса Monitoring & Rules (R2.5.4).
        monitoring-env|monitoring-kafka)
            echo "$NS_MONITORING" ;;
        keycloak-admin|keycloak-clients|permify|smtp|keycloak-realms|keycloak-theme|identity-env|identity-kafka)
            echo "$NS_IDENTITY" ;;
        step-ca|step-ca-config|step-ca-templates|openbao-unseal)
            echo "$NS_PLATFORM" ;;
        # Центр серверов — Secret ClusterIssuer server-ca: cert-manager
        # читает его из своего пространства имён (device-endpoint.yaml).
        server-ca)
            echo cert-manager ;;
        alveola-app|alveola-migrate|alveola-publisher|alveola-kafka|step-ca-provisioner|load-staging|registry-pull|firmware-signing-keys|flagd-flags|device-pki|gateway-env|gateway-kafka)
            echo "$NS_GATEWAY" ;;
        # Пользователь приложения в RabbitMQ (R2.4.1): Secret читает
        # Messaging Topology Operator (User, importCredentialsSecret).
        # Secret сервиса Notifications (R2.5.1): ALVEOLA_* его процесса.
        alveola-rabbitmq-app|notification-env|notification-kafka)
            echo "$NS_NOTIFICATIONS" ;;
        # Secret сервисов телеметрии (R2.5.3).
        telemetry-ingestion-env|telemetry-ingestion-kafka|telemetry-aggregation-env)
            echo "$NS_TELEMETRY" ;;
        *) echo "ns_of: пространство имён объекта $1 не задано" >&2; return 1 ;;
    esac
}

# Сертификат веб-хука оператора проверяется по caBundle, который cainjector
# cert-manager вносит в конфигурацию уже после готовности развёртывания; до
# этого API-сервер отклоняет запросы к веб-хуку (x509: certificate signed by
# unknown authority). Число caBundle сверяется с числом веб-хуков: у
# конфигурации их может быть больше одного.
wait_webhook_ca() {
    local cfg i hooks cas
    for cfg in "$@"; do
        for i in $(seq 60); do
            hooks="$(kubectl get "$cfg" -o 'jsonpath={.webhooks[*].name}' | wc -w)"
            cas="$(kubectl get "$cfg" -o 'jsonpath={.webhooks[*].clientConfig.caBundle}' | wc -w)"
            [[ "$hooks" -gt 0 && "$hooks" -eq "$cas" ]] && break
            [[ "$i" -lt 60 ]] || { log "$cfg: caBundle не появился за 5 минут"; return 1; }
            sleep 5
        done
    done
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
    wait_webhook_ca validatingwebhookconfiguration/cert-manager-webhook mutatingwebhookconfiguration/cert-manager-webhook

    log "RabbitMQ Cluster Operator $RABBITMQ_OPERATOR_VERSION"
    kubectl apply -f \
        "https://github.com/rabbitmq/cluster-operator/releases/download/v${RABBITMQ_OPERATOR_VERSION}/cluster-operator.yml"
    kubectl -n rabbitmq-system rollout status deployment/rabbitmq-cluster-operator --timeout=300s

    log "RabbitMQ Messaging Topology Operator $RABBITMQ_TOPOLOGY_OPERATOR_VERSION"
    kubectl apply -f \
        "https://github.com/rabbitmq/messaging-topology-operator/releases/download/v${RABBITMQ_TOPOLOGY_OPERATOR_VERSION}/messaging-topology-operator-with-certmanager.yaml"
    kubectl -n rabbitmq-system rollout status deployment/messaging-topology-operator --timeout=300s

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

    log "Strimzi $STRIMZI_VERSION"
    # CRD — отдельно и server-side (helm ставит CRD только при первой
    # установке и не обновляет их, а объём CRD превышает предел аннотации
    # client-side apply); оператор следит только за пространством имён
    # кластера Kafka.
    kubectl apply --server-side --force-conflicts -f \
        "https://github.com/strimzi/strimzi-kafka-operator/releases/download/${STRIMZI_VERSION}/strimzi-crds-${STRIMZI_VERSION}.yaml"
    helm upgrade --install strimzi oci://quay.io/strimzi-helm/strimzi-kafka-operator \
        --version "$STRIMZI_VERSION" -n strimzi --create-namespace --skip-crds \
        --set "watchNamespaces={$NS_TELEMETRY}" --wait --timeout 5m

    log "Argo Rollouts ${ARGO_ROLLOUTS_VERSION}"
    kubectl create namespace argo-rollouts --dry-run=client -o yaml | kubectl apply -f -
    kubectl apply -n argo-rollouts --server-side --force-conflicts \
        -f "https://github.com/argoproj/argo-rollouts/releases/download/${ARGO_ROLLOUTS_VERSION}/install.yaml"
    kubectl -n argo-rollouts rollout status deployment/argo-rollouts --timeout=300s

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

# --- 1б. Сервисная сетка и External Secrets Operator (R2.1.4) -------------
# Вне SKIP_OPERATORS: повторная установка тех же версий ничего не меняет,
# а политики сетки (mesh.yaml) и хранилища секретов (external-secrets.yaml)
# без их CRD не применяются.
if [[ "${SKIP_MESH:-}" != "1" ]]; then
    log "Gateway API ${GATEWAY_API_VERSION} (CRD)"
    kubectl apply --server-side --force-conflicts -f \
        "https://github.com/kubernetes-sigs/gateway-api/releases/download/${GATEWAY_API_VERSION}/standard-install.yaml" >/dev/null

    log "Istio ${ISTIO_VERSION} ambient (образы ${ISTIO_HUB})"
    istio_dir="$(mktemp -d)"
    curl -fsSL -o "$istio_dir/istio.tgz" \
        "https://github.com/istio/istio/releases/download/${ISTIO_VERSION}/istio-${ISTIO_VERSION}-linux-amd64.tar.gz"
    istio_sum="$(openssl dgst -sha256 "$istio_dir/istio.tgz" | awk '{print $NF}')"
    [[ "$istio_sum" == "$ISTIO_SHA256" ]] || \
        { echo "архив Istio: sha256 ${istio_sum}, ожидается ${ISTIO_SHA256}" >&2; rm -rf "$istio_dir"; exit 1; }
    tar -xzf "$istio_dir/istio.tgz" -C "$istio_dir" "istio-${ISTIO_VERSION}/manifests/charts"
    charts="$istio_dir/istio-${ISTIO_VERSION}/manifests/charts"
    platform=()
    [[ -z "${ISTIO_PLATFORM:-}" ]] || platform=(--set "global.platform=${ISTIO_PLATFORM}")
    helm upgrade --install istio-base "$charts/base" -n istio-system --create-namespace --wait --timeout 5m
    helm upgrade --install istiod "$charts/istio-control/istio-discovery" -n istio-system \
        --set profile=ambient --set global.hub="$ISTIO_HUB" ${platform[@]+"${platform[@]}"} --wait --timeout 10m
    helm upgrade --install istio-cni "$charts/istio-cni" -n istio-system \
        --set profile=ambient --set global.hub="$ISTIO_HUB" ${platform[@]+"${platform[@]}"} --wait --timeout 10m
    helm upgrade --install ztunnel "$charts/ztunnel" -n istio-system \
        --set hub="$ISTIO_HUB" ${platform[@]+"${platform[@]}"} --wait --timeout 10m
    rm -rf "$istio_dir"

    log "External Secrets Operator (чарт ${ESO_CHART_VERSION})"
    helm upgrade --install external-secrets external-secrets --repo https://charts.external-secrets.io \
        --version "$ESO_CHART_VERSION" -n external-secrets --create-namespace \
        --set installCRDs=true --wait --timeout 10m
fi
# Пространства имён, которые создают чарты, — в сетку без STRICT
# (namespaces.yaml, mesh.yaml): Traefik принимает трафик извне сетки,
# External Secrets Operator обращается к OpenBao (platform-services,
# STRICT) только из сетки.
for ns in traefik external-secrets; do
    kubectl label namespace "$ns" istio.io/dataplane-mode=ambient --overwrite >/dev/null
done

# --- 1в. Постепенный выкат: плагин Gateway API Argo Rollouts (R2.5.7) -------
# Доля вызовов сервиса за waypoint — веса GRPCRoute (11-cicd-and-
# environments.md, раздел 3.2; R2.0.5): их меняет плагин
# argoproj-labs/gatewayAPI контроллера выката. Контроллер скачивает файл
# плагина при запуске и сверяет его sha256; файл — под архитектуру узлов.
# ROLLOUTS_PLUGIN_BASE_URL — другой адрес тех же файлов (зеркало): подмену
# отсекает та же сверка. Права плагина — маршруты Gateway API и ConfigMap
# его состояния в пространствах имён сервисов. Смена конфигурации —
# перезапуск контроллера (хэш в аннотации шаблона пода).
log "Argo Rollouts: плагин Gateway API ${ROLLOUTS_GATEWAYAPI_VERSION}"
kubectl get namespace argo-rollouts >/dev/null || {
    echo "нет пространства имён argo-rollouts: контроллер Argo Rollouts ставится с операторами (раздел 1)" >&2
    exit 1
}
plugin_arch="$(kubectl get nodes -o 'jsonpath={.items[0].status.nodeInfo.architecture}')"
case "$plugin_arch" in
    amd64) plugin_sha="$ROLLOUTS_PLUGIN_SHA256_AMD64" ;;
    arm64) plugin_sha="$ROLLOUTS_PLUGIN_SHA256_ARM64" ;;
    *) echo "плагин Gateway API: нет файла для архитектуры узлов $plugin_arch" >&2; exit 1 ;;
esac
plugin_url="${ROLLOUTS_PLUGIN_BASE_URL:-https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/releases/download/${ROLLOUTS_GATEWAYAPI_VERSION}}/gatewayapi-plugin-linux-${plugin_arch}"
rollouts_config="$(cat <<YAML
apiVersion: v1
kind: ConfigMap
metadata:
  name: argo-rollouts-config
  namespace: argo-rollouts
data:
  trafficRouterPlugins: |-
    - name: argoproj-labs/gatewayAPI
      location: ${plugin_url}
      sha256: ${plugin_sha}
YAML
)"
printf '%s\n' "$rollouts_config" | kubectl apply --server-side --field-manager=alveola-install --force-conflicts -f - >/dev/null
kubectl apply -f - >/dev/null <<'YAML'
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: argo-rollouts-gatewayapi
rules:
  - apiGroups: [gateway.networking.k8s.io]
    resources: [httproutes, grpcroutes]
    verbs: [get, list, watch, update, patch]
  - apiGroups: [""]
    resources: [configmaps]
    verbs: [get, list, watch, create, update, patch]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: argo-rollouts-gatewayapi
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: argo-rollouts-gatewayapi
subjects:
  - kind: ServiceAccount
    name: argo-rollouts
    namespace: argo-rollouts
YAML
rollouts_sha="$(printf '%s' "$rollouts_config" | openssl dgst -sha256 | awk '{print $NF}')"
kubectl -n argo-rollouts patch deployment argo-rollouts --type merge \
    -p "{\"spec\":{\"template\":{\"metadata\":{\"annotations\":{\"alveola.ru/config-sha256\":\"${rollouts_sha}\"}}}}}" >/dev/null
kubectl -n argo-rollouts rollout status deployment/argo-rollouts --timeout=600s

# --- 2. Секреты ----------------------------------------------------------
# Пароли создаются здесь и в репозиторий не попадают. Существующий секрет
# не перезаписывается: смена пароля — отдельная процедура (13-runbook.md).
#
# С R2.1.4 секреты хранит OpenBao (openbao.yaml): запись
# <пространство имён>/<имя> хранилища kv alveola, Secret пространства имён
# — её копия от External Secrets Operator (ExternalSecret, создаётся
# вместе с записью; external-secrets.yaml). Функции ниже — прежние
# secret_exists, secret_value, ensure_key, drop_key над OpenBao; запись —
# put_secret с аргументами kubectl create secret. Секреты, созданные до
# R2.1.4, переносятся в OpenBao при первом запуске (import_secret), их
# Secret External Secrets Operator берёт под управление.
log "OpenBao: ключ распечатывания, узлы raft, хранилища секретов"
# Ключ распечатывания — 32 байта в шестнадцатеричной записи, без перевода
# строки (seal "static", openbao.yaml). Он распечатывает само хранилище и
# в OpenBao быть не может: Secret в кластере и офлайн-копия у
# администратора рядом с выводом инициализации (OPENBAO_UNSEAL_FILE).
# Снимок raft восстанавливается только в хранилище с тем же ключом: в
# новом кластере (отказ региона) Secret создаётся из офлайн-копии.
OPENBAO_UNSEAL_FILE="${OPENBAO_UNSEAL_FILE:-${OPENBAO_INIT_FILE%.json}.unseal-key}"
if ! kubectl -n "$(ns_of openbao-unseal)" get secret openbao-unseal >/dev/null 2>&1; then
    if [[ ! -s "$OPENBAO_UNSEAL_FILE" ]]; then
        log "ключ распечатывания OpenBao → $OPENBAO_UNSEAL_FILE"
        mkdir -p "$(dirname "$OPENBAO_UNSEAL_FILE")"
        (umask 077; openssl rand -hex 32 | tr -d '\n' > "$OPENBAO_UNSEAL_FILE")
    fi
    log "секрет openbao-unseal (из $OPENBAO_UNSEAL_FILE)"
    kubectl -n "$(ns_of openbao-unseal)" create secret generic openbao-unseal \
        --from-file=key="$OPENBAO_UNSEAL_FILE" >/dev/null
fi
# Только OpenBao и хранилища секретов: остальные манифесты — в разделе 4,
# после секретов, на которые они ссылаются.
kubectl kustomize "$MANIFESTS" | kubectl apply -l 'app.kubernetes.io/name in (openbao,openbao-secrets)' -f - >/dev/null
for _ in $(seq 1 120); do
    running="$(kubectl -n "$NS_PLATFORM" get pod openbao-0 -o jsonpath='{.status.phase}' 2>/dev/null || true)"
    [[ "$running" == "Running" ]] && break
    sleep 5
done
[[ "$running" == "Running" ]] || { echo "под openbao-0 не запущен" >&2; exit 1; }
bao_status() { kubectl -n "$NS_PLATFORM" exec openbao-0 -c openbao -- bao status -format=json 2>/dev/null || true; }
initialized=""
for _ in $(seq 1 60); do
    initialized="$(bao_status | python3 -c 'import json,sys; print(str(json.load(sys.stdin)["initialized"]).lower())' 2>/dev/null || true)"
    [[ -n "$initialized" ]] && break
    sleep 2
done
[[ -n "$initialized" ]] || { echo "OpenBao не отвечает (bao status на openbao-0)" >&2; exit 1; }
if [[ "$initialized" == "false" ]]; then
    [[ ! -e "$OPENBAO_INIT_FILE" ]] || \
        { echo "OpenBao не инициализирован, а $OPENBAO_INIT_FILE уже есть — файл другого хранилища? (13-runbook.md, 4.45)" >&2; exit 2; }
    log "OpenBao: инициализация, ключи восстановления и корневой токен → $OPENBAO_INIT_FILE"
    mkdir -p "$(dirname "$OPENBAO_INIT_FILE")"
    (umask 077; kubectl -n "$NS_PLATFORM" exec openbao-0 -c openbao -- \
        bao operator init -recovery-shares=5 -recovery-threshold=3 -format=json > "$OPENBAO_INIT_FILE")
fi
[[ -s "$OPENBAO_INIT_FILE" ]] || \
    { echo "OPENBAO_INIT_FILE: нет $OPENBAO_INIT_FILE — корневой токен OpenBao (вывод инициализации)" >&2; exit 2; }
BAO_TOKEN="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["root_token"])' "$OPENBAO_INIT_FILE")"
# Смена конфигурации сервера — поочерёдный перезапуск подов (аннотация шаблона,
# openbao.yaml): команды bao ниже выполняются в openbao-0, он перезапускается
# последним, поэтому ждём весь перезапуск, а не готовность подов на этот момент.
kubectl -n "$NS_PLATFORM" rollout status statefulset/openbao --timeout=900s >/dev/null
kubectl -n "$NS_PLATFORM" wait pod -l app.kubernetes.io/name=openbao --for=condition=Ready --timeout=600s >/dev/null
# Команды bao — в поде openbao-0; токен — первой строкой ввода, а не
# аргументом: аргументы видны в перечне процессов пода.
bao_q() {
    printf '%s\n' "$BAO_TOKEN" | kubectl -n "$NS_PLATFORM" exec -i openbao-0 -c openbao -- \
        sh -c 'read -r BAO_TOKEN; export BAO_TOKEN; exec bao "$@"' bao "$@"
}
bao_in() {
    { printf '%s\n' "$BAO_TOKEN"; cat; } | kubectl -n "$NS_PLATFORM" exec -i openbao-0 -c openbao -- \
        sh -c 'read -r BAO_TOKEN; export BAO_TOKEN; exec bao "$@"' bao "$@"
}
mounts="$(bao_q secrets list -format=json)"
for m in alveola alveola-keys; do
    grep -q "\"$m/\"" <<<"$mounts" || bao_q secrets enable -path="$m" -version=2 kv >/dev/null
done
grep -q '"kubernetes/"' <<<"$(bao_q auth list -format=json)" || bao_q auth enable kubernetes >/dev/null
bao_q write auth/kubernetes/config kubernetes_host=https://kubernetes.default.svc >/dev/null
# Политики: ключи организаций (G5-19) — создание и чтение версий, без
# изменения (записанная версия неизменна), перечень и стирание (уничтожение
# ключей, FR-47a); секреты окружения — чтение записей своего пространства
# имён; снимки — только чтение снимка raft.
bao_in policy write alveola-app - >/dev/null <<'HCL'
path "alveola-keys/data/*" { capabilities = ["create", "read"] }
path "alveola-keys/metadata/*" { capabilities = ["list", "read", "delete"] }
HCL
# Сервисы tenant и identity (R2.5.6): создание и чтение ключей организаций
# и перечень версий; стирание (уничтожение ключей) — только у admin.
bao_in policy write alveola-tenant-keys - >/dev/null <<'HCL'
path "alveola-keys/data/*" { capabilities = ["create", "read"] }
path "alveola-keys/metadata/*" { capabilities = ["list", "read"] }
HCL
bao_in policy write snapshot - >/dev/null <<'HCL'
path "sys/storage/raft/snapshot" { capabilities = ["read"] }
HCL
bao_q write auth/kubernetes/role/alveola-app bound_service_account_names=alveola \
    bound_service_account_namespaces="$NS_GATEWAY" audience=openbao token_policies=alveola-app \
    token_ttl=1h token_max_ttl=24h >/dev/null
# Сервис Notifications (R2.5.1): те же права на ключи, своя учётная запись.
bao_q write auth/kubernetes/role/alveola-notification bound_service_account_names=notification \
    bound_service_account_namespaces="$NS_NOTIFICATIONS" audience=openbao token_policies=alveola-app \
    token_ttl=1h token_max_ttl=24h >/dev/null
# Сервисы R2.5.6: своя учётная запись у каждого; уничтожение ключей
# организации (FR-47a) — у Platform Admin (политика alveola-app).
bao_q write auth/kubernetes/role/alveola-tenant bound_service_account_names=tenant \
    bound_service_account_namespaces="$NS_TENANT" audience=openbao token_policies=alveola-tenant-keys \
    token_ttl=1h token_max_ttl=24h >/dev/null
bao_q write auth/kubernetes/role/alveola-identity bound_service_account_names=identity \
    bound_service_account_namespaces="$NS_IDENTITY" audience=openbao token_policies=alveola-tenant-keys \
    token_ttl=1h token_max_ttl=24h >/dev/null
bao_q write auth/kubernetes/role/alveola-admin bound_service_account_names=admin \
    bound_service_account_namespaces="$NS_ADMIN" audience=openbao token_policies=alveola-app \
    token_ttl=1h token_max_ttl=24h >/dev/null
bao_q write auth/kubernetes/role/snapshot bound_service_account_names=openbao-snapshot \
    bound_service_account_namespaces="$NS_PLATFORM" audience=openbao token_policies=snapshot \
    token_ttl=10m token_max_ttl=10m >/dev/null
ESO_NAMESPACES=("$NS_GATEWAY" "$NS_DATA" "$NS_DEVICES" "$NS_IDENTITY" "$NS_PLATFORM" "$NS_NOTIFICATIONS" "$NS_TELEMETRY"
    "$NS_MONITORING" "$NS_TENANT" "$NS_ADMIN" "$NS_SCHEDULER" cert-manager)
for ns in "${ESO_NAMESPACES[@]}"; do
    printf 'path "alveola/data/%s/*" { capabilities = ["read"] }\n' "$ns" | bao_in policy write "eso-$ns" - >/dev/null
    bao_q write "auth/kubernetes/role/eso-$ns" bound_service_account_names=openbao-secrets \
        bound_service_account_namespaces="$ns" audience=openbao token_policies="eso-$ns" \
        token_ttl=1h token_max_ttl=24h >/dev/null
done

secret_path() { echo "$(ns_of "$1")/$1"; }
# bao_read <аргументы bao kv get> — значение на stdout; 3 — записи или поля
# нет. Код выхода bao один (2) и у «нет записи», и у обрыва связи и отказа в
# доступе — различает только текст. Сбой, принятый за отсутствие записи,
# заменил бы настоящий пароль или мастер-ключ новым значением, поэтому
# после повторов запуск останавливается целиком (kill: exit внутри
# подстановки команды завершил бы только её).
bao_read() {
    local err out rc
    err="$(mktemp)"
    for _ in 1 2 3 4 5; do
        rc=0
        out="$(bao_q kv get -mount=alveola "$@" 2>"$err")" || rc=$?
        if ((rc == 0)); then
            rm -f "$err"
            printf '%s' "$out"
            return 0
        fi
        if grep -qE 'No value found at|not present in' "$err"; then
            rm -f "$err"
            return 3
        fi
        sleep 3
    done
    echo "OpenBao: чтение ($*) не удалось: $(cat "$err")" >&2
    rm -f "$err"
    kill -TERM "$$"
    exit 1
}
secret_exists() { bao_read "$(secret_path "$1")" >/dev/null; }
# Ключ — как в прежнем jsonpath (точки экранированы): экранирование снимается.
secret_value() { bao_read -field="${2//\\/}" "$(secret_path "$1")" || true; }
# external_secret <пространство имён> <имя> [<тип Secret>] [<ключ>=<значение>]
# — копия записи <пространство имён>/<имя> в Secret того же имени; метка
# задаётся шаблоном: ESO владеет Secret, и метка kubectl label в нём не
# закреплена бы.
external_secret() {
    local ns="$1" name="$2" type="${3:-Opaque}" label="${4:-}" template=""
    if [[ "$type" != "Opaque" || -n "$label" ]]; then
        template=$'\n    template:\n      type: '"$type"
        [[ -z "$label" ]] || template+=$'\n      metadata:\n        labels:\n          '"${label%%=*}: \"${label#*=}\""
    fi
    kubectl apply -f - >/dev/null <<YAML
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: ${name}
  namespace: ${ns}
  labels:
    app.kubernetes.io/part-of: alveola-secrets
spec:
  refreshInterval: 1h
  secretStoreRef:
    kind: SecretStore
    name: openbao
  target:
    name: ${name}
    creationPolicy: Owner
    deletionPolicy: Retain${template}
  dataFrom:
    - extract:
        key: ${ns}/${name}
YAML
}
# put_secret <имя> [--namespace=<ns>] [--type=<тип>] [--label=<ключ>=<значение>]
#   [--from-literal=<ключ>=<значение>]... [--from-file=<ключ>=<файл>]... — запись
#   целиком (новая версия) и ExternalSecret.
# ExternalSecret создаётся первым: повторный запуск считает секрет готовым по
# записи, и обрыв между шагами в обратном порядке оставил бы запись без
# ExternalSecret навсегда. До появления записи он лишь сообщает об ошибке
# синхронизации, а Secret не трогает; готовность ждёт конец установки.
put_secret() {
    local name="$1" ns type="Opaque" label="" a args=()
    shift
    ns="$(ns_of "$name")"
    for a in "$@"; do
        case "$a" in
            --namespace=*) ns="${a#--namespace=}" ;;
            --type=*) type="${a#--type=}" ;;
            --label=*) label="${a#--label=}" ;;
            --from-literal=*|--from-file=*) args+=("$a") ;;
            *) echo "put_secret: неизвестный аргумент $a" >&2; return 2 ;;
        esac
    done
    external_secret "$ns" "$name" "$type" "$label"
    python3 - "${args[@]}" <<'PY' | bao_in kv put -mount=alveola "$ns/$name" - >/dev/null
import json, sys
data = {}
for arg in sys.argv[1:]:
    kind, _, rest = arg.partition("=")
    key, _, value = rest.partition("=")
    if kind == "--from-file":
        with open(value, encoding="utf-8") as f:
            value = f.read()
    data[key] = value
print(json.dumps(data))
PY
}
# import_secret <имя> [<пространство имён>] — перенос Secret, созданного до
# R2.1.4, в OpenBao (если записи там ещё нет).
import_secret() {
    local name="$1" ns="${2:-$(ns_of "$1")}" type
    bao_read "$ns/$name" >/dev/null && return 0
    kubectl -n "$ns" get secret "$name" >/dev/null 2>&1 || return 0
    log "секрет $ns/$name: перенос в OpenBao"
    type="$(kubectl -n "$ns" get secret "$name" -o 'jsonpath={.type}')"
    external_secret "$ns" "$name" "$type"
    kubectl -n "$ns" get secret "$name" -o json | python3 -c '
import base64, json, sys
s = json.load(sys.stdin)
print(json.dumps({k: base64.b64decode(v).decode() for k, v in (s.get("data") or {}).items()}))' \
        | bao_in kv put -mount=alveola "$ns/$name" - >/dev/null
}
for name in alveola-pg-owner alveola-pg-app alveola-ch redis emqx keycloak-db keycloak-admin keycloak-clients \
    step-ca-db permify-db permify alveola-app alveola-migrate alveola-publisher backup-s3 smtp step-ca \
    server-ca step-ca-provisioner step-ca-config load-staging; do
    import_secret "$name"
done
import_secret keycloak-db "$NS_IDENTITY"
json_kv() { python3 -c 'import json,sys; print(json.dumps({sys.argv[1]: None if len(sys.argv) < 3 else sys.argv[2]}))' "$@"; }
# ensure_key дописывает ключ в существующий секрет, если его там нет:
# задачи, вводящие новый раздел конфигурации (R0.4.2+), добавляют его
# приложению без пересоздания секрета (существующие значения не меняются).
ensure_key() {
    local secret="$1" key="$2" value="$3"
    if [[ -z "$(secret_value "$secret" "$key")" ]]; then
        log "секрет $secret: ключ $key"
        json_kv "$key" "$value" | bao_in kv patch -mount=alveola "$(secret_path "$secret")" - >/dev/null
    fi
}
rand() { openssl rand -hex 24; }
# drop_key удаляет ключ из существующего секрета, если он там есть
# (JSON Merge Patch: значение null удаляет ключ записи).
drop_key() {
    local secret="$1" key="$2"
    if secret_exists "$secret" && [[ -n "$(secret_value "$secret" "$key")" ]]; then
        log "секрет $secret: удаление ключа $key"
        json_kv "$key" | bao_in kv patch -mount=alveola "$(secret_path "$secret")" - >/dev/null
    fi
}

if ! secret_exists alveola-pg-owner; then
    log "секрет alveola-pg-owner"
    put_secret alveola-pg-owner --type=kubernetes.io/basic-auth \
        --from-literal=username=alveola_owner --from-literal=password="$(rand)"
fi
if ! secret_exists alveola-pg-app; then
    log "секрет alveola-pg-app"
    put_secret alveola-pg-app --type=kubernetes.io/basic-auth \
        --from-literal=username=alveola --from-literal=password="$(rand)"
fi
if ! secret_exists alveola-pg-notifications; then
    log "секрет alveola-pg-notifications"
    put_secret alveola-pg-notifications --type=kubernetes.io/basic-auth \
        --from-literal=username=alveola_notifications --from-literal=password="$(rand)"
fi
if ! secret_exists alveola-pg-ingestion; then
    log "секрет alveola-pg-ingestion"
    put_secret alveola-pg-ingestion --type=kubernetes.io/basic-auth \
        --from-literal=username=alveola_ingestion --from-literal=password="$(rand)"
fi
if ! secret_exists alveola-pg-monitoring; then
    log "секрет alveola-pg-monitoring"
    put_secret alveola-pg-monitoring --type=kubernetes.io/basic-auth \
        --from-literal=username=alveola_monitoring --from-literal=password="$(rand)"
fi
if ! secret_exists alveola-pg-runtime; then
    log "секрет alveola-pg-runtime"
    put_secret alveola-pg-runtime --type=kubernetes.io/basic-auth \
        --from-literal=username=alveola_runtime --from-literal=password="$(rand)"
fi
if ! secret_exists alveola-pg-devices; then
    log "секрет alveola-pg-devices"
    put_secret alveola-pg-devices --type=kubernetes.io/basic-auth \
        --from-literal=username=alveola_devices --from-literal=password="$(rand)"
fi
# Пользователи сервисов R2.5.6 (postgres.yaml, managed.roles).
for svc in tenant identity admin scheduler gateway; do
    if ! secret_exists "alveola-pg-$svc"; then
        log "секрет alveola-pg-$svc"
        put_secret "alveola-pg-$svc" --type=kubernetes.io/basic-auth \
            --from-literal=username="alveola_$svc" --from-literal=password="$(rand)"
    fi
done
if ! secret_exists alveola-ch; then
    log "секрет alveola-ch"
    put_secret alveola-ch --from-literal=password="$(rand)"
fi
if ! secret_exists redis; then
    log "секрет redis"
    put_secret redis --from-literal=password="$(rand)"
fi
if ! secret_exists emqx; then
    log "секрет emqx"
    tmp="$(mktemp)"
    trap 'rm -f "$tmp"' EXIT
    printf 'user_id,password,is_superuser\nalveola-ingestion,%s,false\n' "$(rand)" > "$tmp"
    put_secret emqx \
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
    put_secret keycloak-db --type=kubernetes.io/basic-auth \
        --from-literal=username=keycloak --from-literal=password="$(rand)"
fi
# Копия для Keycloak (identity): пароль задаётся в одном месте — в data.
put_secret keycloak-db --namespace="$NS_IDENTITY" --type=kubernetes.io/basic-auth \
    --from-literal=username="$(secret_value keycloak-db username)" \
    --from-literal=password="$(secret_value keycloak-db password)"
if ! secret_exists keycloak-admin; then
    log "секрет keycloak-admin"
    put_secret keycloak-admin \
        --from-literal=username=admin --from-literal=password="$(rand)"
fi
if ! secret_exists keycloak-clients; then
    log "секрет keycloak-clients"
    put_secret keycloak-clients \
        --from-literal=bff="$(rand)" --from-literal=support="$(rand)" --from-literal=admin="$(rand)"
fi

# Владелец базы stepca удостоверяющего центра устройств (R1.1.1).
if ! secret_exists step-ca-db; then
    log "секрет step-ca-db"
    put_secret step-ca-db --type=kubernetes.io/basic-auth \
        --from-literal=username=step_ca --from-literal=password="$(rand)"
fi

# Владелец базы permify движка авторизации (R1.3.1).
if ! secret_exists permify-db; then
    log "секрет permify-db"
    put_secret permify-db --type=kubernetes.io/basic-auth \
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
    put_secret permify \
        --from-literal=database-uri="postgres://permify:$(secret_value permify-db password)@${pg_host}:5432/permify?sslmode=require" \
        --from-literal=app-key="$permify_app" \
        --from-literal=publisher-key="$permify_publisher" \
        --from-literal=preshared-keys="${permify_app},${permify_publisher}"
fi

if ! secret_exists alveola-app; then
    log "секрет alveola-app"
    put_secret alveola-app \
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
[[ -n "$(secret_value alveola-app ALVEOLA_OBJECTSTORE__ACCESS_KEY)" ]] || \
    { echo "FIRMWARE_S3_ACCESS_KEY и FIRMWARE_S3_SECRET_KEY обязательны: ключ бакета образов прошивки (R1.2.1)" >&2; exit 2; }
if [[ -n "${FIRMWARE_SIGNING_KEYS:-}" ]]; then
    [[ "$(grep -c 'BEGIN PUBLIC KEY' "$FIRMWARE_SIGNING_KEYS")" -ge 1 ]] || \
        { echo "FIRMWARE_SIGNING_KEYS: ожидаются открытые ключи PEM (sb-pub-*.pem)" >&2; exit 2; }
    ! grep -q 'PRIVATE KEY' "$FIRMWARE_SIGNING_KEYS" || \
        { echo "FIRMWARE_SIGNING_KEYS: закрытый ключ подписи хранится только офлайн (R1.0.3, раздел 4.5.1)" >&2; exit 2; }
    for ns in "$(ns_of firmware-signing-keys)" "$NS_DEVICES"; do
        log "ConfigMap firmware-signing-keys ($ns)"
        kubectl -n "$ns" create configmap firmware-signing-keys \
            --from-file=signing-keys.pem="$FIRMWARE_SIGNING_KEYS" \
            --dry-run=client -o yaml | kubectl apply -f -
    done
fi
# Копия в devices — для devices firmware publish в поде сервиса devices
# (R2.5.5); существующий ConfigMap приложения переносится без файла ключей.
if ! kubectl -n "$NS_DEVICES" get configmap firmware-signing-keys >/dev/null 2>&1 && \
    kubectl -n "$(ns_of firmware-signing-keys)" get configmap firmware-signing-keys >/dev/null 2>&1; then
    log "ConfigMap firmware-signing-keys ($NS_DEVICES, копия)"
    keys_tmp="$(mktemp)"
    kubectl -n "$(ns_of firmware-signing-keys)" get configmap firmware-signing-keys \
        -o 'jsonpath={.data.signing-keys\.pem}' >"$keys_tmp"
    kubectl -n "$NS_DEVICES" create configmap firmware-signing-keys \
        --from-file=signing-keys.pem="$keys_tmp" \
        --dry-run=client -o yaml | kubectl apply -f -
    rm -f "$keys_tmp"
fi
for ns in "$(ns_of firmware-signing-keys)" "$NS_DEVICES"; do
    kubectl -n "$ns" get configmap firmware-signing-keys >/dev/null 2>&1 || \
        { echo "FIRMWARE_SIGNING_KEYS обязателен при первом запуске: открытые ключи подписи выпусков (R1.2.1)" >&2; exit 2; }
done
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
# kubectl -n gateway get secret alveola-app -o jsonpath='{.data.ALVEOLA_STATUS__WEBHOOK_TOKEN}' | base64 -d
# (Secret — копия записи OpenBao gateway/alveola-app).
ensure_key alveola-app ALVEOLA_STATUS__WEBHOOK_TOKEN "$(openssl rand -hex 32)"
# Пользователь приложения в брокере очереди уведомлений (R2.4.1): пароль
# создаётся один раз; Messaging Topology Operator заводит пользователя по
# Secret alveola-rabbitmq-app, приложение получает копию пароля в своём
# Secret (ALVEOLA_RABBITMQ__PASSWORD; адрес и имя — values чарта). Messaging
# Topology Operator 1.20 принимает importCredentialsSecret только с меткой
# rabbitmq.com/topology-operator (веб-хук отвергает User без неё).
if ! secret_exists alveola-rabbitmq-app; then
    log "секрет alveola-rabbitmq-app"
    put_secret alveola-rabbitmq-app --label=rabbitmq.com/topology-operator=true \
        --from-literal=username=alveola --from-literal=password="$(rand)"
fi
ensure_key alveola-app ALVEOLA_RABBITMQ__PASSWORD "$(secret_value alveola-rabbitmq-app password)"
if ! secret_exists alveola-migrate; then
    log "секрет alveola-migrate"
    owner_dsn="postgres://alveola_owner:${owner_pw}@${pg_host}:5432/alveola?sslmode=require"
    put_secret alveola-migrate \
        --from-literal=ALVEOLA_PG__MIGRATE_DSN="$owner_dsn" \
        --from-literal=ALVEOLA_PG__DSN="$owner_dsn" \
        --from-literal=ALVEOLA_CH__PASSWORD="$ch_pw"
fi
# Сервис Notifications (R2.5.1): свой пользователь базы и только те ключи
# приложения, что нужны сервису (копии значений alveola-app).
if ! secret_exists notification-env; then
    log "секрет notification-env"
    notifications_pw="$(secret_value alveola-pg-notifications password)"
    put_secret notification-env \
        --from-literal=ALVEOLA_PG__DSN="postgres://alveola_notifications:${notifications_pw}@${pg_host}:5432/alveola?sslmode=require" \
        --from-literal=ALVEOLA_CRYPTO__MASTER_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__MASTER_KEY)"
fi
ensure_key notification-env ALVEOLA_CRYPTO__HMAC_KEY "$(secret_value alveola-app ALVEOLA_CRYPTO__HMAC_KEY)"
ensure_key notification-env ALVEOLA_REDIS__PASSWORD "$(secret_value redis password)"
# R2.5.2: проверки области действия — ключ app движка, как у приложения;
# очередь уведомлений и почта — у сервиса.
ensure_key notification-env ALVEOLA_PERMIFY__TOKEN "$(secret_value permify app-key)"
ensure_key notification-env ALVEOLA_RABBITMQ__PASSWORD "$(secret_value alveola-rabbitmq-app password)"
# Провайдеры push — если заданы у приложения: канал push добавляет сервис.
for key in ALVEOLA_WEBPUSH__VAPID_PUBLIC_KEY ALVEOLA_WEBPUSH__VAPID_PRIVATE_KEY ALVEOLA_WEBPUSH__SUBJECT \
    ALVEOLA_RUSTORE_PUSH__PROJECT_ID ALVEOLA_RUSTORE_PUSH__SERVICE_TOKEN ALVEOLA_FCM__SERVICE_ACCOUNT \
    ALVEOLA_SMTP__PASSWORD; do
    value="$(secret_value alveola-app "$key")"
    [[ -z "$value" ]] || ensure_key notification-env "$key" "$value"
done
# Сервисы телеметрии (R2.5.3): конвейер приёма — свой пользователь базы,
# мастер-ключ (тела очереди неразобранных), Redis и ClickHouse; агрегация —
# только ClickHouse. Пользователь ClickHouse общий с монолитом (alveola,
# 13-runbook.md, 4.53).
if ! secret_exists telemetry-ingestion-env; then
    log "секрет telemetry-ingestion-env"
    ingestion_pw="$(secret_value alveola-pg-ingestion password)"
    put_secret telemetry-ingestion-env \
        --from-literal=ALVEOLA_PG__DSN="postgres://alveola_ingestion:${ingestion_pw}@${pg_host}:5432/alveola?sslmode=require" \
        --from-literal=ALVEOLA_CRYPTO__MASTER_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__MASTER_KEY)" \
        --from-literal=ALVEOLA_REDIS__PASSWORD="$(secret_value redis password)" \
        --from-literal=ALVEOLA_CH__PASSWORD="$ch_pw"
fi
if ! secret_exists telemetry-aggregation-env; then
    log "секрет telemetry-aggregation-env"
    put_secret telemetry-aggregation-env --from-literal=ALVEOLA_CH__PASSWORD="$ch_pw"
fi
# Сервисы Monitoring & Rules и Device Runtime (R2.5.4): свои пользователи
# базы и мастер-ключ (тела очереди неразобранных); Device Runtime — ещё
# Redis, пароль MQTT подписчика подтверждений и ключ HTTP API брокера
# (доставка команд), те же, что у монолита.
if ! secret_exists monitoring-env; then
    log "секрет monitoring-env"
    monitoring_pw="$(secret_value alveola-pg-monitoring password)"
    put_secret monitoring-env \
        --from-literal=ALVEOLA_PG__DSN="postgres://alveola_monitoring:${monitoring_pw}@${pg_host}:5432/alveola?sslmode=require" \
        --from-literal=ALVEOLA_CRYPTO__MASTER_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__MASTER_KEY)"
fi
if ! secret_exists device-runtime-env; then
    log "секрет device-runtime-env"
    runtime_pw="$(secret_value alveola-pg-runtime password)"
    put_secret device-runtime-env \
        --from-literal=ALVEOLA_PG__DSN="postgres://alveola_runtime:${runtime_pw}@${pg_host}:5432/alveola?sslmode=require" \
        --from-literal=ALVEOLA_CRYPTO__MASTER_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__MASTER_KEY)" \
        --from-literal=ALVEOLA_REDIS__PASSWORD="$(secret_value redis password)" \
        --from-literal=ALVEOLA_MQTT__PASSWORD="$(secret_value alveola-app ALVEOLA_MQTT__PASSWORD)" \
        --from-literal=ALVEOLA_PROVISIONING__BROKER_API_KEY="$(secret_value alveola-app ALVEOLA_PROVISIONING__BROKER_API_KEY)" \
        --from-literal=ALVEOLA_PROVISIONING__BROKER_API_SECRET="$(secret_value alveola-app ALVEOLA_PROVISIONING__BROKER_API_SECRET)"
fi
# Сервис devices (R2.5.5): свой пользователь базы, мастер-ключ (очередь
# неразобранных), ключ кодов привязки, Redis (ограничитель частоты, кэш
# разрешения hook брокера), ключ HTTP API брокера (отзыв) и ключ бакета
# образов прошивки — те же, что у монолита.
if ! secret_exists devices-env; then
    log "секрет devices-env"
    devices_pw="$(secret_value alveola-pg-devices password)"
    put_secret devices-env \
        --from-literal=ALVEOLA_PG__DSN="postgres://alveola_devices:${devices_pw}@${pg_host}:5432/alveola?sslmode=require" \
        --from-literal=ALVEOLA_CRYPTO__MASTER_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__MASTER_KEY)" \
        --from-literal=ALVEOLA_CRYPTO__HMAC_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__HMAC_KEY)" \
        --from-literal=ALVEOLA_REDIS__PASSWORD="$(secret_value redis password)" \
        --from-literal=ALVEOLA_PROVISIONING__BROKER_API_KEY="$(secret_value alveola-app ALVEOLA_PROVISIONING__BROKER_API_KEY)" \
        --from-literal=ALVEOLA_PROVISIONING__BROKER_API_SECRET="$(secret_value alveola-app ALVEOLA_PROVISIONING__BROKER_API_SECRET)" \
        --from-literal=ALVEOLA_OBJECTSTORE__ACCESS_KEY="$(secret_value alveola-app ALVEOLA_OBJECTSTORE__ACCESS_KEY)" \
        --from-literal=ALVEOLA_OBJECTSTORE__SECRET_KEY="$(secret_value alveola-app ALVEOLA_OBJECTSTORE__SECRET_KEY)"
fi
# Сервисы R2.5.6: свой пользователь базы у каждого и только нужные ключи
# приложения (копии значений alveola-app). tenant — ключ имитовставки
# (адреса учётных записей); identity — секрет сервисной учётной записи
# Keycloak alveola-admin; admin — ключ вебхука Alertmanager (тот же, что
# у alveola-app: его копию держит observability/alveola-status-webhook);
# scheduler — ключ app движка (удаление отношений организации) и ключ
# бакета архивов выгрузки; gateway — Redis (сессии, предел частоты), ключ
# app движка, секреты клиентов alveola-bff и alveola-support и ключ бакета
# (ссылки на архивы).
svc_dsn() { echo "postgres://alveola_$1:$(secret_value "alveola-pg-$1" password)@${pg_host}:5432/alveola?sslmode=require"; }
if ! secret_exists tenant-env; then
    log "секрет tenant-env"
    put_secret tenant-env \
        --from-literal=ALVEOLA_PG__DSN="$(svc_dsn tenant)" \
        --from-literal=ALVEOLA_CRYPTO__MASTER_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__MASTER_KEY)" \
        --from-literal=ALVEOLA_CRYPTO__HMAC_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__HMAC_KEY)"
fi
if ! secret_exists identity-env; then
    log "секрет identity-env"
    put_secret identity-env \
        --from-literal=ALVEOLA_PG__DSN="$(svc_dsn identity)" \
        --from-literal=ALVEOLA_CRYPTO__MASTER_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__MASTER_KEY)" \
        --from-literal=ALVEOLA_KEYCLOAK_ADMIN__CLIENT_SECRET="$(secret_value keycloak-clients admin)"
fi
if ! secret_exists admin-env; then
    log "секрет admin-env"
    put_secret admin-env \
        --from-literal=ALVEOLA_PG__DSN="$(svc_dsn admin)" \
        --from-literal=ALVEOLA_CRYPTO__MASTER_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__MASTER_KEY)"
fi
ensure_key admin-env ALVEOLA_STATUS__WEBHOOK_TOKEN "$(secret_value alveola-app ALVEOLA_STATUS__WEBHOOK_TOKEN)"
if ! secret_exists scheduler-env; then
    log "секрет scheduler-env"
    put_secret scheduler-env \
        --from-literal=ALVEOLA_PG__DSN="$(svc_dsn scheduler)" \
        --from-literal=ALVEOLA_CRYPTO__MASTER_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__MASTER_KEY)" \
        --from-literal=ALVEOLA_PERMIFY__TOKEN="$(secret_value permify app-key)" \
        --from-literal=ALVEOLA_OBJECTSTORE__ACCESS_KEY="$(secret_value alveola-app ALVEOLA_OBJECTSTORE__ACCESS_KEY)" \
        --from-literal=ALVEOLA_OBJECTSTORE__SECRET_KEY="$(secret_value alveola-app ALVEOLA_OBJECTSTORE__SECRET_KEY)"
fi
if ! secret_exists gateway-env; then
    log "секрет gateway-env"
    put_secret gateway-env \
        --from-literal=ALVEOLA_PG__DSN="$(svc_dsn gateway)" \
        --from-literal=ALVEOLA_CRYPTO__MASTER_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__MASTER_KEY)" \
        --from-literal=ALVEOLA_REDIS__PASSWORD="$(secret_value redis password)" \
        --from-literal=ALVEOLA_PERMIFY__TOKEN="$(secret_value permify app-key)" \
        --from-literal=ALVEOLA_OIDC__CLIENT_SECRET="$(secret_value keycloak-clients bff)" \
        --from-literal=ALVEOLA_OIDC__PLATFORM_CLIENT_SECRET="$(secret_value keycloak-clients support)" \
        --from-literal=ALVEOLA_OBJECTSTORE__ACCESS_KEY="$(secret_value alveola-app ALVEOLA_OBJECTSTORE__ACCESS_KEY)" \
        --from-literal=ALVEOLA_OBJECTSTORE__SECRET_KEY="$(secret_value alveola-app ALVEOLA_OBJECTSTORE__SECRET_KEY)"
fi
# Публикаторы отношений движка авторизации (R1.3.2): свой секрет с ключом
# publisher Permify — секрет приложения alveola-app им не выдаётся. Мастер-ключ
# — очередь неразобранных (дефектные записи отношений); секрет клиента BFF —
# только для проверки конфигурации (тот же config, что у serve).
if ! secret_exists alveola-publisher; then
    log "секрет alveola-publisher"
    put_secret alveola-publisher \
        --from-literal=ALVEOLA_PG__DSN="postgres://alveola:${app_pw}@${pg_host}:5432/alveola?sslmode=require" \
        --from-literal=ALVEOLA_CRYPTO__MASTER_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__MASTER_KEY)" \
        --from-literal=ALVEOLA_PERMIFY__TOKEN="$(secret_value permify publisher-key)" \
        --from-literal=ALVEOLA_OIDC__CLIENT_SECRET="$(secret_value keycloak-clients bff)"
fi
# Публикаторы tenants.outbox и devices.outbox у сервисов tenant и devices
# (R2.5.6, publisher чартов): база — пользователем сервиса, ключ publisher
# движка и мастер-ключ; секретов клиентов OIDC их конфигурации не нужно.
# Прежний alveola-device-publisher (R2.5.5) не используется.
for svc in tenant devices; do
    if ! secret_exists "$svc-publisher"; then
        log "секрет $svc-publisher"
        put_secret "$svc-publisher" \
            --from-literal=ALVEOLA_PG__DSN="$(svc_dsn "$svc")" \
            --from-literal=ALVEOLA_CRYPTO__MASTER_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__MASTER_KEY)" \
            --from-literal=ALVEOLA_PERMIFY__TOKEN="$(secret_value permify publisher-key)"
    fi
done
# Остатки alveola-device-publisher в окружении, поднятом до R2.5.6 (R2.5.7):
# ExternalSecret, Secret и запись OpenBao — пароль пользователя devices и
# ключ publisher движка, которыми больше никто не пользуется.
if bao_read "$NS_GATEWAY/alveola-device-publisher" >/dev/null; then
    log "секрет alveola-device-publisher: удаление (публикатор devices.outbox — у сервиса devices)"
    kubectl -n "$NS_GATEWAY" delete externalsecret alveola-device-publisher --ignore-not-found >/dev/null
    kubectl -n "$NS_GATEWAY" delete secret alveola-device-publisher --ignore-not-found >/dev/null
    bao_q kv metadata delete -mount=alveola "$NS_GATEWAY/alveola-device-publisher" >/dev/null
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
    put_secret backup-s3 \
        --from-literal=ACCESS_KEY_ID="$BACKUP_S3_ACCESS_KEY" \
        --from-literal=ACCESS_SECRET_KEY="$BACKUP_S3_SECRET_KEY" \
        --from-literal=REGION="$BACKUP_S3_REGION"
fi
# Копия ключа и параметров бакета — заданию снимков OpenBao в
# platform-services (openbao.yaml, R2.1.4): под читает Secret и ConfigMap
# только своего пространства имён.
put_secret backup-s3 --namespace="$NS_PLATFORM" \
    --from-literal=ACCESS_KEY_ID="$(secret_value backup-s3 ACCESS_KEY_ID)" \
    --from-literal=ACCESS_SECRET_KEY="$(secret_value backup-s3 ACCESS_SECRET_KEY)" \
    --from-literal=REGION="$(secret_value backup-s3 REGION)"
for ns in "$(ns_of backup-config)" "$NS_PLATFORM"; do
    log "ConfigMap backup-config ($ns)"
    kubectl -n "$ns" create configmap backup-config \
        --from-literal=BACKUP_ENV="$BACKUP_ENV" \
        --from-literal=BACKUP_S3_BUCKET="$BACKUP_S3_BUCKET" \
        --from-literal=BACKUP_S3_ENDPOINT="$BACKUP_S3_ENDPOINT" \
        --from-literal=BACKUP_S3_REGION="$BACKUP_S3_REGION" \
        --from-literal=BACKUP_S3_FORCE_PATH_STYLE="$BACKUP_S3_FORCE_PATH_STYLE" \
        --from-literal=BACKUP_S3_SSE="$BACKUP_S3_SSE" \
        --dry-run=client -o yaml | kubectl apply -f -
done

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
        put_secret smtp --type=kubernetes.io/basic-auth \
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
# device-pki читают четыре пространства имён (R2.1.1): gateway (точка входа
# устройств — factory-ca.pem, отзыв — device-root.crt), devices (брокер —
# device-ca.pem; сервис devices — то же, что gateway, R2.5.5), platform-services (step-ca — корень и промежуточный
# центр) и notifications (сервис — server-root.crt брокера RabbitMQ, R2.5.2);
# ConfigMap — открытые данные, копия в каждом.
PKI_NAMESPACES=("$NS_GATEWAY" "$NS_DEVICES" "$NS_PLATFORM" "$NS_NOTIFICATIONS")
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
    put_secret step-ca \
        --from-file=device-issuing.key="$PKI_DIR/device-issuing.key" \
        --from-file=password="$PKI_DIR/device-issuing.password"
fi
# Messaging Topology Operator (R2.4.1) ходит в API управления кластера
# alveola-rabbitmq по HTTPS (у кластера с TLS — только 15671) и проверяет
# сертификат брокера по системному набору доверия своего образа: корень
# центра серверов монтируется в под оператора отдельным файлом каталога
# /etc/ssl/certs (Go читает все файлы каталога). Патч стратегического
# слияния идемпотентен; повторная установка манифеста выпуска оператора
# его снимает — поэтому он выполняется при каждом запуске.
if kubectl -n rabbitmq-system get deployment messaging-topology-operator >/dev/null 2>&1; then
    log "корень центра серверов для Messaging Topology Operator"
    server_root="$(kubectl -n "$NS_GATEWAY" get configmap device-pki -o 'jsonpath={.data.server-root\.crt}')"
    kubectl -n rabbitmq-system create configmap alveola-server-root \
        --from-literal=server-root.crt="$server_root" --dry-run=client -o yaml | kubectl apply -f -
    kubectl -n rabbitmq-system patch deployment messaging-topology-operator --type=strategic -p '{"spec":{"template":{"spec":{
        "volumes":[{"name":"alveola-server-root","configMap":{"name":"alveola-server-root"}}],
        "containers":[{"name":"manager","volumeMounts":[{"name":"alveola-server-root",
            "mountPath":"/etc/ssl/certs/alveola-server-root.pem","subPath":"server-root.crt","readOnly":true}]}]}}}}'
    kubectl -n rabbitmq-system rollout status deployment/messaging-topology-operator --timeout=300s
    wait_webhook_ca validatingwebhookconfiguration/cluster-operator-validating-webhook-configuration \
        mutatingwebhookconfiguration/cluster-operator-mutating-webhook-configuration \
        validatingwebhookconfiguration/messaging-topology-validating-webhook-configuration \
        mutatingwebhookconfiguration/messaging-topology-mutating-webhook-configuration
fi
# Центр серверов (R1.1.2): ClusterIssuer cert-manager server-ca выпускает
# от него сертификаты точки входа устройств и брокера (device-endpoint.yaml);
# Secret — в пространстве имён cert-manager (R2.1.1). Ключ — без пароля
# (pki.sh server-ca): cert-manager читает его открытым.
if ! secret_exists server-ca; then
    : "${PKI_DIR:?PKI_DIR обязателен при первом запуске: центр серверов (server-ca.crt, server-ca.key)}"
    log "секрет server-ca"
    put_secret server-ca --type=kubernetes.io/tls \
        --from-file=tls.crt="$PKI_DIR/server-ca.crt" --from-file=tls.key="$PKI_DIR/server-ca.key"
fi
# Ключ провизионера step-ca (R1.1.3): им приложение подписывает
# одноразовые токены выпуска и отзыва; открытая часть — в ca.json.
if ! secret_exists step-ca-provisioner; then
    : "${PKI_DIR:?PKI_DIR обязателен при первом запуске: ключ провизионера (provisioner.key.json)}"
    log "секрет step-ca-provisioner"
    put_secret step-ca-provisioner \
        --from-file=provisioner.key.json="$PKI_DIR/provisioner.key.json"
fi
# Копия для сервиса devices (R2.5.5): под читает Secret только своего
# пространства имён.
if ! secret_exists devices-provisioner; then
    log "секрет devices-provisioner"
    put_secret devices-provisioner \
        --from-literal=provisioner.key.json="$(secret_value step-ca-provisioner 'provisioner\.key\.json')"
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
put_secret step-ca-config --from-literal=ca.json="$ca_json"

# Записи OpenBao, изменённые этим запуском (ensure_key, step-ca-config,
# копии), — в Secret сразу, не дожидаясь часового обновления
# ExternalSecret; запуск продолжается, когда все копии готовы.
log "External Secrets Operator: синхронизация Secret с OpenBao"
kubectl annotate externalsecret -A -l app.kubernetes.io/part-of=alveola-secrets \
    force-sync="$(date +%s)" --overwrite >/dev/null
for ns in "${ESO_NAMESPACES[@]}"; do
    if kubectl -n "$ns" get externalsecret -l app.kubernetes.io/part-of=alveola-secrets -o name | grep -q .; then
        kubectl -n "$ns" wait externalsecret -l app.kubernetes.io/part-of=alveola-secrets \
            --for=condition=Ready --timeout=300s >/dev/null
    fi
done

# --- 4. Манифесты -------------------------------------------------------
# Redis на Sentinel (R2.1.4): у прежнего StatefulSet (одна реплика,
# serviceName redis) неизменяемое поле serviceName другое — StatefulSet
# пересоздаётся. Том data-redis-0 остаётся и достаётся redis-0, данные
# сессий сохраняются; без Redis вход недоступен на время пересоздания.
if [[ "$(kubectl -n "$NS_DATA" get statefulset redis -o jsonpath='{.spec.serviceName}' 2>/dev/null || true)" == "redis" ]]; then
    log "Redis: пересоздание StatefulSet для Sentinel (том data-redis-0 сохраняется)"
    kubectl -n "$NS_DATA" delete statefulset redis --wait=true
fi

# Переход с одного узла на кластер (R2.3.1): узел хранит своё имя в томе data,
# с новым именем он с этим томом не запустится, а podManagementPolicy
# StatefulSet неизменяем. Ценного в томе нет: учётные записи и ключи — из файлов
# при старте, запреты живут минуты.
if kubectl -n "$NS_DEVICES" get statefulset emqx -o yaml 2>/dev/null | grep -q 'emqx@127.0.0.1'; then
    log "брокер: переход с одного узла на кластер"
    kubectl -n "$NS_DEVICES" delete statefulset emqx --wait=true
    kubectl -n "$NS_DEVICES" delete pvc data-emqx-0 --ignore-not-found
fi

log "манифесты ${MANIFESTS#"$ROOT"/}"
# Веб-хук Messaging Topology Operator отвергает User, пока нет Secret с
# меткой, а ESO создаёт Secret асинхронно: без ожидания kubectl apply -k
# первой установки упал бы на этом объекте.
rabbitmq_label=""
for _ in $(seq 1 60); do
    rabbitmq_label="$(kubectl -n "$NS_NOTIFICATIONS" get secret alveola-rabbitmq-app \
        -o 'jsonpath={.metadata.labels.rabbitmq\.com/topology-operator}' 2>/dev/null || true)"
    [[ "$rabbitmq_label" == "true" ]] && break
    sleep 5
done
[[ "$rabbitmq_label" == "true" ]] || { echo "Secret alveola-rabbitmq-app не появился (External Secrets)" >&2; exit 1; }
# Пользователь сервиса на существующем кластере (R2.5.1): postInitApplicationSQL
# выполняется только при создании кластера, а без роли оператор не создаст её,
# пока нет ролей inRoles (их создаёт миграция), и сам не повторит согласование.
# Роль создаётся до применения спецификации: вход и пароль ставит оператор,
# членство — миграция (13-runbook.md, 4.52).
pg_primary="$(kubectl -n "$NS_DATA" get pods -l cnpg.io/cluster=alveola-pg,cnpg.io/instanceRole=primary -o name 2>/dev/null | head -1)"
if [[ -n "$pg_primary" ]]; then
    kubectl -n "$NS_DATA" exec -i "$pg_primary" -c postgres -- psql -d alveola -v ON_ERROR_STOP=1 -q <<'SQL'
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_notifications') THEN
        CREATE ROLE alveola_notifications NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_ingestion') THEN
        CREATE ROLE alveola_ingestion NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_monitoring') THEN
        CREATE ROLE alveola_monitoring NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_runtime') THEN
        CREATE ROLE alveola_runtime NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_devices') THEN
        CREATE ROLE alveola_devices NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_tenant') THEN
        CREATE ROLE alveola_tenant NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_identity') THEN
        CREATE ROLE alveola_identity NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_admin') THEN
        CREATE ROLE alveola_admin NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_scheduler') THEN
        CREATE ROLE alveola_scheduler NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_gateway') THEN
        CREATE ROLE alveola_gateway NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
END
$$;
GRANT CONNECT ON DATABASE alveola TO alveola_notifications;
GRANT CONNECT ON DATABASE alveola TO alveola_ingestion;
GRANT CONNECT ON DATABASE alveola TO alveola_monitoring;
GRANT CONNECT ON DATABASE alveola TO alveola_runtime;
GRANT CONNECT ON DATABASE alveola TO alveola_devices;
GRANT CONNECT ON DATABASE alveola TO alveola_tenant;
GRANT CONNECT ON DATABASE alveola TO alveola_identity;
GRANT CONNECT ON DATABASE alveola TO alveola_admin;
GRANT CONNECT ON DATABASE alveola TO alveola_scheduler;
GRANT CONNECT ON DATABASE alveola TO alveola_gateway;
SQL
fi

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
# сертификатов устройств подготовки). С R2.5.7 база — пользователями
# сервисов: devices (импорт устройств и их сертификаты, ALVEOLA_PG__DSN) и
# tenant (предел устройств организации, LOAD_TENANT_PG_DSN) — у
# пользователя монолита прав на их схемы нет с R2.5.5–R2.5.6.
if [[ "$BACKUP_ENV" == "staging" ]]; then
    log "секрет load-staging"
    put_secret load-staging \
        --from-literal=ALVEOLA_PG__DSN="$(svc_dsn devices)" \
        --from-literal=LOAD_TENANT_PG_DSN="$(svc_dsn tenant)" \
        --from-literal=ALVEOLA_CRYPTO__HMAC_KEY="$(secret_value alveola-app ALVEOLA_CRYPTO__HMAC_KEY)" \
        --from-literal=provisioner.key.json="$(secret_value step-ca-provisioner 'provisioner\.key\.json')"
    kubectl -n "$(ns_of load-staging)" annotate externalsecret load-staging force-sync="$(date +%s)" --overwrite >/dev/null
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
# веткой ARGOCD_REVISION. В prod приложения нет (монолит — Rollout
# blueGreen выпуском Helm, scripts/prod-rollout.sh, R2.5.7), проект
# ставится в обоих окружениях: состав кластера одинаков.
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
    text="${text//@IMAGE_REPOSITORY@/${REGISTRY_URL}/alveola/${3:-alveola}}"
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
    # Сервисы (R2.5.1) — свои приложения со своим тегом: выпускаются
    # независимо от монолита.
    for svc in notification telemetry-ingestion telemetry-aggregation monitoring device-runtime devices \
        tenant identity admin scheduler gateway; do
        tag="$(kubectl -n argocd get application "$svc" \
            -o 'jsonpath={.spec.source.helm.parameters[?(@.name=="image.tag")].value}' 2>/dev/null || true)"
        tag="${ARGOCD_IMAGE_TAG:-$tag}"
        log "ArgoCD: приложение $svc (тег ${tag:-не задан})"
        argocd_render "$ROOT/deploy/argocd/staging/$svc.yaml" "$tag" "$svc" | kubectl apply -f -
    done
fi

# --- 5. Готовность -------------------------------------------------------
log "ожидание готовности"
kubectl -n "$NS_DATA" wait cluster.postgresql.cnpg.io/alveola-pg --for=condition=Ready --timeout=600s
kubectl -n "$NS_DEVICES" rollout status statefulset/emqx --timeout=300s
# Kafka (R2.2.1): Ready — все узлы в кворуме и entity operator работает;
# топики и принципалы — их собственные условия Ready.
kubectl -n "$NS_TELEMETRY" wait kafka.kafka.strimzi.io/alveola --for=condition=Ready --timeout=900s
kubectl -n "$NS_TELEMETRY" wait kafkatopic.kafka.strimzi.io --all --for=condition=Ready --timeout=300s
kubectl -n "$NS_TELEMETRY" wait kafkauser.kafka.strimzi.io --all --for=condition=Ready --timeout=300s
# Шина приложения (R2.2.2): Secret alveola-kafka в gateway — CA кластера
# (все сертификаты Secret alveola-cluster-ca-cert: при продлении CA там и
# прежний, и новый) и пароли принципалов (ключ password Secret-а каждого
# KafkaUser). Под читает только Secret своего пространства имён, а Strimzi
# пишет их в telemetry, поэтому здесь — копия, и она перезаписывается
# каждым запуском: повторять install.sh после продления CA кластера
# (Strimzi продлевает его за 30 суток до истечения годового срока) и после
# смены паролей — не реже раза в месяц. Приложение перечитывает файлы
# Secret без перезапуска.
cluster_ca=""
for key in $(kubectl -n "$NS_TELEMETRY" get secret alveola-cluster-ca-cert \
        -o go-template='{{range $k, $v := .data}}{{$k}}{{"\n"}}{{end}}'); do
    [[ "$key" == *.crt ]] || continue
    cluster_ca+="$(kubectl -n "$NS_TELEMETRY" get secret alveola-cluster-ca-cert -o "jsonpath={.data.${key//./\\.}}" | base64 -d)"$'\n'
done
[[ -n "$cluster_ca" ]] || { echo "нет сертификатов в $NS_TELEMETRY/alveola-cluster-ca-cert" >&2; exit 1; }
kafka_args=(--from-literal=ca.crt="$cluster_ca")
for user in $(kubectl -n "$NS_TELEMETRY" get kafkauser.kafka.strimzi.io -o 'jsonpath={.items[*].metadata.name}'); do
    # Принципалы реестра схем (R2.2.3) и моста MQTT → Kafka (R2.2.5) — не
    # приложения: их пароли приложению не выдаются (NFR-SEC-2).
    [[ "$user" == schema-registry || "$user" == kafka-connect ]] && continue
    kafka_args+=(--from-literal="$user=$(kubectl -n "$NS_TELEMETRY" get secret "$user" -o 'jsonpath={.data.password}' | base64 -d)")
done
log "секрет alveola-kafka: CA кластера Kafka и пароли принципалов"
kubectl -n "$(ns_of alveola-kafka)" create secret generic alveola-kafka "${kafka_args[@]}" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
# Сервис Notifications (R2.5.2): тот же CA и пароль только своего принципала.
log "секрет notification-kafka: CA кластера Kafka и пароль принципала notifications"
kubectl -n "$(ns_of notification-kafka)" create secret generic notification-kafka \
    --from-literal=ca.crt="$cluster_ca" \
    --from-literal=notifications="$(kubectl -n "$NS_TELEMETRY" get secret notifications -o 'jsonpath={.data.password}' | base64 -d)" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
# Сервис Telemetry Ingestion (R2.5.3): CA и пароль только своего принципала.
log "секрет telemetry-ingestion-kafka: CA кластера Kafka и пароль принципала telemetry-ingestion"
kubectl -n "$(ns_of telemetry-ingestion-kafka)" create secret generic telemetry-ingestion-kafka \
    --from-literal=ca.crt="$cluster_ca" \
    --from-literal=telemetry-ingestion="$(kubectl -n "$NS_TELEMETRY" get secret telemetry-ingestion -o 'jsonpath={.data.password}' | base64 -d)" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
# Сервисы Monitoring & Rules и Device Runtime (R2.5.4): так же, только свой
# принципал.
log "секреты monitoring-kafka и device-runtime-kafka: CA кластера Kafka и пароли принципалов"
kubectl -n "$(ns_of monitoring-kafka)" create secret generic monitoring-kafka \
    --from-literal=ca.crt="$cluster_ca" \
    --from-literal=monitoring-rules="$(kubectl -n "$NS_TELEMETRY" get secret monitoring-rules -o 'jsonpath={.data.password}' | base64 -d)" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "$(ns_of device-runtime-kafka)" create secret generic device-runtime-kafka \
    --from-literal=ca.crt="$cluster_ca" \
    --from-literal=device-runtime="$(kubectl -n "$NS_TELEMETRY" get secret device-runtime -o 'jsonpath={.data.password}' | base64 -d)" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
# Сервис devices (R2.5.5): принципалы Device Identity и Device Provisioning.
log "секрет devices-kafka: CA кластера Kafka и пароли принципалов device-registry и device-provisioning"
kubectl -n "$(ns_of devices-kafka)" create secret generic devices-kafka \
    --from-literal=ca.crt="$cluster_ca" \
    --from-literal=device-registry="$(kubectl -n "$NS_TELEMETRY" get secret device-registry -o 'jsonpath={.data.password}' | base64 -d)" \
    --from-literal=device-provisioning="$(kubectl -n "$NS_TELEMETRY" get secret device-provisioning -o 'jsonpath={.data.password}' | base64 -d)" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
# Сервисы R2.5.6: CA и пароль только своего принципала.
log "секреты tenant-kafka, identity-kafka, admin-kafka, scheduler-kafka и gateway-kafka: CA кластера Kafka и пароли принципалов"
for pair in tenant:tenant-management identity:identity admin:admin scheduler:scheduler gateway:gateway; do
    svc="${pair%%:*}" user="${pair#*:}"
    kubectl -n "$(ns_of "$svc-kafka")" create secret generic "$svc-kafka" \
        --from-literal=ca.crt="$cluster_ca" \
        --from-literal="$user=$(kubectl -n "$NS_TELEMETRY" get secret "$user" -o 'jsonpath={.data.password}' | base64 -d)" \
        --dry-run=client -o yaml | kubectl apply -f - >/dev/null
done
# Реестр схем (R2.2.3): перезапуск при смене его конфигурации и CA
# кластера Kafka — клиент Kafka читает CA только при запуске, а install.sh
# повторяют после продления CA (выше). Хеш — в аннотации шаблона пода, как
# у брокера MQTT; тот же хеш изменений не вызывает. Задача миграций выката
# регистрирует схемы в реестре, поэтому он готов раньше выката приложения.
registry_sha="$( (kubectl -n "$NS_TELEMETRY" get secret alveola-cluster-ca-cert -o 'jsonpath={.data.ca\.crt}'; \
    kubectl -n "$NS_TELEMETRY" get configmap schema-registry -o 'jsonpath={.data}') | openssl dgst -sha256 | awk '{print $NF}')"
kubectl -n "$NS_TELEMETRY" patch deployment schema-registry --type merge \
    -p "{\"spec\":{\"template\":{\"metadata\":{\"annotations\":{\"alveola.ru/config-sha256\":\"${registry_sha}\"}}}}}"
kubectl -n "$NS_TELEMETRY" rollout status deployment/schema-registry --timeout=600s
# Мост MQTT → Kafka (R2.2.5): воркеры Kafka Connect и коннекторы. Пароль MQTT —
# учётная запись сервиса брокера; образ воркера — из реестра платформы, поэтому
# нужна копия секрета забора образов. Ждать RUNNING здесь незачем: условие Ready
# ресурса KafkaConnector — состояние задач у воркера.
log "мост MQTT → Kafka: образ ${REGISTRY_URL}/alveola/kafka-connect"
# Копии секрета забора образов (R2.5.7): воркеры моста и выделенные сервисы
# (imagePullSecrets чартов) забирают образы реестра платформы из своих
# пространств имён; Secret одного пространства имён другое не видит.
for ns in "$NS_TELEMETRY" "$NS_NOTIFICATIONS" "$NS_MONITORING" "$NS_DEVICES" "$NS_TENANT" \
    "$NS_IDENTITY" "$NS_ADMIN" "$NS_SCHEDULER"; do
    kubectl -n "$ns" create secret generic registry-pull --type=kubernetes.io/dockerconfigjson \
        --from-literal=.dockerconfigjson="$pull_config" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
done
kubectl -n "$NS_TELEMETRY" create secret generic kafka-connect-mqtt --from-literal=password="$mqtt_pw" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
helm upgrade --install kafka-connect "$ROOT/deploy/helm/kafka-connect" -n "$NS_TELEMETRY" \
    -f "$ROOT/deploy/helm/kafka-connect/values-${BACKUP_ENV}.yaml" \
    --set image.repository="${REGISTRY_URL}/alveola/kafka-connect" \
    --set mqtt.hosts="tcp://emqx.${NS_DEVICES}.svc:1884"
kubectl -n "$NS_TELEMETRY" wait kafkaconnect.kafka.strimzi.io/mqtt-bridge --for=condition=Ready --timeout=600s
kubectl -n "$NS_TELEMETRY" wait kafkaconnector.kafka.strimzi.io --all --for=condition=Ready --timeout=300s
kubectl -n "$NS_DATA" rollout status statefulset/redis --timeout=300s
kubectl -n "$NS_PLATFORM" rollout status statefulset/openbao --timeout=300s
kubectl -n "$NS_IDENTITY" wait gateway/waypoint --for=condition=Programmed --timeout=300s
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
    log "готово: хранилища и Keycloak prod работают; приложение — make deploy-prod (scripts/prod-rollout.sh)"
fi
