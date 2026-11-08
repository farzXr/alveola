{{/*
Общие фрагменты чарта.
*/}}

{{/* Имя ресурсов релиза: «alveola» при имени релиза alveola. */}}
{{- define "alveola.fullname" -}}
{{- if contains .Chart.Name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{/* Метки выбора: неизменны между выпусками (selector Deployment неизменяем). */}}
{{- define "alveola.selectorLabels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/* Полный набор меток. */}}
{{- define "alveola.labels" -}}
{{ include "alveola.selectorLabels" . }}
app.kubernetes.io/version: {{ include "alveola.tag" . | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{/*
Тег образа обязателен и не может быть latest: в реестре только теги
<SHA коммита> (R0.0.3), и выкат обязан указывать проверенный конвейером
образ.
*/}}
{{- define "alveola.tag" -}}
{{- $tag := required "image.tag обязателен: SHA коммита, образ которого проверил конвейер" .Values.image.tag -}}
{{- if eq $tag "latest" -}}
{{- fail "image.tag=latest запрещён: выкатывается образ конкретного коммита" -}}
{{- end -}}
{{- $tag -}}
{{- end -}}

{{/*
Ссылка на образ: по дайджесту, если он задан (выкат в prod — ровно тот
образ, что прошёл staging, R0.10.5), иначе по тегу.
*/}}
{{- define "alveola.imageRef" -}}
{{- $digest := .digest | default "" -}}
{{- if $digest -}}
{{- if not (regexMatch "^sha256:[0-9a-f]{64}$" $digest) -}}
{{- fail (printf "дайджест образа %q: ожидается sha256:<64 шестнадцатеричных знака>" $digest) -}}
{{- end -}}
{{ .repository }}@{{ $digest }}
{{- else -}}
{{ .repository }}:{{ .tag }}
{{- end -}}
{{- end -}}

{{/* Образ задачи миграций и Deployment в режиме rolling: .Values.image. */}}
{{- define "alveola.image" -}}
{{ include "alveola.imageRef" (dict "repository" .Values.image.repository "tag" (include "alveola.tag" .) "digest" .Values.image.digest) }}
{{- end -}}

{{/*
Вид объекта процесса serve (11-cicd-and-environments.md, раздел 3.2):
  - rollout.strategy=rolling — Deployment «alveola» (dev, CI, учебный
    кластер: без контроллера Argo Rollouts);
  - rollout.strategy=blueGreen — Rollout «alveola» со стратегией blueGreen
    (prod; R2.5.7 — вместо слотов alveola-blue/alveola-green R0.10.5 и
    scripts/blue-green.sh).
*/}}
{{- define "alveola.workloadKind" -}}
{{- $strategy := .Values.rollout.strategy -}}
{{- if eq $strategy "rolling" -}}Deployment
{{- else if eq $strategy "blueGreen" -}}Rollout
{{- else -}}
{{- fail (printf "rollout.strategy: rolling или blueGreen, а не %q" $strategy) -}}
{{- end -}}
{{- end -}}

{{/*
Переменные конфигурации из .Values.config: раздел.ключ → ALVEOLA_<РАЗДЕЛ>__<КЛЮЧ>
(00-conventions.md, раздел 5). Перечни соединяются запятой
(http.trusted_proxies). Секретов здесь нет: они приходят из Secret
(envFrom), а секрет в ConfigMap или в шаблоне — дефект
(11-cicd-and-environments.md, раздел 5.1).
*/}}
{{- define "alveola.configEnv" -}}
{{- range $section, $keys := .Values.config }}
{{- range $key, $value := $keys }}
- name: {{ printf "ALVEOLA_%s__%s" (upper $section) (upper $key) }}
  value: {{ if kindIs "slice" $value }}{{ join "," $value | quote }}{{ else }}{{ $value | toString | quote }}{{ end }}
{{- end }}
{{- end }}
{{- end -}}

{{/* Контекст безопасности контейнера: образ distroless от nonroot. */}}
{{- define "alveola.containerSecurityContext" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
runAsNonRoot: true
runAsUser: 65532
runAsGroup: 65532
capabilities:
  drop: ["ALL"]
seccompProfile:
  type: RuntimeDefault
{{- end -}}
