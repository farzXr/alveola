// Package otel настраивает наблюдаемость процесса (13a-technology-stack.md,
// раздел 7; 00-conventions.md, раздел 13):
//
//   - трассировку — SDK OpenTelemetry с экспортом OTLP/gRPC в Collector
//     при непустом otel.endpoint, иначе no-op;
//   - метрики — SDK OpenTelemetry с экспортёром Prometheus: значения
//     отдаёт MetricsHandler на служебном слушателе (/metrics);
//   - журнал — log/slog: JSON или текст в stdout и, при непустом
//     otel.endpoint, мост otelslog в Collector (далее Loki). Каждая
//     запись получает trace_id и span_id текущего спана и значения,
//     помещённые в контекст функциями WithTenantID, WithUserID,
//     WithDeviceID, WithLogAttrs.
//
// Имя пакета совпадает с go.opentelemetry.io/otel, поэтому внутри он
// импортируется под именем otelapi.
package otel
