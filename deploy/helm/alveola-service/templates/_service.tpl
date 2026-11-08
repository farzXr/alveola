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
перечисленных пространств имён сетки. Пустой fromNamespaces (R2.5.6: консоль
поддержки Gateway) — порт без входа по сети: только kubectl port-forward.
leaderElection.enabled (R2.5.6: планировщик) — аренда Kubernetes Lease
активной реплики: токен API Kubernetes в поде, исходящие к API, Role и
RoleBinding на аренды своего пространства имён (leaderElection.rbac: false —
их создаёт администратор: проект ArgoCD RBAC не применяет).
publisher.enabled (R2.5.6) — публикатор отношений исходящей таблицы сервиса
(<сервис> outbox-publisher): свой Deployment того же образа, своя учётная
запись, свой Secret с ключом Permify и своя конфигурация (publisher.config).
rollout (R2.5.7; 11-cicd-and-environments.md, раздел 3.2) — стратегия выката:
canary — доля трафика по шагам rollout.steps с фоновым анализом скорости
расходования бюджета (AnalysisTemplate <имя>-burn-rate), маршрут доли —
GRPCRoute на waypoint (traffic: mesh) либо TraefikService точки входа
(traffic: traefik); blueGreen — потребители сообщений: новая версия рядом,
анализ ошибок и отставания до переключения (<имя>-consumer), прежняя версия
держится scaleDownDelaySeconds; rolling — замена реплик без шагов
(планировщик).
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
{{- $r := include "alveola-service.rolloutValues" . | fromYaml -}}
{{ include "alveola-service.serviceaccount" . }}
---
{{- if or .Values.ports.grpc (eq $r.strategy "blueGreen") }}
{{ include "alveola-service.service" . }}
---
{{- end }}
{{- range .Values.directPorts }}
{{ include "alveola-service.directService" (dict "root" $ "port" .) }}
---
{{- end }}
{{- if ne $r.strategy "rolling" }}
{{ include "alveola-service.rolloutObjects" (dict "root" . "r" $r) }}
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
{{- $le := .Values.leaderElection | default dict }}
{{- if and $le.enabled (ne $le.rbac false) }}
---
{{ include "alveola-service.leaderRBAC" . }}
{{- end }}
{{- if (.Values.publisher | default dict).enabled }}
---
{{ include "alveola-service.publisher" . }}
{{- end }}
{{- end -}}

{{- /* Имя аренды Kubernetes Lease активной реплики: leaderElection.lease, по умолчанию — имя сервиса. */ -}}
{{- define "alveola-service.leaseName" -}}
{{- (.Values.leaderElection | default dict).lease | default (include "alveola-service.name" .) -}}
{{- end -}}

{{- define "alveola-service.leaderRBAC" -}}
# Аренда активной реплики (leaderElection, R2.5.6): создание аренды и чтение
# и продление только своей. Права на создание resourceNames не сужает.
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: {{ include "alveola-service.name" . }}-leader
  labels:
    {{- include "alveola-service.labels" . | nindent 4 }}
rules:
  - apiGroups: [coordination.k8s.io]
    resources: [leases]
    verbs: [create]
  - apiGroups: [coordination.k8s.io]
    resources: [leases]
    resourceNames: [{{ include "alveola-service.leaseName" . | quote }}]
    verbs: [get, update]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: {{ include "alveola-service.name" . }}-leader
  labels:
    {{- include "alveola-service.labels" . | nindent 4 }}
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: {{ include "alveola-service.name" . }}-leader
subjects:
  - kind: ServiceAccount
    name: {{ include "alveola-service.name" . }}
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
{{ include "alveola-service.svc" (dict "root" . "name" (include "alveola-service.name" .) "waypoint" .Values.mesh.enabled) }}
{{- end -}}

