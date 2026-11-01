{{/* Метки подов воркеров задаёт оператор Strimzi по имени ресурса. */}}
{{- define "kafka-connect.name" -}}mqtt-bridge{{- end -}}

{{/* 12-deployment-plan.md, раздел 3.1: ошибка рендеринга, а не предупреждение. */}}
{{- define "kafka-connect.validate" -}}
{{- if and (eq .Values.environment "prod") (lt (int .Values.replicaCount) 2) -}}
{{- fail "replicaCount < 2 при environment=prod запрещён: один воркер Kafka Connect — единственная точка отказа приёма телеметрии (12-deployment-plan.md, раздел 3.1)" -}}
{{- end -}}
{{- if not .Values.image.tag -}}
{{- fail "image.tag обязателен: образ воркера собирается из deploy/kafka-connect/Dockerfile (make build-connect)" -}}
{{- end -}}
{{- end -}}

{{/* Инструкция потока: цель в кавычках, иначе числовая часть v1 не разбирается. */}}
{{- define "kafka-connect.kcql" -}}
INSERT INTO `{{ .topic }}` SELECT * FROM `{{ .source }}` WITHCONVERTER=`io.lenses.streamreactor.connect.converters.source.BytesConverter`
{{- end -}}

{{/*
Конфигурация коннектора. Тело — байты устройства без разбора (BytesConverter):
мост не обогащает сообщение (06-data-contracts.md, раздел 2.2). Ключ записи —
топик MQTT из служебного ключа коннектора: по нему запись попадает в раздел
устройства, порядок показаний сохраняется.
errors.tolerance: none — отказ останавливает задачу и поднимает AL-CONNECT-STATE:
потеря сообщения не должна маскироваться (13a, раздел 4.4).
*/}}
{{- define "kafka-connect.connector" -}}
connect.mqtt.hosts: {{ .mqtt.hosts }}
connect.mqtt.username: {{ .mqtt.username }}
connect.mqtt.password: ${env:MQTT_PASSWORD}
connect.mqtt.client.id: connect-bridge
connect.mqtt.service.quality: {{ .c.qos }}
connect.mqtt.clean: true
connect.mqtt.share.replicate: true
connect.mqtt.kcql: {{ join ";" .kcql }}
errors.tolerance: none
transforms: key
transforms.key.type: org.apache.kafka.connect.transforms.ExtractField$Key
transforms.key.field: topic
{{- end -}}
