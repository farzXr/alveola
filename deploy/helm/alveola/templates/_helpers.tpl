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

{{- define "alveola.image" -}}
{{ .Values.image.repository }}:{{ include "alveola.tag" . }}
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