{{- /*
Service сервиса и его варианты выката (<имя>-stable, -canary, -preview):
порты gRPC (если есть) и служебный. Селектор вариантов дополняет меткой
rollouts-pod-template-hash контроллер выката. waypoint — метка
istio.io/use-waypoint: только у Service, который вызывают по имени (у
вариантов её нет: их адреса — цели маршрута waypoint, а не вызывающих).
*/ -}}
{{- define "alveola-service.svc" -}}
{{- $root := .root -}}
# appProtocol grpc — waypoint разбирает HTTP/2 и балансирует каждый вызов,
# а не соединение: gRPC держит одно соединение часами, и без этого весь
# поток шёл бы в одну реплику.
apiVersion: v1
kind: Service
metadata:
  name: {{ .name }}
  labels:
    {{- include "alveola-service.labels" $root | nindent 4 }}
    {{- if and .waypoint $root.Values.ports.grpc }}
    istio.io/use-waypoint: waypoint
    {{- end }}
spec:
  type: ClusterIP
  selector:
    {{- include "alveola-service.selectorLabels" $root | nindent 4 }}
  ports:
    {{- if $root.Values.ports.grpc }}
    - name: grpc
      port: {{ $root.Values.ports.grpc }}
      targetPort: grpc
      appProtocol: grpc
    {{- end }}
    - name: ops
      port: {{ $root.Values.ports.ops }}
      targetPort: ops
{{- end -}}

{{- /*
Значения выката с умолчаниями (11-cicd-and-environments.md, раздел 3.2):
шаги 5 → 25 → 50 → 100 %, окно анализа 15 минут, цель 99,9 % (бюджет
0,1 %), удержание прежней версии потребителя 15 минут.
*/ -}}
{{- define "alveola-service.rolloutValues" -}}
{{- $v := .Values.rollout | default dict -}}
{{- $a := $v.analysis | default dict -}}
{{- $strategy := $v.strategy | default "canary" -}}
{{- if not (has $strategy (list "canary" "blueGreen" "rolling")) -}}
{{- fail (printf "rollout.strategy: canary, blueGreen или rolling, а не %q" $strategy) -}}
{{- end -}}
{{- $traffic := $v.traffic | default "mesh" -}}
{{- if eq $strategy "canary" -}}
{{- if not (has $traffic (list "mesh" "traefik")) -}}
{{- fail (printf "rollout.traffic: mesh или traefik, а не %q" $traffic) -}}
{{- end -}}
{{- if and (eq $traffic "mesh") (not .Values.ports.grpc) -}}
{{- fail "rollout.traffic=mesh: доля трафика задаётся маршрутом gRPC, а ports.grpc пуст" -}}
{{- end -}}
{{- if and (eq $traffic "traefik") (not $v.trafficPort) -}}
{{- fail "rollout.traffic=traefik: rollout.trafficPort — имя порта directPorts точки входа" -}}
{{- end -}}
{{- end -}}
strategy: {{ $strategy }}
traffic: {{ $traffic }}
trafficPort: {{ $v.trafficPort | default "" | quote }}
steps: {{ toJson (ternary (list 5 25 50) $v.steps (kindIs "invalid" $v.steps)) }}
pause: {{ $v.pause | default "15m" | quote }}
scaleDownDelaySeconds: {{ ternary 900 $v.scaleDownDelaySeconds (kindIs "invalid" $v.scaleDownDelaySeconds) }}
analysis:
  enabled: {{ ternary true $a.enabled (kindIs "invalid" $a.enabled) }}
  prometheus: {{ $a.prometheus | default "http://prometheus.observability.svc:9090" | quote }}
  window: {{ $a.window | default "15m" | quote }}
  interval: {{ $a.interval | default "1m" | quote }}
  initialDelay: {{ $a.initialDelay | default "2m" | quote }}
  count: {{ $a.count | default 5 }}
  objective: {{ $a.objective | default 0.999 }}
  slo: {{ $a.slo | default "" | quote }}
  lagGroups: {{ $a.lagGroups | default "" | quote }}
  lagMax: {{ $a.lagMax | default 1000 }}
{{- end -}}

