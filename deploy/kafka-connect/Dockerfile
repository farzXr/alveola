# Образ воркера Kafka Connect (R2.2.5): сборка Kafka от Strimzi той же версии,
# что кластер, и MQTT Source из stream-reactor (Apache 2.0, решение ОВ-8,
# 13a-technology-stack.md, раздел 4.4). Connect-интеграция EMQX входит только в
# Enterprise, Confluent MQTT Source — коммерческий. Плагин проверяется по
# контрольной сумме, а не берётся из образа поставщика: Lenses публикует только
# архив.
FROM alpine:3.22 AS plugin
ARG MQTT_SOURCE_VERSION=12.1.2
ARG MQTT_SOURCE_SHA256=98db0b23f728767211db26b4b8507c46b97be074a049eba6028bdedb9305f140
RUN wget -q -O /tmp/plugin.zip "https://github.com/lensesio/stream-reactor/releases/download/${MQTT_SOURCE_VERSION}/kafka-connect-mqtt-${MQTT_SOURCE_VERSION}.zip" \
    && echo "${MQTT_SOURCE_SHA256}  /tmp/plugin.zip" | sha256sum -c - \
    && mkdir -p /plugins \
    && unzip -q /tmp/plugin.zip -d /plugins

FROM quay.io/strimzi/kafka:1.3.0-kafka-4.3.1@sha256:1f189b1f0f32684302d8b018b1d21b411e2469a9c465fbdc18fa3599cb5bbdad
USER root:root
COPY --from=plugin /plugins/ /opt/kafka/plugins/
USER 1001
