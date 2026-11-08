#!/usr/bin/env bash
#
# Учебный кластер политики допуска (R1.8.1; TC-NFR-SEC8-01
# 10-test-strategy.md: «образ без подписи не допускается к развёртыванию
# политикой кластера»). Поднимает k3d с тем же Kyverno и теми же политиками
# (deploy/policy), что install.sh ставит в staging и prod, и проверяет:
#   - подписанный образ реестра с подписанным перечнем состава запускается,
#     тег в поде заменяется дайджестом;
#   - образ без подписи и образ без перечня состава отвергаются;
#   - сторонний образ администратора политика не трогает, в том числе
#     при недоступном Kyverno (условие веб-хука вычисляет API-сервер);
#   - федерация OIDC (M-65): deploy/ci/ci-deployer.sh привязывает Role к
#     пользователю OIDC, kubeconfig задания (scripts/ci-kubeconfig.sh +
#     scripts/ci-kube-token.sh) входит токеном издателя-заглушки
#     test/admission/fakeoidc, Secret ему недоступны;
#   - конвейеру политика разрешает только образы реестра и Secret чарта,
#     а Deployment с неподписанным образом не получает подов; то же — у
#     Rollout (R2.5.7: его поды создаёт контроллер выката, нужен только CRD
#     deploy/policy/rollouts/crd.yaml, без контроллера);
#   - в приложении ArgoCD alveola (R2.1.1) конвейер меняет только тег
#     образа: чужой репозиторий образа, другая ветка, выключение
#     синхронизации и встроенные значения чарта отвергаются политикой
#     alveola-ci-argocd (нужен только CRD Application, без ArgoCD).
# Подпись — ключом cosign (режим key политики, render.py): keyless требует
# GitHub Actions и Fulcio, его проверяет первый выкат (R1.8.1, раздел 6).
# ВНИМАНИЕ: по умолчанию (ADMISSION_TLOG=1) записи о подписи учебных
# образов — дайджесты и одноразовый открытый ключ — публикуются в
# общедоступный журнал прозрачности Rekor и удалить их нельзя: Kyverno 1.19
# не принимает аттестацию без проверенной записи журнала. Для локальных и
# повторных прогонов — ADMISSION_TLOG=0: без журнала и без сети к
# Sigstore, проверяется только подпись (проверка перечня состава
# пропускается).
#
# Нужны Docker, k3d, helm, kubectl, cosign, syft, jq, curl, go и доступ в
# интернет (образ k3s, чарт и образы Kyverno). Кластер, реестр и издатель
# удаляются в конце (ADMISSION_KEEP=1 — оставить для разбора). Kubeconfig
# пользователя не меняется: кластер учения — только в dist/admission.
#
# Переменные:
#   ADMISSION_CLUSTER        имя кластера k3d (alveola-admission)
#   ADMISSION_REGISTRY_PORT  порт реестра образов (5055; 5000 на macOS занят)
#   ADMISSION_OIDC_PORT      порт издателя OIDC (5056)
#   ADMISSION_K3S_IMAGE      образ k3s (rancher/k3s:v1.35.4-k3s1)
#   KYVERNO_CHART_VERSION    чарт Kyverno (как в install.sh)
#   ADMISSION_BASE_IMAGE     основа учебных образов (gcr.io/distroless/static-debian12:nonroot)
#   ADMISSION_TLOG           1 — журнал прозрачности Rekor (по умолчанию), 0 — без него
#   ADMISSION_ARGOCD_VERSION версия ArgoCD, чей CRD Application ставится
#                            (v3.5.4 — appVersion чарта ARGOCD_CHART_VERSION
#                            install.sh)

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CLUSTER="${ADMISSION_CLUSTER:-alveola-admission}"
REG_PORT="${ADMISSION_REGISTRY_PORT:-5055}"
OIDC_PORT="${ADMISSION_OIDC_PORT:-5056}"
K3S_IMAGE="${ADMISSION_K3S_IMAGE:-rancher/k3s:v1.35.4-k3s1}"
KYVERNO_CHART_VERSION="${KYVERNO_CHART_VERSION:-3.9.1}"
BASE_IMAGE="${ADMISSION_BASE_IMAGE:-gcr.io/distroless/static-debian12:nonroot}"
WORK="$ROOT/dist/admission"
REGISTRY="${CLUSTER}-registry"
HOST_PREFIX="localhost:${REG_PORT}/alveola"        # с хоста: push и подпись
PREFIX="${REGISTRY}:${REG_PORT}/alveola"           # из кластера: образы подов
ISSUER="https://host.k3d.internal:${OIDC_PORT}"
AUDIENCE="alveola-staging"
REPO="example/alveola"
NS=gateway
TLOG="${ADMISSION_TLOG:-1}"
ARGOCD_VERSION="${ADMISSION_ARGOCD_VERSION:-v3.5.4}"