{{- define "alveola-service.directService" -}}
{{- $root := .root -}}
# Порт мимо waypoint (directPorts): соединение доходит до пода без разбора
# HTTP — TLS пропускается до приложения, проверка клиента — его.
apiVersion: v1
kind: Service
metadata:
  name: {{ .name | default (printf "%s-%s" (include "alveola-service.name" $root) .port.name) }}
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

{{- /*
Объекты выката (R2.5.7): варианты Service, маршрут доли трафика и шаблон
анализа. canary + mesh — <имя>-stable и <имя>-canary, GRPCRoute <имя> на
Service <имя> (его разбирает waypoint пространства имён; веса меняет плагин
Gateway API контроллера выката); canary + traefik — <имя>-<порт>-stable и
-canary порта точки входа и TraefikService <имя>-<порт> с весами (на него
указывает IngressRoute чарта); blueGreen — <имя>-preview.
*/ -}}
{{- define "alveola-service.rolloutObjects" -}}
{{- $root := .root -}}
{{- $r := .r -}}
{{- $name := include "alveola-service.name" $root -}}
{{- if eq $r.strategy "blueGreen" }}
{{ include "alveola-service.svc" (dict "root" $root "name" (printf "%s-preview" $name) "waypoint" false) }}
---
{{- else if eq $r.traffic "mesh" }}
{{ include "alveola-service.svc" (dict "root" $root "name" (printf "%s-stable" $name) "waypoint" false) }}
---
{{ include "alveola-service.svc" (dict "root" $root "name" (printf "%s-canary" $name) "waypoint" false) }}
---
# Доля трафика на waypoint (GAMMA): вызовы Service <имя> waypoint
# направляет вариантам по весам; веса меняет контроллер выката, ArgoCD их
# не сверяет (ignoreDifferences приложения).
apiVersion: gateway.networking.k8s.io/v1
kind: GRPCRoute
metadata:
  name: {{ $name }}
  labels:
    {{- include "alveola-service.labels" $root | nindent 4 }}
spec:
  parentRefs:
    - group: ""
      kind: Service
      name: {{ $name }}
      port: {{ $root.Values.ports.grpc }}
  rules:
    - backendRefs:
        - name: {{ $name }}-stable
          port: {{ $root.Values.ports.grpc }}
          weight: 100
        - name: {{ $name }}-canary
          port: {{ $root.Values.ports.grpc }}
          weight: 0
---
{{- else }}
{{- $port := dict -}}
{{- range $root.Values.directPorts }}{{ if eq .name $r.trafficPort }}{{ $port = . }}{{ end }}{{ end -}}
{{- if not $port.name -}}
{{- fail (printf "rollout.trafficPort=%s: нет такого порта в directPorts" $r.trafficPort) -}}
{{- end }}
{{- $base := printf "%s-%s" $name $port.name }}
{{ include "alveola-service.directService" (dict "root" $root "port" $port "name" (printf "%s-stable" $base)) }}
---
{{ include "alveola-service.directService" (dict "root" $root "port" $port "name" (printf "%s-canary" $base)) }}
---
# Доля трафика точки входа: Traefik делит запросы между вариантами по весам
# (их меняет контроллер выката, ArgoCD их не сверяет).
apiVersion: traefik.io/v1alpha1
kind: TraefikService
metadata:
  name: {{ $base }}
  labels:
    {{- include "alveola-service.labels" $root | nindent 4 }}
spec:
  weighted:
    services:
      - name: {{ $base }}-stable
        port: {{ $port.port }}
        weight: 100
      - name: {{ $base }}-canary
        port: {{ $port.port }}
        weight: 0
---
{{- end }}
{{- if $r.analysis.enabled }}
{{ include "alveola-service.analysis" (dict "root" $root "r" $r) }}
---
{{- end }}
{{- end -}}

