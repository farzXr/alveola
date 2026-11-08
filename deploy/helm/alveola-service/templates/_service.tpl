{{- /*
Общий шаблон выделенного сервиса (R2.5.1). Чарт сервиса — одна строка:

  {{ include "alveola-service.all" . }}

Состав: ServiceAccount без токена в поде, Service с портом gRPC через
waypoint, Rollout вместо Deployment (R2.0.5: spec.template, без workloadRef;
стратегии с шагами — R2.5.7), PodDisruptionBudget, сетевая политика.
mesh.enabled — waypoint пространства имён сервиса и две политики доступа
(R2.0.2): на waypoint — перечень вызывающих по ServiceAccount, на подах — L4
только от waypoint, иначе запрос прямо на IP пода обошёл бы перечень.
Waypoint одного пространства имён на несколько сервисов создаёт один чарт:
mesh.waypoint.backends и backendCallersFrom — остальные сервисы и их
вызывающие (сетевая политика waypoint).
ports.grpc пусто (R2.5.3: конвейер приёма без входящего контракта) — ни
Service, ни waypoint, ни перечня вызывающих: только служебный порт.
directPorts (R2.5.5: точка входа устройств) — порты мимо waypoint: TCP без
разбора HTTP, свой Service <имя>-<порт> без метки waypoint, вход — только из
перечисленных пространств имён сетки.
*/ -}}

{{- define "alveola-service.name" -}}
{{- .Chart.Name -}}
{{- end -}}