log() { printf '==> %s\n' "$*" >&2; }
failures=0
pass() { printf 'ok    %s\n' "$*"; }
fail() { printf 'FAIL  %s\n' "$*"; failures=$((failures + 1)); }

oidc_pid=""
cleanup() {
    [[ -n "$oidc_pid" ]] && kill "$oidc_pid" 2>/dev/null || true
    if [[ "${ADMISSION_KEEP:-}" == "1" ]]; then
        log "кластер оставлен: KUBECONFIG=$WORK/admin.kubeconfig; удалить — k3d cluster delete $CLUSTER; docker rm -f $REGISTRY"
        return
    fi
    k3d cluster delete "$CLUSTER" >/dev/null 2>&1 || true
    docker rm -f "$REGISTRY" >/dev/null 2>&1 || true
}
trap cleanup EXIT

rm -rf "$WORK"
mkdir -p "$WORK/oidc"
k3d cluster delete "$CLUSTER" >/dev/null 2>&1 || true
docker rm -f "$REGISTRY" >/dev/null 2>&1 || true

# --- Издатель OIDC (вместо GitHub Actions) --------------------------------
log "издатель OIDC $ISSUER"
go build -o "$WORK/fakeoidc" "$ROOT/test/admission/fakeoidc"
request_token="$(openssl rand -hex 16)"
"$WORK/fakeoidc" -addr "0.0.0.0:${OIDC_PORT}" -dir "$WORK/oidc" -issuer "$ISSUER" \
    -subject "repo:${REPO}:environment:staging" -request-token "$request_token" \
    >"$WORK/fakeoidc.log" 2>&1 &
oidc_pid=$!
for _ in $(seq 1 50); do [[ -f "$WORK/oidc/ready" ]] && break; sleep 0.2; done
[[ -f "$WORK/oidc/ready" ]] || { cat "$WORK/fakeoidc.log" >&2; exit 1; }

# --- Кластер ----------------------------------------------------------------
# Реестр без TLS: containerd узла забирает из него по зеркалу registries.yaml.
cat > "$WORK/registries.yaml" <<YAML
mirrors:
  "${REGISTRY}:${REG_PORT}":
    endpoint:
      - "http://${REGISTRY}:${REG_PORT}"
YAML
log "k3d $CLUSTER ($K3S_IMAGE), OIDC-провайдер — $ISSUER, Client ID $AUDIENCE"
k3d cluster create "$CLUSTER" --image "$K3S_IMAGE" --no-lb --wait --timeout 300s \
    --kubeconfig-update-default=false --kubeconfig-switch-context=false \
    --registry-config "$WORK/registries.yaml" \
    --volume "$WORK/oidc:/etc/alveola-oidc@server:0" \
    --k3s-arg "--disable=traefik@server:0" --k3s-arg "--disable=metrics-server@server:0" \
    --k3s-arg "--kube-apiserver-arg=oidc-issuer-url=${ISSUER}@server:0" \
    --k3s-arg "--kube-apiserver-arg=oidc-client-id=${AUDIENCE}@server:0" \
    --k3s-arg "--kube-apiserver-arg=oidc-username-claim=sub@server:0" \
    --k3s-arg "--kube-apiserver-arg=oidc-ca-file=/etc/alveola-oidc/ca.crt@server:0" >&2