{{- /*
Шаблоны анализа (11-cicd-and-environments.md, раздел 3.2; R2.0.5). Ревизии —
метка rollouts_pod_template_hash рядов (переразметка опроса Prometheus):
аргументы latest-hash и stable-hash — хэши новой и прежней ревизий.

Скорость расходования L(h) — доля ошибок ревизии h за окно, делённая на
бюджет (1 − цель). Ошибки gRPC — ответы с error_type (otelgrpc: Unknown,
DeadlineExceeded, Unimplemented, Internal, Unavailable, DataLoss — ошибки
сервера, а не вызывающего); у точки входа (analysis.slo) — запись
alveola:slo_burn_rate_by_revision:15m показателя Каталога SLO. У потребителя
— неуспешные доставки шины и записи в очередь неразобранных без ожидаемых
классов против всех доставок и сообщений приёма (как AL-DLQ-RATE); без
сообщений за окно — 0.

Результат запроса — L новой ревизии, если она выше 14,4 и выше двух L
прежней, иначе 0: откат — когда нарушены оба условия. При общей
деградации платформы прежняя версия расходует так же, и откат не помог бы
(11-cicd, раздел 3.2: второе условие). Нет запросов к новой ревизии — нет
результата: измерение — ошибка, после consecutiveErrorLimit анализ
останавливает выкат (поэтому анализ — только там, где есть трафик: prod).
*/ -}}
{{- define "alveola-service.burnExpr" -}}
{{- $a := .r.analysis -}}
{{- $h := printf "{{args.%s}}" .hash -}}
{{- if eq .kind "consumer" -}}
{{- $sel := printf "namespace=%q,rollouts_pod_template_hash=%q" .ns $h -}}
{{- $expected := "DEVICE_UNKNOWN|DEVICE_UNBOUND|DEVICE_BLOCKED|CERT_REVOKED|CERT_EXPIRED|TENANT_BLOCKED|TENANT_SUSPENDED" -}}
((sum(rate(alveola_msgbus_deliveries_total{{ "{" }}{{ $sel }},outcome=~"retry|failed"{{ "}" }}[{{ $a.window }}])) or vector(0))
  + (sum(rate(alveola_dlq_messages_total{{ "{" }}{{ $sel }},failure_class!~"{{ $expected }}"{{ "}" }}[{{ $a.window }}])) or vector(0)))
/ clamp_min((sum(rate(alveola_msgbus_deliveries_total{{ "{" }}{{ $sel }},outcome!="duplicate"{{ "}" }}[{{ $a.window }}])) or vector(0))
  + (sum(rate(alveola_ingestion_messages_total{{ "{" }}{{ $sel }}{{ "}" }}[{{ $a.window }}])) or vector(0)), 1e-9)
/ (1 - {{ $a.objective }})
{{- else if $a.slo -}}
max(alveola:slo_burn_rate_by_revision:15m{slo={{ $a.slo | quote }},rollouts_pod_template_hash="{{ $h }}"})
{{- else -}}
{{- $sel := printf "namespace=%q,rollouts_pod_template_hash=%q" .ns $h -}}
(sum(rate(rpc_server_call_duration_seconds_count{{ "{" }}{{ $sel }},error_type!=""{{ "}" }}[{{ $a.window }}])) or vector(0))
/ sum(rate(rpc_server_call_duration_seconds_count{{ "{" }}{{ $sel }}{{ "}" }}[{{ $a.window }}]))
/ (1 - {{ $a.objective }})
{{- end -}}
{{- end -}}

{{- define "alveola-service.burnQuery" -}}
{{- $latest := include "alveola-service.burnExpr" (merge (dict "hash" "latest-hash") .) -}}
{{- $stable := include "alveola-service.burnExpr" (merge (dict "hash" "stable-hash") .) -}}
(
  ((
{{ $latest | indent 4 }}
  ) > 14.4)
  > 2 * ((
{{ $stable | indent 4 }}
  ) or vector(0))
)
or 0 * (
{{ $latest | indent 2 }}
)
{{- end -}}

