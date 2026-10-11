package httpx

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// DependencyMetric — доступность зависимостей готовности (R1.7.3):
// 1 — проверка прошла, 0 — нет. По ней — оповещение AL-REDIS-DOWN
// (07-slo-catalog.md, раздел 2.3; 13-runbook.md, 4.26): отдельного
// экспортёра Redis на R0–R1 нет, а важна доступность Redis именно для
// приложения — та же проверка, что снимает готовность пода.
const DependencyMetric = "alveola_dependency_up"

// Instrument регистрирует показатель доступности зависимостей: при каждом
// сборе метрик выполняются проверки готовности (каждая — не дольше
// checkTimeout). Метка dependency — имя проверки (postgres, redis):
// перечень задаёт код.
func (h *Health) Instrument(mp metric.MeterProvider) error {
	meter := mp.Meter("alveola/internal/platform/httpx")
	up, err := meter.Int64ObservableGauge(DependencyMetric,
		metric.WithDescription("Доступность зависимости по проверке готовности: 1 — доступна, 0 — нет"))
	if err != nil {
		return err
	}
	_, err = meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		h.mu.RLock()
		checks := make(map[string]Check, len(h.checks))
		for name, c := range h.checks {
			checks[name] = c
		}
		h.mu.RUnlock()
		for name, c := range checks {
			cctx, cancel := context.WithTimeout(ctx, checkTimeout)
			v := int64(1)
			if c(cctx) != nil {
				v = 0
			}
			cancel()
			o.ObserveInt64(up, v, metric.WithAttributes(attribute.String("dependency", name)))
		}
		return nil
	}, up)
	return err
}