k3d kubeconfig get "$CLUSTER" > "$WORK/admin.kubeconfig"
chmod 600 "$WORK/admin.kubeconfig"
export KUBECONFIG="$WORK/admin.kubeconfig"

log "реестр $REGISTRY:$REG_PORT"
docker run -d --name "$REGISTRY" --network "k3d-$CLUSTER" -p "127.0.0.1:${REG_PORT}:${REG_PORT}" \
    -e "REGISTRY_HTTP_ADDR=0.0.0.0:${REG_PORT}" registry:2 >/dev/null
# Kyverno читает подписи из пода: имя реестра — в записях CoreDNS кластера.
for _ in $(seq 1 60); do kubectl -n kube-system get configmap coredns >/dev/null 2>&1 && break; sleep 2; done
reg_ip="$(docker inspect -f "{{(index .NetworkSettings.Networks \"k3d-$CLUSTER\").IPAddress}}" "$REGISTRY")"
hosts="$(kubectl -n kube-system get configmap coredns -o jsonpath='{.data.NodeHosts}')"
kubectl -n kube-system patch configmap coredns --type merge \
    -p "$(jq -n --arg h "$(printf '%s\n%s %s\n' "$hosts" "$reg_ip" "$REGISTRY")" '{data: {NodeHosts: $h}}')" >/dev/null

# --- Kyverno и политики (как install.sh, одна реплика) -----------------------
log "Kyverno (чарт $KYVERNO_CHART_VERSION)"
helm upgrade --install kyverno kyverno --repo https://kyverno.github.io/kyverno/ \
    --version "$KYVERNO_CHART_VERSION" -n kyverno --create-namespace \
    -f "$ROOT/deploy/policy/kyverno-values.yaml" --set admissionController.replicas=1 \
    --wait --timeout 10m >&2
kubectl create namespace "$NS" >/dev/null
# CRD Application ArgoCD — до политик: Kyverno строит веб-хук политики
# alveola-ci-argocd по ресурсам, известным API-серверу.
log "CRD Application ArgoCD ${ARGOCD_VERSION}"
kubectl apply --server-side -f \
    "https://raw.githubusercontent.com/argoproj/argo-cd/${ARGOCD_VERSION}/manifests/crds/application-crd.yaml" >&2
kubectl wait --for=condition=Established crd/applications.argoproj.io --timeout=60s >&2
kubectl create namespace argocd >/dev/null
kubectl -n kyverno create secret docker-registry registry-pull \
    --docker-server="${REGISTRY}:${REG_PORT}" --docker-username=admission --docker-password=admission >/dev/null

log "ключ подписи и учебные образы"
COSIGN_PASSWORD="" cosign generate-key-pair --output-key-prefix "$WORK/cosign" >/dev/null 2>&1
export COSIGN_PASSWORD=""
image_digest() { docker buildx imagetools inspect "$1" --format '{{json .Manifest}}' | jq -r .digest; }
build_push() {
    local tag="$1"
    printf 'FROM %s\nLABEL ru.alveola.admission=%s\n' "$BASE_IMAGE" "$tag" \
        | docker build -q -t "${HOST_PREFIX}/alveola:${tag}" - >/dev/null
    docker push -q "${HOST_PREFIX}/alveola:${tag}" >/dev/null
}
for tag in signed unsigned no-sbom; do build_push "$tag"; done
syft scan "docker:${HOST_PREFIX}/alveola:signed" -q -o "cyclonedx-json=$WORK/sbom.cdx.json"
# Подпись и перечень состава — целями make sign и make attest-sbom, как в
# конвейере, но ключом вместо keyless.
cosign_flags="--key $WORK/cosign.key"
policy_tlog=true
if [[ "$TLOG" == "0" ]]; then
    cosign_flags+=" --tlog-upload=false"; policy_tlog=false
else
    log "внимание: записи о подписи учебных образов публикуются в общедоступный журнал Rekor (rekor.sigstore.dev) и не удаляются; без публикации — ADMISSION_TLOG=0"
fi
for tag in signed no-sbom; do
    digest="$(image_digest "${HOST_PREFIX}/alveola:${tag}")"
    make -s -C "$ROOT" sign IMAGE="${HOST_PREFIX}/alveola" IMAGE_DIGEST="$digest" COSIGN_FLAGS="$cosign_flags" >&2
done
make -s -C "$ROOT" attest-sbom IMAGE="${HOST_PREFIX}/alveola" SBOM="$WORK/sbom.cdx.json" \
    IMAGE_DIGEST="$(image_digest "${HOST_PREFIX}/alveola:signed")" COSIGN_FLAGS="$cosign_flags" >&2
signed_digest="$(image_digest "${HOST_PREFIX}/alveola:signed")"

log "политики допуска (режим key)"
POLICY_IMAGE_PREFIX="$PREFIX" POLICY_SIGNER_KEY="$WORK/cosign.pub" POLICY_INSECURE_REGISTRY=true POLICY_TLOG="$policy_tlog" \
    "$ROOT/deploy/policy/render.py" > "$WORK/policies.yaml"
# CRD Rollout — до политик: правило alveola-ci-deployer о rollouts
# сопоставляется с API по нему (контроллер выката не нужен).
kubectl apply -f "$ROOT/deploy/policy/rollouts/crd.yaml" >&2
kubectl apply -f "$WORK/policies.yaml" >&2
for p in imagevalidatingpolicy/alveola-verify-images validatingpolicy/alveola-ci-deployer validatingpolicy/alveola-ci-argocd; do
    kubectl wait --for=jsonpath='{.status.conditionStatus.ready}'=true "$p" --timeout=120s >&2
done
# Приложение staging — как его создаёт install.sh (подстановки — значения
# учебного кластера); контроллера ArgoCD нет, объект только хранится.
sed -e "s#@REPO_URL@#https://github.com/${REPO}.git#" -e 's#@REVISION@#main#' \
    -e "s#@IMAGE_REPOSITORY@#${PREFIX}/alveola#" -e "s#@IMAGE_TAG@#$(printf '0%.0s' $(seq 40))#" \
    "$ROOT/deploy/argocd/staging/application.yaml" | kubectl apply -f - >&2
# Веб-хуки Kyverno перенастраиваются асинхронно после готовности политик.
for _ in $(seq 1 60); do
    if ! kubectl -n "$NS" run probe-unsigned --image="${PREFIX}/alveola:unsigned" --restart=Never \
            --dry-run=server -o name >/dev/null 2>&1; then break; fi
    sleep 2
done

pod() { # имя образ — под администратора
    kubectl -n "$NS" run "$1" --image="$2" --restart=Never --command -- /alveola 2>&1
}

init_pod() { # имя образ — подписанный основной образ и init-контейнер с образом
    kubectl -n "$NS" run "$1" --image="${PREFIX}/alveola:signed" --restart=Never \
        --overrides="$(jq -n --arg image "$2" '{spec: {initContainers: [{name: "init", image: $image, command: ["/alveola"]}]}}')" \
        --command -- /alveola 2>&1
}

# --- 1. Подпись (TC-NFR-SEC8-01) ------------------------------------------
log "1. подпись образов (администратор)"
if out="$(pod signed "${PREFIX}/alveola:signed")"; then
    image="$(kubectl -n "$NS" get pod signed -o jsonpath='{.spec.containers[0].image}')"
    if [[ "$image" == *"@${signed_digest}" ]]; then pass "подписанный образ допущен, тег заменён дайджестом: $image"
    else fail "подписанный образ допущен без замены тега дайджестом: $image"; fi
else fail "подписанный образ отвергнут: $out"; fi
if out="$(pod unsigned "${PREFIX}/alveola:unsigned")"; then fail "образ без подписи допущен"
elif grep -q "без подписи конвейера" <<<"$out"; then pass "образ без подписи отвергнут"
else fail "образ без подписи отвергнут не политикой: $out"; fi
if [[ "$TLOG" == "0" ]]; then echo "skip  перечень состава без журнала прозрачности не проверяется (ADMISSION_TLOG=0)"
elif out="$(pod no-sbom "${PREFIX}/alveola:no-sbom")"; then fail "образ без перечня состава допущен"
elif grep -q "перечень состава" <<<"$out"; then pass "образ без подписанного перечня состава отвергнут"
else fail "образ без перечня состава отвергнут не политикой: $out"; fi
if [[ "$TLOG" == "0" ]]; then :
elif out="$(init_pod init-no-sbom "${PREFIX}/alveola:no-sbom")"; then fail "init-контейнер без перечня состава допущен"
elif grep -q "перечень состава" <<<"$out"; then pass "init-контейнер без подписанного перечня состава отвергнут"
else fail "init-контейнер без перечня состава отвергнут не политикой: $out"; fi
if out="$(pod third-party docker.io/library/busybox:1.37)"; then pass "сторонний образ администратора допущен"
else fail "сторонний образ администратора отвергнут: $out"; fi

# --- 2. Федерация OIDC и права конвейера (M-65) ----------------------------
log "2. конвейер: deploy/ci/ci-deployer.sh и kubeconfig задания"
# Пространств имён соседей (проброс портов) в учебном кластере нет.
CI_OIDC_ISSUER="$ISSUER" CI_OIDC_AUDIENCE="$AUDIENCE" CI_KEEP_LEGACY=1 CI_PORT_FORWARD_NAMESPACES="" CI_EXEC_NAMESPACES="" \
    "$ROOT/deploy/ci/ci-deployer.sh" staging "$REPO" "$NS" > "$WORK/ci-vars.env"
ci_user="$(sed -n 's/^CI_USER=//p' "$WORK/ci-vars.env")"
(
    # Окружение задания GitHub Actions: адрес выдачи токена и ключ запроса.
    export ACTIONS_ID_TOKEN_REQUEST_URL="https://localhost:${OIDC_PORT}/token?api-version=2.0"
    export ACTIONS_ID_TOKEN_REQUEST_TOKEN="$request_token"
    export CURL_CA_BUNDLE="$WORK/oidc/ca.crt"
    eval "$(grep -E '^KUBE_(API_SERVER|CA_DATA|OIDC_AUDIENCE)=' "$WORK/ci-vars.env" | sed 's/^/export /')"
    "$ROOT/scripts/ci-kubeconfig.sh" "$WORK/ci/kubeconfig"
    export KUBECONFIG="$WORK/ci/kubeconfig"
    kubectl auth whoami -o jsonpath='{.status.userInfo.username}' > "$WORK/ci/whoami" 2>&1 || true
    kubectl -n "$NS" get secret registry-pull > "$WORK/ci/secret.out" 2>&1 && echo allowed >> "$WORK/ci/secret.out" || true
    deploy() { # имя образ [secret]
        kubectl -n "$NS" create deployment "$1" --image="$2" --dry-run=client -o json \
            | jq --arg s "${3:-alveola-app}" '.spec.template.spec.containers[0].envFrom = [{secretRef: {name: $s}}]
                | .spec.template.spec.automountServiceAccountToken = false' \
            | kubectl apply -f - > "$WORK/ci/$1.out" 2>&1 && echo created >> "$WORK/ci/$1.out" || true
    }
    deploy ci-signed "${PREFIX}/alveola:signed"
    deploy ci-unsigned "${PREFIX}/alveola:unsigned"
    deploy ci-foreign docker.io/amazon/aws-cli:2.37.9
    deploy ci-backup-secret "${PREFIX}/alveola:signed" backup-s3
    # Rollout (R2.5.7; R2.0.5, раздел 4.7): тот же шаблон пода в Rollout.
    rollout() { # имя образ
        kubectl -n "$NS" create deployment "$1" --image="$2" --dry-run=client -o json \
            | jq '.apiVersion = "argoproj.io/v1alpha1" | .kind = "Rollout"
                | .spec.strategy = {blueGreen: {activeService: "alveola"}}
                | .spec.template.spec.containers[0].envFrom = [{secretRef: {name: "alveola-app"}}]
                | .spec.template.spec.automountServiceAccountToken = false' \
            | kubectl apply -f - > "$WORK/ci/$1.out" 2>&1 && echo created >> "$WORK/ci/$1.out" || true
    }
    rollout ci-rollout-signed "${PREFIX}/alveola:signed"
    rollout ci-rollout-foreign docker.io/library/busybox:1.37
    # Приложение ArgoCD (R2.1.1): тот же запрос, что scripts/argocd-deploy.sh,
    # и попытки изменить в нём что-то кроме тега.
    app_patch() { # имя JSON-патч-слияние
        kubectl -n argocd patch application alveola --type merge -p "$2" > "$WORK/ci/$1.out" 2>&1 \
            && echo patched >> "$WORK/ci/$1.out" || true
    }
    sha="$(printf 'a%.0s' $(seq 40))"
    params() { printf '{"spec":{"source":{"helm":{"parameters":[{"name":"image.repository","value":"%s"},{"name":"image.tag","value":"%s"}]}}}}' "$1" "$2"; }
    app_patch argo-tag "$(params "${PREFIX}/alveola" "$sha")"
    app_patch argo-foreign "$(params docker.io/library/busybox "$sha")"
    app_patch argo-tag-latest "$(params "${PREFIX}/alveola" latest)"
    app_patch argo-revision '{"spec":{"source":{"targetRevision":"attacker-branch"}}}'
    app_patch argo-values '{"spec":{"source":{"helm":{"values":"image:\n  repository: docker.io/library/busybox\n"}}}}'
    kubectl -n argocd patch application alveola --type json -p '[{"op":"remove","path":"/spec/syncPolicy/automated"}]' \
        > "$WORK/ci/argo-no-sync.out" 2>&1 && echo patched >> "$WORK/ci/argo-no-sync.out" || true
)
whoami="$(cat "$WORK/ci/whoami")"
if [[ "$whoami" == "$ci_user" && "$whoami" == "${ISSUER}#repo:${REPO}:environment:staging" ]]; then
    pass "kubeconfig задания входит токеном OIDC: $whoami"
else fail "имя пользователя задания: $whoami (ожидалось $ci_user)"; fi
if grep -q "Forbidden\|forbidden" "$WORK/ci/secret.out"; then pass "Secret конвейеру недоступны"
else fail "конвейер читает Secret: $(cat "$WORK/ci/secret.out")"; fi
if grep -q created "$WORK/ci/ci-signed.out"; then pass "конвейер выкатывает подписанный образ"
else fail "подписанный выкат конвейера отвергнут: $(cat "$WORK/ci/ci-signed.out")"; fi
if grep -q "только образы реестра платформы" "$WORK/ci/ci-foreign.out"; then pass "чужой образ конвейера отвергнут"
else fail "чужой образ конвейера: $(cat "$WORK/ci/ci-foreign.out")"; fi
if grep -q "только на Secret чарта" "$WORK/ci/ci-backup-secret.out"; then pass "Secret копий в выкате конвейера отвергнут"
else fail "Secret копий в выкате конвейера: $(cat "$WORK/ci/ci-backup-secret.out")"; fi
if grep -q created "$WORK/ci/ci-rollout-signed.out"; then pass "конвейер создаёт Rollout с образом реестра"
else fail "Rollout конвейера с образом реестра отвергнут: $(cat "$WORK/ci/ci-rollout-signed.out")"; fi
if grep -q "только образы реестра платформы" "$WORK/ci/ci-rollout-foreign.out"; then pass "Rollout конвейера с чужим образом отвергнут"
else fail "Rollout конвейера с чужим образом: $(cat "$WORK/ci/ci-rollout-foreign.out")"; fi
if grep -q patched "$WORK/ci/argo-tag.out" \
    && [[ "$(kubectl -n argocd get application alveola -o 'jsonpath={.spec.source.helm.parameters[?(@.name=="image.tag")].value}')" == "$(printf 'a%.0s' $(seq 40))" ]]; then
    pass "конвейер задаёт тег образа приложению ArgoCD"
else fail "тег образа приложения ArgoCD: $(cat "$WORK/ci/argo-tag.out")"; fi
for c in argo-foreign:"чужой репозиторий образа" argo-tag-latest:"тег не SHA" argo-revision:"другая ветка" \
         argo-values:"встроенные значения чарта" argo-no-sync:"выключение синхронизации"; do
    f="${c%%:*}"; what="${c#*:}"
    if grep -q "alveola-ci-argocd" "$WORK/ci/$f.out" && ! grep -q patched "$WORK/ci/$f.out"; then
        pass "приложение ArgoCD: ${what} отвергнут(а) политикой"
    else fail "приложение ArgoCD, ${what}: $(cat "$WORK/ci/$f.out")"; fi
done
# Deployment с неподписанным образом своего реестра создаётся (проверка
# подписи — на подах), но подов не получает: ReplicaSet — FailedCreate.
kubectl -n "$NS" rollout status deployment/ci-signed --timeout=10s >/dev/null 2>&1 || true
for _ in $(seq 1 30); do
    events="$(kubectl -n "$NS" get events --field-selector reason=FailedCreate -o jsonpath='{range .items[*]}{.involvedObject.name}: {.message}{"\n"}{end}')"
    grep -q "^ci-unsigned-.*без подписи конвейера" <<<"$events" && break
    sleep 2
done
if grep -q "^ci-unsigned-.*без подписи конвейера" <<<"$events" \
    && [[ -z "$(kubectl -n "$NS" get pods -l app=ci-unsigned -o name)" ]]; then
    pass "Deployment конвейера с неподписанным образом не получил подов (FailedCreate)"
else fail "Deployment с неподписанным образом: подов $(kubectl -n "$NS" get pods -l app=ci-unsigned -o name | wc -l), события: $events"; fi
if [[ -n "$(kubectl -n "$NS" get pods -l app=ci-signed -o name)" ]]; then pass "Deployment конвейера с подписанным образом получил под"
else fail "у Deployment с подписанным образом нет подов"; fi

# --- 3. Kyverno недоступен ---------------------------------------------------
# Процесс Kyverno останавливается сигналом STOP — завис, как при
# перегрузке: веб-хук не отвечает (тайм-аут 30 с). Остановка реплик и
# изоляция сетью для проверки не годятся: при штатном завершении Kyverno
# сам удаляет свои веб-хуки, а API-сервер k3s достаёт под и мимо Service
# без конечных точек и NetworkPolicy (R1.8.1, раздел «Типичные ошибки»).
log "3. Kyverno не отвечает"
node="k3d-${CLUSTER}-server-0"
# shellcheck disable=SC2016 # $2 и $1 — для awk внутри узла
kyverno_pid='$(ps -o pid,args | awk '"'"'$2 == "/ko-app/kyverno" {print $1}'"'"')'
docker exec "$node" sh -c "kill -STOP $kyverno_pid"
if out="$(pod third-party-down docker.io/library/busybox:1.37)"; then pass "сторонний образ администратора допущен без Kyverno"
else fail "без Kyverno отвергнут сторонний образ: $out"; fi
if out="$(pod signed-down "${PREFIX}/alveola:signed")"; then fail "без Kyverno образ реестра допущен без проверки"
elif grep -q "failed calling webhook" <<<"$out"; then pass "без Kyverno образ реестра не допущен (failurePolicy: Fail)"
else fail "без Kyverno образ реестра отвергнут не отказом веб-хука: $out"; fi
docker exec "$node" sh -c "kill -CONT $kyverno_pid"

echo
if (( failures )); then echo "test-admission: отказов — $failures"; exit 1; fi
echo "test-admission: все проверки пройдены"