{{- define "alveola-service.analysis" -}}
{{- $root := .root -}}
{{- $r := .r -}}
{{- $a := $r.analysis -}}
{{- $name := include "alveola-service.name" $root -}}
{{- $ns := $root.Release.Namespace -}}
{{- if eq $r.strategy "canary" }}
# Фоновый анализ шагов canary: каждую минуту, без предела числа измерений
# (до конца выката); одно невыполнение — откат (abort).
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: {{ $name }}-burn-rate
  labels:
    {{- include "alveola-service.labels" $root | nindent 4 }}
spec:
  args:
    - name: latest-hash
    - name: stable-hash
  metrics:
    - name: burn-rate
      interval: {{ $a.interval }}
      initialDelay: {{ $a.initialDelay }}
      failureLimit: 0
      consecutiveErrorLimit: 4
      # Результат — скорость расходования новой ревизии, если она выше 14,4
      # и выше двух скоростей прежней, иначе 0.
      failureCondition: result[0] > 0
      provider:
        prometheus:
          address: {{ $a.prometheus }}
          query: |
            {{- include "alveola-service.burnQuery" (dict "r" $r "ns" $ns "kind" "request") | nindent 12 }}
{{- else }}
# Анализ до переключения blueGreen: count измерений новой версии рядом с
# прежней; ошибки — как у canary (по доставкам), отставание группы — сумма
# по группам analysis.lagGroups.
apiVersion: argoproj.io/v1alpha1
kind: AnalysisTemplate
metadata:
  name: {{ $name }}-consumer
  labels:
    {{- include "alveola-service.labels" $root | nindent 4 }}
spec:
  args:
    - name: latest-hash
    - name: stable-hash
  metrics:
    - name: delivery-errors
      interval: {{ $a.interval }}
      initialDelay: {{ $a.initialDelay }}
      count: {{ $a.count }}
      failureLimit: 0
      consecutiveErrorLimit: 4
      failureCondition: result[0] > 0
      provider:
        prometheus:
          address: {{ $a.prometheus }}
          query: |
            {{- include "alveola-service.burnQuery" (dict "r" $r "ns" $ns "kind" "consumer") | nindent 12 }}
    {{- if $a.lagGroups }}
    - name: consumer-lag
      interval: {{ $a.interval }}
      initialDelay: {{ $a.initialDelay }}
      count: {{ $a.count }}
      failureLimit: 0
      consecutiveErrorLimit: 4
      failureCondition: result[0] > {{ $a.lagMax }}
      provider:
        prometheus:
          address: {{ $a.prometheus }}
          query: sum(kafka_consumergroup_lag{consumergroup=~{{ $a.lagGroups | quote }}}) or vector(0)
    {{- end }}
{{- end }}
{{- end -}}

{{- define "alveola-service.rollout" -}}
{{- $r := include "alveola-service.rolloutValues" . | fromYaml -}}
{{- $name := include "alveola-service.name" . -}}
# Rollout вместо Deployment с первого выката (R2.0.5): смена вида объекта
# позже — пересоздание подов. Стратегия — rollout (R2.5.7).
apiVersion: argoproj.io/v1alpha1
kind: Rollout
metadata:
  name: {{ $name }}
  labels:
    {{- include "alveola-service.labels" . | nindent 4 }}