{{- define "alveola-service.selectorLabels" -}}
app.kubernetes.io/name: {{ include "alveola-service.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "alveola-service.labels" -}}
{{ include "alveola-service.selectorLabels" . }}
app.kubernetes.io/version: {{ .Values.image.tag | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- /* Тег обязателен и не latest: как у монолита, выкат указывает проверенный конвейером образ. */ -}}
{{- define "alveola-service.image" -}}
{{- $tag := required "image.tag обязателен" .Values.image.tag -}}
{{- if eq $tag "latest" -}}{{- fail "image.tag: latest запрещён" -}}{{- end -}}
{{- if .Values.image.digest -}}
{{ .Values.image.repository }}@{{ .Values.image.digest }}
{{- else -}}
{{ .Values.image.repository }}:{{ $tag }}
{{- end -}}
{{- end -}}

{{- define "alveola-service.all" -}}
{{ include "alveola-service.serviceaccount" . }}
---
{{- if .Values.ports.grpc }}
{{ include "alveola-service.service" . }}
---
{{- end }}
{{- range .Values.directPorts }}
{{ include "alveola-service.directService" (dict "root" $ "port" .) }}
---
{{- end }}
{{ include "alveola-service.rollout" . }}
---
{{ include "alveola-service.pdb" . }}
{{- if .Values.networkPolicy.enabled }}
---
{{ include "alveola-service.networkpolicy" . }}
{{- end }}
{{- if .Values.mesh.enabled }}
---
{{ include "alveola-service.mesh" . }}
{{- end }}
{{- end -}}

{{- define "alveola-service.serviceaccount" -}}
# Удостоверение сетки и вход в OpenBao; токена API Kubernetes в поде нет.
apiVersion: v1
kind: ServiceAccount
metadata:
  name: {{ include "alveola-service.name" . }}
  labels:
    {{- include "alveola-service.labels" . | nindent 4 }}
automountServiceAccountToken: false
{{- end -}}

{{- define "alveola-service.service" -}}
# appProtocol grpc — waypoint разбирает HTTP/2 и балансирует каждый вызов,
# а не соединение: gRPC держит одно соединение часами, и без этого весь
# поток шёл бы в одну реплику.
apiVersion: v1
kind: Service
metadata:
  name: {{ include "alveola-service.name" . }}
  labels:
    {{- include "alveola-service.labels" . | nindent 4 }}
    {{- if .Values.mesh.enabled }}
    istio.io/use-waypoint: waypoint
    {{- end }}
spec:
  type: ClusterIP
  selector:
    {{- include "alveola-service.selectorLabels" . | nindent 4 }}
  ports:
    - name: grpc
      port: {{ .Values.ports.grpc }}
      targetPort: grpc
      appProtocol: grpc
    - name: ops
      port: {{ .Values.ports.ops }}
      targetPort: ops
{{- end -}}

{{- define "alveola-service.directService" -}}
{{- $root := .root -}}
# Порт мимо waypoint (directPorts): соединение доходит до пода без разбора
# HTTP — TLS пропускается до приложения, проверка клиента — его.
apiVersion: v1
kind: Service
metadata:
  name: {{ printf "%s-%s" (include "alveola-service.name" $root) .port.name }}
  labels:
    {{- include "alveola-service.labels" $root | nindent 4 }}
spec:
  type: ClusterIP
  selector:
    {{- include "alveola-service.selectorLabels" $root | nindent 4 }}
  ports:
    - name: {{ .port.name }}
      port: {{ .port.port }}
      targetPort: {{ .port.name }}
{{- end -}}

{{- define "alveola-service.rollout" -}}
# Rollout вместо Deployment с первого выката (R2.0.5): смена вида объекта
# позже — пересоздание подов. Канарейка без шагов — обычное скользящее
# обновление; шаги и анализ метрик добавит R2.5.7.
apiVersion: argoproj.io/v1alpha1
kind: Rollout
metadata:
  name: {{ include "alveola-service.name" . }}
  labels:
    {{- include "alveola-service.labels" . | nindent 4 }}
spec:
  replicas: {{ .Values.replicas }}
  revisionHistoryLimit: 5
  selector:
    matchLabels:
      {{- include "alveola-service.selectorLabels" . | nindent 6 }}
  strategy:
    canary:
      maxSurge: 1
      maxUnavailable: 0
  template:
    metadata:
      labels:
        {{- include "alveola-service.labels" . | nindent 8 }}
      annotations:
        prometheus.io/scrape: "true"
        prometheus.io/port: {{ .Values.ports.ops | quote }}
        prometheus.io/path: /metrics
    spec:
      serviceAccountName: {{ include "alveola-service.name" . }}
      # Без переменных ссылок на сервисы: неизвестный ключ ALVEOLA_* —
      # ошибка загрузки конфигурации (00-conventions.md, раздел 5).
      enableServiceLinks: false
      automountServiceAccountToken: false
      {{- with .Values.imagePullSecrets }}
      imagePullSecrets:
        {{- toYaml . | nindent 8 }}
      {{- end }}
      # Больше grpc.shutdown_timeout (20 с) с запасом на preStop.
      terminationGracePeriodSeconds: 30
      securityContext:
        runAsNonRoot: true
        seccompProfile:
          type: RuntimeDefault
      affinity:
        podAntiAffinity:
          {{- if eq .Values.podAntiAffinity "required" }}
          requiredDuringSchedulingIgnoredDuringExecution:
            - topologyKey: kubernetes.io/hostname
              labelSelector:
                matchLabels:
                  {{- include "alveola-service.selectorLabels" . | nindent 18 }}
          {{- else }}
          preferredDuringSchedulingIgnoredDuringExecution:
            - weight: 100
              podAffinityTerm:
                topologyKey: kubernetes.io/hostname
                labelSelector:
                  matchLabels:
                    {{- include "alveola-service.selectorLabels" . | nindent 20 }}
          {{- end }}
      containers:
        - name: {{ include "alveola-service.name" . }}
          image: {{ include "alveola-service.image" . }}
          imagePullPolicy: {{ .Values.image.pullPolicy }}
          args: ["serve"]
          ports:
            {{- if .Values.ports.grpc }}
            - name: grpc
              containerPort: {{ .Values.ports.grpc }}
            {{- end }}
            - name: ops
              containerPort: {{ .Values.ports.ops }}
            {{- range .Values.directPorts }}
            - name: {{ .name }}
              containerPort: {{ .port }}
            {{- end }}
          env:
            - name: ALVEOLA_APP__INSTANCE_ID
              valueFrom:
                fieldRef:
                  fieldPath: metadata.name
            - {name: ALVEOLA_OTEL__SERVICE_NAME, value: {{ include "alveola-service.name" . | quote }}}
            {{- if .Values.ports.grpc }}
            - {name: ALVEOLA_GRPC__ADDR, value: {{ printf ":%v" .Values.ports.grpc | quote }}}
            {{- end }}
            - {name: ALVEOLA_HTTP__OPS_ADDR, value: {{ printf ":%v" .Values.ports.ops | quote }}}
            {{- range $section, $keys := .Values.config }}
            {{- range $key, $value := $keys }}
            - name: {{ printf "ALVEOLA_%s__%s" (upper $section) (upper $key) }}
              value: {{ if kindIs "slice" $value }}{{ join "," $value | quote }}{{ else }}{{ $value | toString | quote }}{{ end }}
            {{- end }}
            {{- end }}
          envFrom:
            - secretRef:
                name: {{ .Values.secret }}
          startupProbe:
            httpGet: {path: /healthz, port: ops}
            periodSeconds: 2
            failureThreshold: 30
          livenessProbe:
            httpGet: {path: /healthz, port: ops}
            periodSeconds: 10
            failureThreshold: 3
          readinessProbe:
            httpGet: {path: /readyz, port: ops}
            periodSeconds: 5
            failureThreshold: 2
          lifecycle:
            # Пауза до SIGTERM: сетка и балансировка убирают под, новые
            # вызовы ещё приходят и обслуживаются.
            preStop:
              sleep:
                seconds: 5
          resources:
            {{- toYaml .Values.resources | nindent 12 }}
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            runAsNonRoot: true
            runAsUser: 65532
            runAsGroup: 65532
            capabilities:
              drop: ["ALL"]
            seccompProfile:
              type: RuntimeDefault
          {{- if or .Values.openbao.enabled .Values.mounts }}
          volumeMounts:
            {{- if .Values.openbao.enabled }}
            - {name: openbao-token, mountPath: /var/run/secrets/openbao, readOnly: true}
            {{- end }}
            {{- range .Values.mounts }}
            - {name: {{ .name }}, mountPath: {{ .path }}, readOnly: true}
            {{- end }}
          {{- end }}
      {{- if or .Values.openbao.enabled .Values.mounts }}
      volumes:
        {{- if .Values.openbao.enabled }}
        # Вход в OpenBao токеном учётной записи с аудиторией openbao (R2.1.4).
        - name: openbao-token
          projected:
            sources:
              - serviceAccountToken:
                  audience: {{ .Values.openbao.audience }}
                  expirationSeconds: 3600
                  path: token
        {{- end }}
        {{- range .Values.mounts }}
        - name: {{ .name }}
          {{- omit . "name" "path" | toYaml | nindent 10 }}
        {{- end }}
      {{- end }}
{{- end -}}

{{- define "alveola-service.pdb" -}}
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: {{ include "alveola-service.name" . }}
  labels:
    {{- include "alveola-service.labels" . | nindent 4 }}
spec:
  minAvailable: 1
  selector:
    matchLabels:
      {{- include "alveola-service.selectorLabels" . | nindent 6 }}
{{- end -}}

{{- define "alveola-service.networkpolicy" -}}
{{- $mesh := .Values.mesh.enabled -}}
# Вход: gRPC — от waypoint (при сетке, HBONE 15008) либо от вызывающих;
# служебный порт — Prometheus; пробы приходят с адреса istio-cni
# 169.254.7.127. Выход — перечень зависимостей.
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: {{ include "alveola-service.name" . }}
  labels:
    {{- include "alveola-service.labels" . | nindent 4 }}
spec:
  podSelector:
    matchLabels:
      {{- include "alveola-service.selectorLabels" . | nindent 6 }}
  policyTypes: ["Ingress", "Egress"]
  ingress:
    {{- if .Values.ports.grpc }}
    - from:
        {{- if $mesh }}
        - podSelector:
            matchLabels:
              gateway.networking.k8s.io/gateway-name: waypoint
        {{- else }}
        {{- toYaml .Values.networkPolicy.callersFrom | nindent 8 }}
        {{- end }}
      ports:
        - port: grpc
        {{- if $mesh }}
        - port: 15008
        {{- end }}
    {{- end }}
    {{- with .Values.networkPolicy.metricsFrom }}
    - from:
        {{- toYaml . | nindent 8 }}
      ports:
        - port: ops
        {{- if $mesh }}
        - port: 15008
        {{- end }}
    {{- end }}
    {{- if $mesh }}
    - from:
        - ipBlock:
            cidr: 169.254.7.127/32
      ports:
        - port: ops
    {{- end }}
    {{- with .Values.opsPlaintextFrom }}
    # Вебхук источника вне сетки (брокер MQTT, R2.5.4): открытый текст на
    # служебный порт, только от перечисленных подов.
    - from:
        {{- toYaml . | nindent 8 }}
      ports:
        - port: ops
    {{- end }}
    {{- range .Values.directPorts }}
    - from:
        {{- range .fromNamespaces }}
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: {{ . }}
        {{- end }}
      ports:
        - port: {{ .name }}
        {{- if $mesh }}
        - port: 15008
        {{- end }}
    {{- end }}
  egress:
    - to:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: kube-system
          podSelector:
            matchLabels:
              k8s-app: kube-dns
      ports:
        - {port: 53, protocol: UDP}
        - {port: 53, protocol: TCP}
    {{- /* extraDependencies — то, что отличается по окружениям: значение-список values заменяется целиком. */ -}}
    {{- range concat .Values.networkPolicy.dependencies (.Values.networkPolicy.extraDependencies | default list) }}
    - ports:
        {{- toYaml .ports | nindent 8 }}
        {{- if and $mesh .mesh }}
        - port: 15008
        {{- end }}
      {{- with .to }}
      to:
        {{- toYaml . | nindent 8 }}
      {{- end }}
    {{- end }}
{{- end -}}

{{- define "alveola-service.mesh" -}}
{{- $ns := .Release.Namespace -}}
{{- $name := include "alveola-service.name" . -}}
{{- if and .Values.ports.grpc .Values.mesh.waypoint.create }}
# Две реплики на разных узлах: waypoint — звено пути каждого вызова.
apiVersion: v1
kind: ConfigMap
metadata:
  name: waypoint-params
  labels:
    {{- include "alveola-service.labels" . | nindent 4 }}
data:
  deployment: |
    spec:
      replicas: {{ .Values.mesh.waypoint.replicas }}
      template:
        spec:
          topologySpreadConstraints:
            - maxSkew: 1
              topologyKey: kubernetes.io/hostname
              whenUnsatisfiable: {{ .Values.mesh.waypoint.spreadPolicy }}
              labelSelector:
                matchLabels:
                  gateway.networking.k8s.io/gateway-name: waypoint
---
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: waypoint
  # Метки шлюза Istio переносит на поды waypoint: метки селектора здесь
  # добавили бы их в endpoints Service сервиса и в его PDB.
  labels:
    istio.io/waypoint-for: service
spec:
  gatewayClassName: istio-waypoint
  infrastructure:
    parametersRef:
      group: ""
      kind: ConfigMap
      name: waypoint-params
  listeners:
    - name: mesh
      port: 15008
      protocol: HBONE
---
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: waypoint
  labels:
    {{- include "alveola-service.labels" . | nindent 4 }}
spec:
  maxUnavailable: 1
  selector:
    matchLabels:
      gateway.networking.k8s.io/gateway-name: waypoint
---
# waypoint: вход — от вызывающих на HBONE 15008; выход — DNS, istiod и поды
# сервиса.
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: waypoint
  labels:
    {{- include "alveola-service.labels" . | nindent 4 }}
spec:
  podSelector:
    matchLabels:
      gateway.networking.k8s.io/gateway-name: waypoint
  policyTypes: ["Ingress", "Egress"]
  ingress:
    - from:
        {{- toYaml (concat .Values.networkPolicy.callersFrom (.Values.mesh.waypoint.backendCallersFrom | default list)) | nindent 8 }}
      ports:
        - port: 15008
  egress:
    - to:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: kube-system
          podSelector:
            matchLabels:
              k8s-app: kube-dns
      ports:
        - {port: 53, protocol: UDP}
        - {port: 53, protocol: TCP}
    - to:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: istio-system
          podSelector:
            matchLabels:
              app: istiod
      ports:
        - port: 15012
    - to:
        - podSelector:
            matchLabels:
              {{- include "alveola-service.selectorLabels" . | nindent 14 }}
      ports:
        - port: {{ .Values.ports.grpc }}
        - port: 15008
    {{- /* Другие сервисы того же пространства имён за этим waypoint (R2.5.5: devices рядом с device-runtime). */ -}}
    {{- range .Values.mesh.waypoint.backends }}
    - to:
        - podSelector:
            matchLabels:
              app.kubernetes.io/name: {{ .name }}
      ports:
        - port: {{ .port }}
        - port: 15008
    {{- end }}
---
{{- end }}
{{- if .Values.ports.grpc }}
# Кто вызывает контракт сервиса: перечень ServiceAccount на waypoint. Новый
# вызывающий — строка в mesh.callers того же чарта.
apiVersion: security.istio.io/v1
kind: AuthorizationPolicy
metadata:
  name: {{ $name }}-callers
  labels:
    {{- include "alveola-service.labels" . | nindent 4 }}
spec:
  targetRefs:
    - kind: Service
      group: ""
      name: {{ $name }}
  action: ALLOW
  rules:
    - from:
        - source:
            principals:
              {{- toYaml .Values.mesh.callers | nindent 14 }}
---
{{- end }}
# L4 на подах: контракт — только от waypoint, служебный порт — только от
# Prometheus. Без неё запрос прямо на IP пода обходит перечень вызывающих.
apiVersion: security.istio.io/v1
kind: AuthorizationPolicy
metadata:
  name: {{ $name }}-via-waypoint
  labels:
    {{- include "alveola-service.labels" . | nindent 4 }}
spec:
  selector:
    matchLabels:
      {{- include "alveola-service.selectorLabels" . | nindent 6 }}
  action: ALLOW
  rules:
    {{- if .Values.ports.grpc }}
    - from:
        - source:
            principals: [{{ printf "cluster.local/ns/%s/sa/waypoint" $ns | quote }}]
      to:
        - operation:
            ports: [{{ .Values.ports.grpc | quote }}]
    {{- end }}
    - from:
        - source:
            namespaces: ["observability"]
      to:
        - operation:
            ports: [{{ .Values.ports.ops | quote }}]
    {{- range .Values.directPorts }}
    # Порт мимо waypoint (directPorts): только из перечисленных
    # пространств имён.
    - from:
        - source:
            namespaces: {{ toJson .fromNamespaces }}
      to:
        - operation:
            ports: [{{ .port | quote }}]
    {{- end }}
    {{- if .Values.opsPlaintextFrom }}
    # Источник вне сетки идентичности не предъявляет: служебный порт
    # открыт на уровне сетки, а источники ограничивает NetworkPolicy
    # (opsPlaintextFrom).
    - to:
        - operation:
            ports: [{{ .Values.ports.ops | quote }}]
    {{- end }}
{{- if .Values.opsPlaintextFrom }}
---
# Служебный порт принимает открытый текст: источник opsPlaintextFrom вне
# сетки (брокер MQTT, istio.io/dataplane-mode: none), остальные порты — только
# mTLS.
apiVersion: security.istio.io/v1
kind: PeerAuthentication
metadata:
  name: {{ $name }}-ops-plaintext
  labels:
    {{- include "alveola-service.labels" . | nindent 4 }}
spec:
  selector:
    matchLabels:
      {{- include "alveola-service.selectorLabels" . | nindent 6 }}
  mtls:
    mode: STRICT
  portLevelMtls:
    {{ .Values.ports.ops | quote }}:
      mode: PERMISSIVE
{{- end }}
{{- end -}}