spec:
  replicas: {{ .Values.replicas }}
  revisionHistoryLimit: 5
  {{- if ne $r.strategy "rolling" }}
  # Возврат к прежней ревизии (откат образа в приложении ArgoCD) — без
  # шагов и анализа: прежняя версия уже проверена.
  rollbackWindow:
    revisions: 1
  {{- end }}
  selector:
    matchLabels:
      {{- include "alveola-service.selectorLabels" . | nindent 6 }}
  strategy:
    {{- if eq $r.strategy "rolling" }}
    # Замена реплик без шагов и анализа (планировщик: единственность
    # активной реплики даёт аренда, прерывание допустимо).
    canary:
      maxSurge: 1
      maxUnavailable: 0
    {{- else if eq $r.strategy "blueGreen" }}
    # Потребитель: доля трафика к нему неприменима — партиции распределяет
    # шина. Новая версия запускается рядом, переключение — после анализа,
    # прежняя держится scaleDownDelaySeconds (откат за секунды).
    blueGreen:
      activeService: {{ $name }}
      previewService: {{ $name }}-preview
      autoPromotionEnabled: true
      scaleDownDelaySeconds: {{ $r.scaleDownDelaySeconds }}
      {{- if $r.analysis.enabled }}
      prePromotionAnalysis:
        templates:
          - templateName: {{ $name }}-consumer
        args:
          - name: latest-hash
            valueFrom:
              podTemplateHashValue: Latest
          - name: stable-hash
            valueFrom:
              podTemplateHashValue: Stable
      {{- end }}
    {{- else }}
    canary:
      {{- if eq $r.traffic "mesh" }}
      canaryService: {{ $name }}-canary
      stableService: {{ $name }}-stable
      trafficRouting:
        plugins:
          argoproj-labs/gatewayAPI:
            grpcRoute: {{ $name }}
            namespace: {{ .Release.Namespace }}
      {{- else }}
      canaryService: {{ $name }}-{{ $r.trafficPort }}-canary
      stableService: {{ $name }}-{{ $r.trafficPort }}-stable
      trafficRouting:
        traefik:
          weightedTraefikServiceName: {{ $name }}-{{ $r.trafficPort }}
      {{- end }}
      {{- with $r.steps }}
      steps:
        {{- range . }}
        - setWeight: {{ . }}
        {{- if and $r.pause (ne $r.pause "0") }}
        - pause:
            duration: {{ $r.pause }}
        {{- end }}
        {{- end }}
      {{- if $r.analysis.enabled }}
      # Фоновый анализ с первого шага до конца выката.
      analysis:
        templates:
          - templateName: {{ $name }}-burn-rate
        startingStep: 1
        args:
          - name: latest-hash
            valueFrom:
              podTemplateHashValue: Latest
          - name: stable-hash
            valueFrom:
              podTemplateHashValue: Stable
      {{- end }}
      {{- end }}
    {{- end }}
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
      # Реплики одной версии — на разных узлах; прежняя и новая версии
      # (canary, blueGreen) могут делить узел — иначе на время выката нужно
      # вдвое больше узлов (R2.5.7: matchLabelKeys, Kubernetes 1.33+).
      affinity:
        podAntiAffinity:
          {{- if eq .Values.podAntiAffinity "required" }}
          requiredDuringSchedulingIgnoredDuringExecution:
            - topologyKey: kubernetes.io/hostname
              labelSelector:
                matchLabels:
                  {{- include "alveola-service.selectorLabels" . | nindent 18 }}
              matchLabelKeys: [rollouts-pod-template-hash]
          {{- else }}
          preferredDuringSchedulingIgnoredDuringExecution:
            - weight: 100
              podAffinityTerm:
                topologyKey: kubernetes.io/hostname
                labelSelector:
                  matchLabels:
                    {{- include "alveola-service.selectorLabels" . | nindent 20 }}
                matchLabelKeys: [rollouts-pod-template-hash]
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
            {{- if (.Values.leaderElection | default dict).enabled }}
            # Аренда активной реплики (leaderElection): держатель — имя пода
            # (app.instance_id), аренда — в пространстве имён пода.
            - {name: ALVEOLA_LEADER__LEASE, value: {{ include "alveola-service.leaseName" . | quote }}}
            - name: ALVEOLA_LEADER__NAMESPACE
              valueFrom:
                fieldRef:
                  fieldPath: metadata.namespace
            {{- end }}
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
          {{- $leader := (.Values.leaderElection | default dict).enabled }}
          {{- if or .Values.openbao.enabled .Values.mounts $leader }}
          volumeMounts:
            {{- if .Values.openbao.enabled }}
            - {name: openbao-token, mountPath: /var/run/secrets/openbao, readOnly: true}
            {{- end }}
            {{- if $leader }}
            - {name: kube-api, mountPath: /var/run/secrets/kubernetes.io/serviceaccount, readOnly: true}
            {{- end }}
            {{- range .Values.mounts }}
            - {name: {{ .name }}, mountPath: {{ .path }}, readOnly: true}
            {{- end }}
          {{- end }}
      {{- if or .Values.openbao.enabled .Values.mounts $leader }}
      volumes:
        {{- if $leader }}
        # Токен API Kubernetes только при аренде (leaderElection):
        # automountServiceAccountToken выключен у всех сервисов, а клиенту
        # в поде (rest.InClusterConfig) нужны токен, корень кластера и
        # пространство имён по стандартному пути. Токен обновляет kubelet.
        - name: kube-api
          projected:
            sources:
              - serviceAccountToken:
                  expirationSeconds: 3607
                  path: token
              - configMap:
                  name: kube-root-ca.crt
                  items:
                    - {key: ca.crt, path: ca.crt}
              - downwardAPI:
                  items:
                    - path: namespace
                      fieldRef:
                        fieldPath: metadata.namespace
        {{- end }}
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
    {{- /* Пустой перечень источников — порт без входа по сети (kubectl port-forward): правило с пустым from открыло бы его всем. */ -}}
    {{- if .fromNamespaces }}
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
    {{- if (.Values.leaderElection | default dict).enabled }}
    # API Kubernetes (аренда активной реплики): адрес — вне подов (у k3s
    # порт 6443 узла, у управляемых кластеров — 443).
    - ports:
        - port: 443
        - port: 6443
    {{- end }}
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
    {{- if .fromNamespaces }}
    # Порт мимо waypoint (directPorts): только из перечисленных
    # пространств имён.
    - from:
        - source:
            namespaces: {{ toJson .fromNamespaces }}
      to:
        - operation:
            ports: [{{ .port | quote }}]
    {{- end }}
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

{{- /*
Публикатор отношений исходящей таблицы сервиса (publisher, R2.5.6; R1.3.2;
13a-technology-stack.md, раздел 6.2, п. 4): <сервис> outbox-publisher —
отдельный Deployment того же образа со своим ServiceAccount (по нему
waypoint движка прав разрешает запись отношений, deploy/staging/mesh.yaml) и
своим Secret с ключом publisher Permify (publisher.secret): секрет сервиса
публикатору не выдаётся. Конфигурация — publisher.config, а не config
сервиса: проверка конфигурации при запуске требовала бы ключей, которых у
публикатора нет (брокер, хранилище). Метка app.kubernetes.io/name —
<сервис>-outbox-publisher: селектор Service, PDB и политик сервиса его поды
не выбирают.

Одна реплика и выкат Recreate, как у публикаторов монолита
(deploy/helm/alveola/templates/publishers.yaml): порядок внутри ключа
соблюдён и так, а пауза выката укладывается в SLO публикации.
*/ -}}
{{- define "alveola-service.publisherName" -}}
{{- printf "%s-outbox-publisher" (include "alveola-service.name" .) -}}
{{- end -}}

{{- define "alveola-service.publisherSelectorLabels" -}}
app.kubernetes.io/name: {{ include "alveola-service.publisherName" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "alveola-service.publisherLabels" -}}
{{ include "alveola-service.publisherSelectorLabels" . }}
app.kubernetes.io/component: outbox-publisher
app.kubernetes.io/part-of: {{ include "alveola-service.name" . }}
app.kubernetes.io/version: {{ .Values.image.tag | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- define "alveola-service.publisher" -}}
{{- $p := .Values.publisher -}}
{{- $name := include "alveola-service.publisherName" . -}}
{{- $mesh := .Values.mesh.enabled -}}
apiVersion: v1
kind: ServiceAccount
metadata:
  name: {{ $name }}
  labels:
    {{- include "alveola-service.publisherLabels" . | nindent 4 }}
automountServiceAccountToken: false
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ $name }}
  labels:
    {{- include "alveola-service.publisherLabels" . | nindent 4 }}
spec:
  replicas: 1
  revisionHistoryLimit: 5
  strategy:
    type: Recreate
  selector:
    matchLabels:
      {{- include "alveola-service.publisherSelectorLabels" . | nindent 6 }}
  template:
    metadata:
      labels:
        {{- include "alveola-service.publisherLabels" . | nindent 8 }}
      annotations:
        prometheus.io/scrape: "true"
        prometheus.io/port: {{ .Values.ports.ops | quote }}
        prometheus.io/path: /metrics
    spec:
      serviceAccountName: {{ $name }}
      enableServiceLinks: false
      automountServiceAccountToken: false
      {{- with .Values.imagePullSecrets }}
      imagePullSecrets:
        {{- toYaml . | nindent 8 }}
      {{- end }}
      terminationGracePeriodSeconds: 30
      securityContext:
        runAsNonRoot: true
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: publisher
          image: {{ include "alveola-service.image" . }}
          imagePullPolicy: {{ .Values.image.pullPolicy }}
          args: ["outbox-publisher"]
          ports:
            - name: ops
              containerPort: {{ .Values.ports.ops }}
          env:
            - name: ALVEOLA_APP__INSTANCE_ID
              valueFrom:
                fieldRef:
                  fieldPath: metadata.name
            - {name: ALVEOLA_OTEL__SERVICE_NAME, value: {{ $name | quote }}}
            - {name: ALVEOLA_HTTP__OPS_ADDR, value: {{ printf ":%v" .Values.ports.ops | quote }}}
            {{- range $section, $keys := $p.config }}
            {{- range $key, $value := $keys }}
            - name: {{ printf "ALVEOLA_%s__%s" (upper $section) (upper $key) }}
              value: {{ if kindIs "slice" $value }}{{ join "," $value | quote }}{{ else }}{{ $value | toString | quote }}{{ end }}
            {{- end }}
            {{- end }}
          envFrom:
            # ALVEOLA_PG__DSN (пользователь сервиса), ALVEOLA_CRYPTO__MASTER_KEY
            # (очередь неразобранных), ALVEOLA_PERMIFY__TOKEN (ключ publisher).
            - secretRef:
                name: {{ required "publisher.secret обязателен при publisher.enabled" $p.secret }}
          livenessProbe:
            httpGet: {path: /healthz, port: ops}
            periodSeconds: 10
            failureThreshold: 3
          readinessProbe:
            httpGet: {path: /readyz, port: ops}
            periodSeconds: 10
          resources:
            {{- toYaml $p.resources | nindent 12 }}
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
{{- if .Values.networkPolicy.enabled }}
---
# Вход: служебный порт — Prometheus, пробы — с 169.254.7.127. Выход —
# DNS и publisher.dependencies (база, движок прав, OTel Collector).
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: {{ $name }}
  labels:
    {{- include "alveola-service.publisherLabels" . | nindent 4 }}
spec:
  podSelector:
    matchLabels:
      {{- include "alveola-service.publisherSelectorLabels" . | nindent 6 }}
  policyTypes: ["Ingress", "Egress"]
  ingress:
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
    {{- range $p.dependencies }}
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
{{- end }}
{{- if $mesh }}
---
# L4 на подах публикатора: служебный порт — только Prometheus; других
# входящих у публикатора нет.
apiVersion: security.istio.io/v1
kind: AuthorizationPolicy
metadata:
  name: {{ $name }}
  labels:
    {{- include "alveola-service.publisherLabels" . | nindent 4 }}
spec:
  selector:
    matchLabels:
      {{- include "alveola-service.publisherSelectorLabels" . | nindent 6 }}
  action: ALLOW
  rules:
    - from:
        - source:
            namespaces: ["observability"]
      to:
        - operation:
            ports: [{{ .Values.ports.ops | quote }}]
{{- end }}
{{- end -}}
